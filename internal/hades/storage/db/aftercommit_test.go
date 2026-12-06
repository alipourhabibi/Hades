package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sqlite "modernc.org/sqlite"

	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
)

func TestSQLiteUoWAfterCommit(t *testing.T) {
	inner, err := sqlite.NewConnector(filepath.Join(t.TempDir(), "t.db"))
	require.NoError(t, err)
	sqlDB := sql.OpenDB(stmtConnector{inner: inner})
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	_, err = sqlDB.Exec(`CREATE TABLE t (v TEXT)`)
	require.NoError(t, err)
	uow := NewSQLiteUnitOfWork(sqlDB)
	ctx := context.Background()

	t.Run("runs after commit, and sees the committed row", func(t *testing.T) {
		var seen int
		_, err := uow.Do(ctx, func(txCtx context.Context) (interface{}, error) {
			if _, err := txkeys.SQLQuerier(mustTx(t, txCtx)).ExecContext(txCtx, `INSERT INTO t VALUES ('a')`); err != nil {
				return nil, err
			}
			txkeys.AfterCommit(txCtx, func(ctx context.Context) {
				_ = sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&seen)
			})
			return nil, nil
		}, 5*time.Second)
		require.NoError(t, err)
		assert.Equal(t, 1, seen, "the hook ran after the commit, on a free connection")
	})

	t.Run("never runs on rollback", func(t *testing.T) {
		ran := false
		_, err := uow.Do(ctx, func(txCtx context.Context) (interface{}, error) {
			txkeys.AfterCommit(txCtx, func(context.Context) { ran = true })
			return nil, errors.New("fail")
		}, 5*time.Second)
		require.Error(t, err)
		assert.False(t, ran)
	})

	t.Run("outside a transaction it runs now", func(t *testing.T) {
		ran := false
		txkeys.AfterCommit(ctx, func(context.Context) { ran = true })
		assert.True(t, ran)
	})
}

func mustTx(t *testing.T, ctx context.Context) *sql.Tx {
	t.Helper()
	tx, ok := txkeys.SQLTxFromContext(ctx)
	require.True(t, ok)
	return tx
}
