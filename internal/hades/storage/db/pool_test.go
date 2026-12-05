package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A connection the server killed is not handed out again. pg_terminate_backend
// sends the same 57P01 a database restart sends. The query runs well
// inside a second, so pgxpool's own idle ping does not run.
func TestPoolDropsKilledConnection(t *testing.T) {
	dsn := os.Getenv("HADES_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HADES_TEST_POSTGRES_DSN is not set")
	}
	ctx := context.Background()
	oneConn := dsn + "&pool_max_conns=1"

	// killed runs one query, kills that connection's backend, and runs another.
	killed := func(t *testing.T, pool *pgxpool.Pool) error {
		t.Helper()
		defer pool.Close()
		var pid int
		require.NoError(t, pool.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid))

		admin, err := pgx.Connect(ctx, dsn)
		require.NoError(t, err)
		defer func() { _ = admin.Close(ctx) }()
		_, err = admin.Exec(ctx, `SELECT pg_terminate_backend($1)`, pid)
		require.NoError(t, err)
		time.Sleep(50 * time.Millisecond)

		var one int
		return pool.QueryRow(ctx, `SELECT 1`).Scan(&one)
	}

	t.Run("plain pgxpool fails once", func(t *testing.T) {
		pool, err := pgxpool.New(ctx, oneConn)
		require.NoError(t, err)
		assert.Error(t, killed(t, pool), "if this passes, the test no longer shows the bug")
	})

	t.Run("a healthy connection is kept", func(t *testing.T) {
		pool, err := newPgxPool(ctx, oneConn)
		require.NoError(t, err)
		defer pool.Close()
		pids := map[int]bool{}
		for range 200 {
			var pid int
			require.NoError(t, pool.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
			pids[pid] = true
		}
		assert.Len(t, pids, 1, "the check must not drop live connections")
	})

	t.Run("our pool replaces the connection", func(t *testing.T) {
		pool, err := newPgxPool(ctx, oneConn)
		require.NoError(t, err)
		assert.NoError(t, killed(t, pool))
	})
}
