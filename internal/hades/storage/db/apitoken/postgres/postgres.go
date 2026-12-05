// Package postgres provides the PostgreSQL implementation of apitoken.Storage.
package postgres

import (
	"context"
	"time"

	"github.com/alipourhabibi/Hades/internal/hades/storage/db/apitoken"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
	"github.com/google/uuid"
	pgx "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// APITokenStorage implements apitoken.Storage against PostgreSQL.
type APITokenStorage struct {
	pool *pgxpool.Pool
}

// New creates an APITokenStorage backed by a connection pool.
func New(pool *pgxpool.Pool) *APITokenStorage {
	return &APITokenStorage{pool: pool}
}

var _ apitoken.Storage = (*APITokenStorage)(nil)

func (s *APITokenStorage) q(ctx context.Context) txkeys.PgxQuerier {
	if tx, ok := txkeys.PgxTxFromContext(ctx); ok {
		return tx
	}
	return s.pool
}

// #nosec G101 -- a column list, not a credential: "token_hash" is the column that stores one.
const apiTokenColumns = `id, user_id, name, prefix, token_hash, COALESCE(scopes, '{}'),
		        expires_at, last_used_at, revoked_at, create_time`

func scanAPITokenRow(r pgx.Row) (*apitoken.Row, error) {
	row := &apitoken.Row{}
	err := r.Scan(&row.ID, &row.UserID, &row.Name, &row.Prefix, &row.TokenHash, &row.Scopes,
		&row.ExpiresAt, &row.LastUsedAt, &row.RevokedAt, &row.CreatedAt)
	if err != nil {
		return nil, err
	}
	return row, nil
}

func (s *APITokenStorage) Create(ctx context.Context, userID, name, prefix, tokenHash string, scopes []string, expiresAt *time.Time) (*apitoken.Row, error) {
	return scanAPITokenRow(s.q(ctx).QueryRow(ctx,
		`INSERT INTO api_tokens (user_id, name, prefix, token_hash, scopes, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+apiTokenColumns,
		userID, name, prefix, tokenHash, scopes, expiresAt,
	))
}

// CreateWithinLimit locks the user row first. Each statement in READ COMMITTED
// gets a new snapshot, so the count after the lock sees every token that
// committed before it. One statement would not work: its snapshot is taken
// before the lock wait.
func (s *APITokenStorage) CreateWithinLimit(ctx context.Context, limit int, userID, name, prefix, tokenHash string, scopes []string, expiresAt *time.Time) (*apitoken.Row, error) {
	var row *apitoken.Row
	err := s.inTx(ctx, func(q txkeys.PgxQuerier) error {
		var one int
		if err := q.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&one); err != nil {
			return err
		}
		var live int
		if err := q.QueryRow(ctx,
			`SELECT COUNT(*) FROM api_tokens
			 WHERE user_id = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > NOW())`,
			userID).Scan(&live); err != nil {
			return err
		}
		if live >= limit {
			return apitoken.ErrLimitReached
		}
		var err error
		row, err = scanAPITokenRow(q.QueryRow(ctx,
			`INSERT INTO api_tokens (user_id, name, prefix, token_hash, scopes, expires_at)
			 VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+apiTokenColumns,
			userID, name, prefix, tokenHash, scopes, expiresAt,
		))
		return err
	})
	return row, err
}

// inTx runs fn in the caller's transaction, or in a new one.
func (s *APITokenStorage) inTx(ctx context.Context, fn func(txkeys.PgxQuerier) error) error {
	if tx, ok := txkeys.PgxTxFromContext(ctx); ok {
		return fn(tx)
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(tx) })
}

func (s *APITokenStorage) GetByTokenHash(ctx context.Context, tokenHash string) (*apitoken.Row, error) {
	return scanAPITokenRow(s.q(ctx).QueryRow(ctx, `SELECT `+apiTokenColumns+` FROM api_tokens WHERE token_hash = $1`, tokenHash))
}

func (s *APITokenStorage) GetByID(ctx context.Context, id uuid.UUID) (*apitoken.Row, error) {
	return scanAPITokenRow(s.q(ctx).QueryRow(ctx, `SELECT `+apiTokenColumns+` FROM api_tokens WHERE id = $1`, id))
}

func (s *APITokenStorage) ListByUserID(ctx context.Context, userID string, limit, offset int) ([]*apitoken.Row, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.q(ctx).Query(ctx,
		// Revoked tokens are included. Filtering them out made
		// APITokenStatus.REVOKED unreachable, so a user could never see that a
		// token had been revoked: it simply vanished from the list, which reads
		// the same as "it was never there". A revoked token is inert, so
		// showing it costs nothing and answers "did that revocation work".
		`SELECT `+apiTokenColumns+` FROM api_tokens WHERE user_id = $1 ORDER BY create_time DESC LIMIT $2 OFFSET $3`,
		userID, limit, offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*apitoken.Row
	for rows.Next() {
		row := &apitoken.Row{}
		if err := rows.Scan(&row.ID, &row.UserID, &row.Name, &row.Prefix, &row.TokenHash, &row.Scopes,
			&row.ExpiresAt, &row.LastUsedAt, &row.RevokedAt, &row.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *APITokenStorage) Revoke(ctx context.Context, id uuid.UUID) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE api_tokens SET revoked_at = NOW() WHERE id = $1`, id)
	return err
}

func (s *APITokenStorage) RevokeByOwner(ctx context.Context, id uuid.UUID, userID string) error {
	ct, err := s.q(ctx).Exec(ctx,
		`UPDATE api_tokens SET revoked_at = NOW() WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`,
		id, userID,
	)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return apitoken.ErrNotFound
	}
	return nil
}

func (s *APITokenStorage) UpdateLastUsed(ctx context.Context, id uuid.UUID) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE api_tokens SET last_used_at = NOW() WHERE id = $1`, id)
	return err
}
