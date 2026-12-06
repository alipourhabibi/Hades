package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sqlite "modernc.org/sqlite"
)

// countingConnector counts PrepareContext calls on the real driver.
type countingConnector struct {
	driver.Connector
	prepares *atomic.Int64
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, prepares: c.prepares}, nil
}

type countingConn struct {
	driver.Conn
	prepares *atomic.Int64
}

func (c *countingConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	c.prepares.Add(1)
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, q)
}

func (c *countingConn) QueryContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, a)
}

func (c *countingConn) ExecContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, a)
}

func (c *countingConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
}

func (c *countingConn) Ping(ctx context.Context) error { return c.Conn.(driver.Pinger).Ping(ctx) }
func (c *countingConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}
func (c *countingConn) IsValid() bool { return c.Conn.(driver.Validator).IsValid() }

func openCached(t *testing.T) (*sql.DB, *atomic.Int64) {
	t.Helper()
	inner, err := sqlite.NewConnector(filepath.Join(t.TempDir(), "t.db") + "?_pragma=busy_timeout(5000)")
	require.NoError(t, err)
	var n atomic.Int64
	db := sql.OpenDB(stmtConnector{inner: countingConnector{Connector: inner, prepares: &n}})
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t (v) VALUES ('a'), ('b'), ('c')`)
	require.NoError(t, err)
	n.Store(0)
	return db, &n
}

func TestStmtCachePreparesOncePerConn(t *testing.T) {
	db, prepares := openCached(t)
	for i := 0; i < 50; i++ {
		var v string
		require.NoError(t, db.QueryRow(`SELECT v FROM t WHERE id = ?`, 1+i%3).Scan(&v))
		_, err := db.Exec(`UPDATE t SET v = ? WHERE id = 2`, fmt.Sprint(i))
		require.NoError(t, err)
	}
	assert.Equal(t, int64(2), prepares.Load())
}

// The same SQL run again while its rows are open gets its own statement.
// Reusing the cached one would reset the open rows.
func TestStmtCacheNestedSameQuery(t *testing.T) {
	db, _ := openCached(t)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	const q = `SELECT id, v FROM t ORDER BY id`
	outer, err := tx.QueryContext(ctx, q)
	require.NoError(t, err)
	var got []string
	for outer.Next() {
		var id int
		var v string
		require.NoError(t, outer.Scan(&id, &v))
		inner, err := tx.QueryContext(ctx, q)
		require.NoError(t, err)
		n := 0
		for inner.Next() {
			n++
		}
		require.NoError(t, inner.Err())
		require.NoError(t, inner.Close())
		assert.Equal(t, 3, n)
		// Exec of the same text as a busy statement also goes uncached.
		_, err = tx.ExecContext(ctx, q)
		require.NoError(t, err)
		got = append(got, v)
	}
	require.NoError(t, outer.Err())
	require.NoError(t, outer.Close())
	assert.Equal(t, []string{"a", "b", "c"}, got, "the outer rows must not be reset by the inner query")
}

func TestStmtCacheCap(t *testing.T) {
	db, _ := openCached(t)
	for i := 0; i < maxCachedStmts+44; i++ {
		var n int
		require.NoError(t, db.QueryRow(fmt.Sprintf(`SELECT %d + count(*) FROM t`, i)).Scan(&n))
		assert.Equal(t, i+3, n)
	}
	conn, err := db.Conn(context.Background())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.Raw(func(dc any) error {
		sc := dc.(*stmtConn)
		assert.LessOrEqual(t, len(sc.stmts), maxCachedStmts, "full cache evicts, never grows past the cap")
		return nil
	}))
}

func TestStmtCacheInTxAndRollback(t *testing.T) {
	db, prepares := openCached(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO t (v) VALUES (?)`, "x")
		require.NoError(t, err)
		require.NoError(t, tx.Rollback())
	}
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM t`).Scan(&n))
	assert.Equal(t, 3, n, "rolled back inserts are gone")
	assert.Equal(t, int64(2), prepares.Load())
}

// Scripts, as the migrations run them, still run every statement.
func TestStmtCacheScript(t *testing.T) {
	db, _ := openCached(t)
	for i := 0; i < 2; i++ {
		_, err := db.Exec(`INSERT INTO t (v) VALUES ('s1'); INSERT INTO t (v) VALUES ('s2');`)
		require.NoError(t, err)
	}
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM t WHERE v IN ('s1','s2')`).Scan(&n))
	assert.Equal(t, 4, n)
}
