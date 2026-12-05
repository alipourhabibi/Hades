// Package apitoken stores personal API tokens.
package apitoken

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrNotFound is returned by RevokeByOwner when no matching, non-revoked token
// was found for the given (id, userID) pair.
var ErrNotFound = errors.New("token not found")

// ErrLimitReached is returned by CreateWithinLimit when the user already holds
// the most live tokens they may have.
var ErrLimitReached = errors.New("api token limit reached")

// Storage is the domain interface for API token persistence.
type Storage interface {
	Create(ctx context.Context, userID, name, prefix, tokenHash string, scopes []string, expiresAt *time.Time) (*Row, error)
	// CreateWithinLimit is Create, but only while the user holds fewer than
	// limit live tokens. Live means not revoked and not expired. The count and
	// the insert are one atomic step, so parallel requests cannot all pass the
	// check. It returns ErrLimitReached when the user is at the limit.
	CreateWithinLimit(ctx context.Context, limit int, userID, name, prefix, tokenHash string, scopes []string, expiresAt *time.Time) (*Row, error)
	GetByTokenHash(ctx context.Context, tokenHash string) (*Row, error)
	GetByID(ctx context.Context, id uuid.UUID) (*Row, error)
	// ListByUserID returns the user's tokens, revoked ones included, so that
	// APITokenStatus can report REVOKED rather than the row disappearing.
	ListByUserID(ctx context.Context, userID string, limit, offset int) ([]*Row, error)
	Revoke(ctx context.Context, id uuid.UUID) error
	// RevokeByOwner atomically revokes the token only if it is owned by userID.
	// Returns pgx.ErrNoRows if no matching token was found or ownership check fails.
	RevokeByOwner(ctx context.Context, id uuid.UUID, userID string) error
	UpdateLastUsed(ctx context.Context, id uuid.UUID) error
}

type Row struct {
	ID         uuid.UUID
	UserID     string
	Name       string
	Prefix     string
	TokenHash  string
	Scopes     []string
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
}
