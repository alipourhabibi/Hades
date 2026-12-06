package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"sync"
)

// The SQLite driver parses the SQL text again on every query. That was a
// quarter of all CPU on SQLite. stmtConnector keeps each connection's prepared
// statements, keyed by the SQL text, so a query is parsed once per connection.
// PostgreSQL needs none of this: pgx caches statements itself.

// maxCachedStmts bounds the cache per connection. When it is full, one idle
// statement is closed to make room. Some SQL is built with a variable number
// of placeholders, so without eviction those would fill it for good.
const maxCachedStmts = 256

// stmtConnector wraps each connection the inner connector opens in a stmtConn.
type stmtConnector struct {
	inner driver.Connector
}

// driverConn is every interface the SQLite driver's connection has and the
// wrapper forwards.
type driverConn interface {
	driver.Conn
	driver.ConnPrepareContext
	driver.ConnBeginTx
	driver.QueryerContext
	driver.ExecerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// driverStmt is a prepared statement that takes a context.
type driverStmt interface {
	driver.Stmt
	driver.StmtQueryContext
	driver.StmtExecContext
}

// typedRows is the driver's rows with its column type methods.
type typedRows interface {
	driver.Rows
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

func (c stmtConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	dc, ok := conn.(driverConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("db: sqlite driver connection lacks a needed interface")
	}
	return &stmtConn{inner: dc, stmts: map[string]*cachedStmt{}}, nil
}

func (c stmtConnector) Driver() driver.Driver { return c.inner.Driver() }

type cachedStmt struct {
	stmt driverStmt
	// busy is true while the statement has open rows. Running it again would
	// reset those rows, so a second use gets a one-off statement instead.
	busy bool
}

// stmtConn is a driver.Conn with a statement cache. It forwards everything
// else to the wrapped connection unchanged.
type stmtConn struct {
	inner driverConn
	mu    sync.Mutex
	stmts map[string]*cachedStmt
}

// take returns the cached statement for query, marked busy. It returns nil
// when the statement is busy or the cache is full, and the caller then runs
// the query uncached.
func (c *stmtConn) take(ctx context.Context, query string) (*cachedStmt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cs, ok := c.stmts[query]; ok {
		if cs.busy {
			return nil, nil
		}
		cs.busy = true
		return cs, nil
	}
	if len(c.stmts) >= maxCachedStmts && !c.evictOne() {
		return nil, nil
	}
	s, err := c.inner.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	ds, ok := s.(driverStmt)
	if !ok {
		_ = s.Close()
		return nil, nil
	}
	cs := &cachedStmt{stmt: ds, busy: true}
	c.stmts[query] = cs
	return cs, nil
}

// evictOne closes one idle statement. Map order picks which.
// shortcut: random, not least recently used. Fine while hot queries are few
// and the cache is rarely full.
func (c *stmtConn) evictOne() bool {
	for q, cs := range c.stmts {
		if !cs.busy {
			_ = cs.stmt.Close()
			delete(c.stmts, q)
			return true
		}
	}
	return false
}

func (c *stmtConn) release(cs *cachedStmt) {
	c.mu.Lock()
	cs.busy = false
	c.mu.Unlock()
}

func (c *stmtConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	cs, err := c.take(ctx, query)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return c.inner.QueryContext(ctx, query, args)
	}
	rows, err := cs.stmt.QueryContext(ctx, args)
	if err != nil {
		c.release(cs)
		return nil, err
	}
	tr, ok := rows.(typedRows)
	if !ok {
		_ = rows.Close()
		c.release(cs)
		return nil, errors.New("db: sqlite rows lack column types")
	}
	return &cachedRows{typedRows: tr, release: func() { c.release(cs) }}, nil
}

func (c *stmtConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	cs, err := c.take(ctx, query)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return c.inner.ExecContext(ctx, query, args)
	}
	defer c.release(cs)
	return cs.stmt.ExecContext(ctx, args)
}

func (c *stmtConn) Close() error {
	c.mu.Lock()
	var errs []error
	for _, cs := range c.stmts {
		errs = append(errs, cs.stmt.Close())
	}
	c.stmts = nil
	c.mu.Unlock()
	return errors.Join(append(errs, c.inner.Close())...)
}

// The rest forwards to the wrapped connection.

func (c *stmtConn) Prepare(query string) (driver.Stmt, error) { return c.inner.Prepare(query) }

func (c *stmtConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.inner.PrepareContext(ctx, query)
}

// Begin is required by driver.Conn. database/sql calls BeginTx.
func (c *stmtConn) Begin() (driver.Tx, error) {
	return c.inner.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *stmtConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.inner.BeginTx(ctx, opts)
}

func (c *stmtConn) Ping(ctx context.Context) error { return c.inner.Ping(ctx) }

func (c *stmtConn) ResetSession(ctx context.Context) error {
	return c.inner.ResetSession(ctx)
}

func (c *stmtConn) IsValid() bool { return c.inner.IsValid() }

// cachedRows releases its statement when closed. The embedded rows give the
// column type methods.
type cachedRows struct {
	typedRows
	release func()
	closed  bool
}

func (r *cachedRows) Close() error {
	err := r.typedRows.Close()
	if !r.closed {
		r.closed = true
		r.release()
	}
	return err
}

var (
	_ driver.Connector          = stmtConnector{}
	_ driver.QueryerContext     = (*stmtConn)(nil)
	_ driver.ExecerContext      = (*stmtConn)(nil)
	_ driver.ConnPrepareContext = (*stmtConn)(nil)
	_ driver.ConnBeginTx        = (*stmtConn)(nil)
	_ driver.Pinger             = (*stmtConn)(nil)
	_ driver.SessionResetter    = (*stmtConn)(nil)
	_ driver.Validator          = (*stmtConn)(nil)
)
