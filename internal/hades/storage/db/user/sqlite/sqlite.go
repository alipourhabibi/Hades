// Package sqlite provides SQLite-backed implementations of all storage interfaces.
package sqlite

import (
	"context"
	"database/sql"
	"time"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sqltypes"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sqlutil"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/user"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SQLiteUserStorage implements user.Storage using database/sql with SQLite.
type SQLiteUserStorage struct {
	db *sql.DB
}

func NewUser(db *sql.DB) *SQLiteUserStorage {
	return &SQLiteUserStorage{db: db}
}

func (s *SQLiteUserStorage) q(ctx context.Context) txkeys.SQLQuerier {
	if tx, ok := txkeys.SQLTxFromContext(ctx); ok {
		return tx
	}
	return s.db
}

func scanSQLiteUser(row *sql.Row) (*identityv1.User, error) {
	u := &identityv1.User{}
	var createTime, updateTime sqltypes.Time
	err := row.Scan(
		&u.Id, &createTime, &updateTime,
		&u.Username, &u.Email,
		&u.Type, &u.State, &u.Description, &u.Url,
	)
	if err != nil {
		// sql.ErrNoRows is returned unchanged. The PostgreSQL implementation
		// returns the raw driver error here, and translating on one backend
		// but not the other meant the same lookup produced a different status
		// depending on which was configured. Translation happens once, at the
		// handler boundary, through connerr.FromDB.
		return nil, err
	}
	u.Id = sqlutil.Canonical(u.Id)
	u.CreateTime = timestamppb.New(createTime.V)
	u.UpdateTime = timestamppb.New(updateTime.V)
	return u, nil
}

// sqliteUserColumns deliberately omits the password column. identityv1.User is
// what every read handler returns to the caller, so a hash loaded into
// User.Password would travel out over the wire; nothing reads it from there,
// and password checks go through GetAuthFields* instead.
const sqliteUserColumns = `id, create_time, update_time, username, email, type, state, description, url`

func (s *SQLiteUserStorage) GetByUsername(ctx context.Context, username string) (*identityv1.User, error) {
	return scanSQLiteUser(s.q(ctx).QueryRowContext(ctx,
		`SELECT `+sqliteUserColumns+` FROM users WHERE username = ?`, username))
}

func (s *SQLiteUserStorage) GetByID(ctx context.Context, id string) (*identityv1.User, error) {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	id = sqlutil.ID(id)
	return scanSQLiteUser(s.q(ctx).QueryRowContext(ctx,
		`SELECT `+sqliteUserColumns+` FROM users WHERE id = ?`, id))
}

// GetByEmail returns the user account with the given email address.
//
// Only real user accounts are considered. Organisations live in the same table
// with an empty email, so a lookup for "" would otherwise match an org row and
// hand a caller an organisation identity; the empty-email guard and the type
// filter each independently prevent that.
func (s *SQLiteUserStorage) GetByEmail(ctx context.Context, email string) (*identityv1.User, error) {
	if email == "" {
		return nil, sql.ErrNoRows
	}
	return scanSQLiteUser(s.q(ctx).QueryRowContext(ctx,
		`SELECT `+sqliteUserColumns+` FROM users WHERE email = ? AND email <> '' AND type = 2`, email))
}

func (s *SQLiteUserStorage) GetAuthFieldsByUsername(ctx context.Context, username string) (*user.AuthFields, error) {
	af := &user.AuthFields{}
	var emailVerifiedAt, lockedUntil sqltypes.NullTime
	err := s.q(ctx).QueryRowContext(ctx,
		`SELECT id, username, email, password,
		        email_verified_at, COALESCE(failed_login_count,0), locked_until
		 FROM users WHERE username = ?`, username,
	).Scan(&af.ID, &af.Username, &af.Email, &af.PasswordHash,
		&emailVerifiedAt, &af.FailedLoginCount, &lockedUntil)
	if err != nil {
		return nil, err
	}
	af.ID = sqlutil.Canonical(af.ID)
	af.EmailVerifiedAt = emailVerifiedAt.Ptr()
	af.LockedUntil = lockedUntil.Ptr()
	return af, nil
}

func (s *SQLiteUserStorage) GetAuthFieldsByID(ctx context.Context, id string) (*user.AuthFields, error) {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	id = sqlutil.ID(id)
	af := &user.AuthFields{}
	var emailVerifiedAt, lockedUntil sqltypes.NullTime
	err := s.q(ctx).QueryRowContext(ctx,
		`SELECT id, username, email, password,
		        email_verified_at, COALESCE(failed_login_count,0), locked_until
		 FROM users WHERE id = ?`, id,
	).Scan(&af.ID, &af.Username, &af.Email, &af.PasswordHash,
		&emailVerifiedAt, &af.FailedLoginCount, &lockedUntil)
	if err != nil {
		return nil, err
	}
	af.ID = sqlutil.Canonical(af.ID)
	af.EmailVerifiedAt = emailVerifiedAt.Ptr()
	af.LockedUntil = lockedUntil.Ptr()
	return af, nil
}

func (s *SQLiteUserStorage) Create(ctx context.Context, username, email, password string, t identityv1.UserType, status identityv1.UserState, description, url string) error {
	_, err := s.q(ctx).ExecContext(ctx,
		`INSERT INTO users (username, email, password, type, state, description, url)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		username, email, password, t, status, description, url,
	)
	return err
}

// List returns users whose username contains query. See the PostgreSQL
// implementation for why the term is escaped and the page is bounded.
func (s *SQLiteUserStorage) List(ctx context.Context, query string, limit, offset int) ([]*identityv1.User, error) {
	rows, err := s.q(ctx).QueryContext(ctx,
		`SELECT `+sqliteUserColumns+`
		 FROM users
		 WHERE type = 2
		   AND (? = '' OR username LIKE '%' || ? || '%' ESCAPE '\')
		 ORDER BY username LIMIT ?+0 OFFSET ?`,
		query, sqlutil.LikePrefix(query), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSQLiteUsers(rows)
}

func scanSQLiteUsers(rows *sql.Rows) ([]*identityv1.User, error) {
	var users []*identityv1.User
	for rows.Next() {
		u := &identityv1.User{}
		var createTime, updateTime sqltypes.Time
		if err := rows.Scan(
			&u.Id, &createTime, &updateTime,
			&u.Username, &u.Email,
			&u.Type, &u.State, &u.Description, &u.Url,
		); err != nil {
			return nil, err
		}
		u.Id = sqlutil.Canonical(u.Id)
		u.CreateTime = timestamppb.New(createTime.V)
		u.UpdateTime = timestamppb.New(updateTime.V)
		users = append(users, u)
	}
	return users, rows.Err()
}

func (s *SQLiteUserStorage) Update(ctx context.Context, userID, description, url string) (*identityv1.User, error) {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	userID = sqlutil.ID(userID)
	_, err := s.q(ctx).ExecContext(ctx,
		`UPDATE users SET description=?, url=?, update_time=datetime('now') WHERE id=?`,
		description, url, userID,
	)
	if err != nil {
		return nil, err
	}
	return s.GetByID(ctx, userID)
}

func (s *SQLiteUserStorage) IncrementFailedLogins(ctx context.Context, userID string) (int, error) {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	userID = sqlutil.ID(userID)
	var n int
	err := s.q(ctx).QueryRowContext(ctx,
		`UPDATE users SET failed_login_count = failed_login_count + 1, update_time = datetime('now') WHERE id = ? RETURNING failed_login_count`, userID).Scan(&n)
	return n, err
}

// ResetFailedLogins clears the failed-login counter and any active lockout.
// The two are cleared together: a successful login or a password reset must
// leave the account usable, and leaving locked_until set would keep it locked.
func (s *SQLiteUserStorage) ResetFailedLogins(ctx context.Context, userID string) error {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	userID = sqlutil.ID(userID)
	_, err := s.q(ctx).ExecContext(ctx,
		`UPDATE users SET failed_login_count = 0, locked_until = NULL, update_time = datetime('now') WHERE id = ?`,
		userID)
	return err
}

func (s *SQLiteUserStorage) LockUntil(ctx context.Context, userID string, until time.Time) error {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	userID = sqlutil.ID(userID)
	_, err := s.q(ctx).ExecContext(ctx,
		`UPDATE users SET locked_until = ?, update_time = datetime('now') WHERE id = ?`, until, userID)
	return err
}

func (s *SQLiteUserStorage) SetEmailVerified(ctx context.Context, userID string) error {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	userID = sqlutil.ID(userID)
	_, err := s.q(ctx).ExecContext(ctx,
		`UPDATE users SET email_verified_at = datetime('now'), update_time = datetime('now') WHERE id = ?`, userID)
	return err
}

func (s *SQLiteUserStorage) UpdatePassword(ctx context.Context, userID, newHash string) error {
	// SQLite stores identifiers without hyphens; see sqlutil.ID.
	userID = sqlutil.ID(userID)
	_, err := s.q(ctx).ExecContext(ctx,
		`UPDATE users SET password = ?, update_time = datetime('now') WHERE id = ?`, newHash, userID)
	return err
}

var _ user.Storage = (*SQLiteUserStorage)(nil)
