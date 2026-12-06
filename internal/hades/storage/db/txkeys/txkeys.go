// Package txkeys provides the shared context key types and accessor functions
// for database transactions injected by the UnitOfWork implementations.
// It is a separate leaf package to avoid import cycles between the db parent
// package (which imports all sub-packages) and the sub-packages themselves.
package txkeys

import (
	"context"
	"database/sql"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PgxTxKey is the context key type used by PGUnitOfWork.
type PgxTxKey struct{}

// SQLTxKey is the context key type used by SQLiteUnitOfWork.
type SQLTxKey struct{}

// PgxQuerier is satisfied by both *pgxpool.Pool and pgx.Tx.
type PgxQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// SQLQuerier is satisfied by both *sql.DB and *sql.Tx.
type SQLQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// PgxTxFromContext returns the pgx.Tx stored in ctx by PGUnitOfWork, if any.
func PgxTxFromContext(ctx context.Context) (pgx.Tx, bool) {
	tx, ok := ctx.Value(PgxTxKey{}).(pgx.Tx)
	return tx, ok
}

// SQLTxFromContext returns the *sql.Tx stored in ctx by SQLiteUnitOfWork, if any.
func SQLTxFromContext(ctx context.Context) (*sql.Tx, bool) {
	tx, ok := ctx.Value(SQLTxKey{}).(*sql.Tx)
	return tx, ok
}

type afterCommitKey struct{}

type afterCommitQueue struct {
	fns []func(context.Context)
}

// WithAfterCommit gives ctx a queue for AfterCommit. The UnitOfWork calls the
// returned run once the transaction has committed.
func WithAfterCommit(ctx context.Context) (context.Context, func(context.Context)) {
	q := &afterCommitQueue{}
	return context.WithValue(ctx, afterCommitKey{}, q), func(ctx context.Context) {
		for _, fn := range q.fns {
			fn(ctx)
		}
	}
}

// AfterCommit runs fn once the transaction in ctx commits, and never if it
// rolls back. Outside a transaction it runs fn now.
//
// fn cannot fail the work: the commit is done by then. A cache must be
// cleared after the commit, not before. Cleared before, a reader can fill it
// again with the old row while the commit is still pending.
func AfterCommit(ctx context.Context, fn func(context.Context)) {
	if q, ok := ctx.Value(afterCommitKey{}).(*afterCommitQueue); ok {
		q.fns = append(q.fns, fn)
		return
	}
	fn(ctx)
}
