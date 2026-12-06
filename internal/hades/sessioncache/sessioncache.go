// Package sessioncache caches what the auth interceptor reads for a session
// token: the session row, the user, and when the email was verified.
//
// Every write that changes those goes through the Sessions and Users
// wrappers here. Each one bumps a version key for the user after the
// transaction commits. An entry is used only while its version still matches,
// so a revoke is seen on the next request, on every process that shares the
// cache. If a bump fails, the entry it missed lives at most entryTTL.
package sessioncache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/session"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/user"
	"github.com/alipourhabibi/Hades/utils/log"
)

const (
	// entryTTL bounds how long an entry lives if a bump is lost. It is a guess
	// at "long enough to hit, short enough not to matter", not a measurement.
	entryTTL = 30 * time.Second
	// versionTTL must outlive every entry. An expired version is a miss.
	versionTTL = 10 * time.Minute
	// bumpTimeout bounds a bump. It does not use the request's deadline, so a
	// client that hangs up during Logout cannot cancel it.
	bumpTimeout = 2 * time.Second
)

// Auth is what the auth interceptor needs for one session token.
// It is not a proto type: it joins a session row, which never leaves the
// server, with a user field the User message does not carry.
type Auth struct {
	Session         *session.SessionRow
	User            *identityv1.User
	EmailVerifiedAt *time.Time
}

// Enabled reports whether the session cache can be used. A revoke must reach
// every process. A shared Redis does that. SQLite runs in one process, so its
// in-process cache does too. PostgreSQL with the memory cache may be many
// pods with nothing shared, so it is off there.
func Enabled(redisCache, sqlite bool) bool {
	return redisCache || sqlite
}

// Wrap returns session and user stores that keep the cache in step with
// every write.
func Wrap(sessions session.Storage, users user.Storage, c cache.Cache, logger *log.LoggerWrapper) (*Sessions, *Users) {
	b := &bumper{cache: c, logger: logger}
	return &Sessions{Storage: sessions, users: users, cache: c, b: b}, &Users{Storage: users, b: b}
}

// Lookup returns the session, user and email-verified time for a token hash.
// With a wrapped session store it serves from the cache. Otherwise it reads
// the database. Store errors are returned as they are.
func Lookup(ctx context.Context, sessions session.Storage, users user.Storage, tokenHash string) (*Auth, error) {
	if s, ok := sessions.(*Sessions); ok {
		return s.lookup(ctx, tokenHash)
	}
	return read(ctx, sessions, users, tokenHash)
}

func read(ctx context.Context, sessions session.Storage, users user.Storage, tokenHash string) (*Auth, error) {
	sess, err := sessions.GetByTokenHash(ctx, tokenHash)
	if err != nil {
		return nil, err
	}
	return readUser(ctx, users, sess)
}

func readUser(ctx context.Context, users user.Storage, sess *session.SessionRow) (*Auth, error) {
	af, err := users.GetAuthFieldsByID(ctx, sess.UserID)
	if err != nil {
		return nil, err
	}
	u, err := users.GetByID(ctx, sess.UserID)
	if err != nil {
		return nil, err
	}
	return &Auth{Session: sess, User: u, EmailVerifiedAt: af.EmailVerifiedAt}, nil
}

// Sessions is a session.Storage that keeps the cache in step.
type Sessions struct {
	session.Storage
	users user.Storage
	cache cache.Cache
	b     *bumper
}

type entry struct {
	Version         string              `json:"v"`
	Session         *session.SessionRow `json:"s"`
	User            json.RawMessage     `json:"u"`
	EmailVerifiedAt *time.Time          `json:"e,omitempty"`
}

func entryKey(tokenHash string) string { return "sess:" + tokenHash }

// versionKey uses the canonical id. Callers pass ids with and without
// dashes, and two spellings would be two keys, so a bump would miss.
func versionKey(userID string) string {
	if id, err := uuid.Parse(userID); err == nil {
		userID = id.String()
	}
	return "sessver:" + userID
}

func (s *Sessions) lookup(ctx context.Context, tokenHash string) (*Auth, error) {
	var userID string
	if raw, ok, err := s.cache.Get(ctx, entryKey(tokenHash)); err == nil && ok {
		var e entry
		if json.Unmarshal([]byte(raw), &e) == nil && e.Session != nil {
			if v, ok, err := s.cache.Get(ctx, versionKey(e.Session.UserID)); err == nil && ok && v == e.Version {
				if a, err := e.auth(); err == nil {
					return a, nil
				}
			}
			userID = e.Session.UserID
		}
	}
	// A cache error is a miss. If the cache is down every request reads the
	// database, and nothing stale is served.

	if userID == "" {
		sess, err := s.GetByTokenHash(ctx, tokenHash)
		if err != nil {
			return nil, err
		}
		userID = sess.UserID
	}
	// Read the version before the rows. A write that lands after this read
	// bumps the version, so the entry stored below is never used.
	version := s.version(ctx, userID)
	a, err := read(ctx, s.Storage, s.users, tokenHash)
	if err != nil {
		return nil, err
	}
	if version != "" && a.Session.UserID == userID {
		s.store(ctx, tokenHash, version, a)
	}
	return a, nil
}

// version returns the user's current version, making one if there is none.
// It returns "" when the cache cannot answer, and nothing is stored then.
func (s *Sessions) version(ctx context.Context, userID string) string {
	v, ok, err := s.cache.Get(ctx, versionKey(userID))
	if err != nil {
		return ""
	}
	if ok {
		return v
	}
	v = newVersion()
	if err := s.cache.Set(ctx, versionKey(userID), v, versionTTL); err != nil {
		return ""
	}
	return v
}

func (s *Sessions) store(ctx context.Context, tokenHash, version string, a *Auth) {
	ttl := min(entryTTL, time.Until(a.Session.IdleExpiresAt))
	if ttl <= 0 {
		return
	}
	u, err := protojson.Marshal(a.User)
	if err != nil {
		return
	}
	// The interceptor does not read the client's address or agent, so they
	// stay out of the cache.
	sess := *a.Session
	sess.IPAddress, sess.UserAgent = "", ""
	raw, err := json.Marshal(entry{Version: version, Session: &sess, User: u, EmailVerifiedAt: a.EmailVerifiedAt})
	if err != nil {
		return
	}
	_ = s.cache.Set(ctx, entryKey(tokenHash), string(raw), ttl)
}

func (e *entry) auth() (*Auth, error) {
	u := &identityv1.User{}
	if err := protojson.Unmarshal(e.User, u); err != nil {
		return nil, err
	}
	return &Auth{Session: e.Session, User: u, EmailVerifiedAt: e.EmailVerifiedAt}, nil
}

func newVersion() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// bumper makes cache entries stale after a write commits.
//
// A bump never fails the write. The write is committed by then, and the
// caller has more to do: ChangePassword still has to revoke the other
// sessions. A failed bump is logged, and the entry it missed lives at most
// entryTTL.
type bumper struct {
	cache  cache.Cache
	logger *log.LoggerWrapper
}

func (b *bumper) run(ctx context.Context, what string, fn func(context.Context) error) {
	txkeys.AfterCommit(ctx, func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bumpTimeout)
		defer cancel()
		if err := fn(ctx); err != nil && b.logger != nil {
			b.logger.Error("session cache: could not clear an entry; it lives until its TTL",
				"what", what, "error", err, "ttl", entryTTL.String())
		}
	})
}

// user makes every entry for userID stale.
func (b *bumper) user(ctx context.Context, userID string) {
	b.run(ctx, "user "+userID, func(ctx context.Context) error {
		return b.cache.Set(ctx, versionKey(userID), newVersion(), versionTTL)
	})
}

// session makes the entries of the session with this id stale. It reads the
// row after the write, so a failed read cannot block the write.
func (s *Sessions) session(ctx context.Context, id uuid.UUID) {
	row, err := s.GetByID(ctx, id)
	if err != nil {
		if s.b.logger != nil {
			s.b.logger.Error("session cache: could not read the session to clear it", "session_id", id, "error", err)
		}
		return
	}
	s.b.user(ctx, row.UserID)
}

func (s *Sessions) Revoke(ctx context.Context, id uuid.UUID) error {
	if err := s.Storage.Revoke(ctx, id); err != nil {
		return err
	}
	s.session(ctx, id)
	return nil
}

func (s *Sessions) RevokeAllForUser(ctx context.Context, userID string, exceptID uuid.UUID) error {
	if err := s.Storage.RevokeAllForUser(ctx, userID, exceptID); err != nil {
		return err
	}
	s.b.user(ctx, userID)
	return nil
}

func (s *Sessions) MarkTOTPVerified(ctx context.Context, id uuid.UUID) error {
	if err := s.Storage.MarkTOTPVerified(ctx, id); err != nil {
		return err
	}
	s.session(ctx, id)
	return nil
}

// Touch drops only this session's entry. Bumping the user would make every
// session the user has miss.
func (s *Sessions) Touch(ctx context.Context, id uuid.UUID, idleExpires time.Time) error {
	if err := s.Storage.Touch(ctx, id, idleExpires); err != nil {
		return err
	}
	// The touch worked. If the row cannot be read, the entry ends at its TTL.
	if row, err := s.GetByID(ctx, id); err == nil {
		s.b.run(ctx, "touch", func(ctx context.Context) error {
			return s.cache.Delete(ctx, entryKey(row.TokenHash))
		})
	} else if s.b.logger != nil {
		s.b.logger.Error("session cache: could not read the session to clear it", "session_id", id, "error", err)
	}
	return nil
}

// Users is a user.Storage that keeps the cache in step.
type Users struct {
	user.Storage
	b *bumper
}

func (u *Users) Update(ctx context.Context, userID, description, url string) (*identityv1.User, error) {
	out, err := u.Storage.Update(ctx, userID, description, url)
	if err != nil {
		return nil, err
	}
	u.b.user(ctx, userID)
	return out, nil
}

func (u *Users) SetEmailVerified(ctx context.Context, userID string) error {
	if err := u.Storage.SetEmailVerified(ctx, userID); err != nil {
		return err
	}
	u.b.user(ctx, userID)
	return nil
}

func (u *Users) UpdatePassword(ctx context.Context, userID, newHash string) error {
	if err := u.Storage.UpdatePassword(ctx, userID, newHash); err != nil {
		return err
	}
	u.b.user(ctx, userID)
	return nil
}

var (
	_ session.Storage = (*Sessions)(nil)
	_ user.Storage    = (*Users)(nil)
)
