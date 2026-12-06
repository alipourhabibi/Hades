package sessioncache

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/session"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/user"
)

// fakeSessions is a session store in memory that counts reads.
type fakeSessions struct {
	session.Storage
	mu     sync.Mutex
	rows   map[uuid.UUID]*session.SessionRow
	reads  int
	onRead func() // runs inside GetByTokenHash, for the fill race
}

func (f *fakeSessions) GetByTokenHash(_ context.Context, hash string) (*session.SessionRow, error) {
	f.mu.Lock()
	f.reads++
	hook := f.onRead
	var out *session.SessionRow
	for _, r := range f.rows {
		if r.TokenHash == hash {
			c := *r
			out = &c
		}
	}
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if out == nil {
		return nil, sql.ErrNoRows
	}
	return out, nil
}

func (f *fakeSessions) GetByID(_ context.Context, id uuid.UUID) (*session.SessionRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rows[id]
	if !ok {
		return nil, sql.ErrNoRows
	}
	c := *r
	return &c, nil
}

func (f *fakeSessions) Revoke(_ context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	f.rows[id].RevokedAt = &now
	return nil
}

func (f *fakeSessions) RevokeAllForUser(_ context.Context, userID string, except uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for id, r := range f.rows {
		if r.UserID == userID && id != except {
			r.RevokedAt = &now
		}
	}
	return nil
}

func (f *fakeSessions) MarkTOTPVerified(_ context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[id].TOTPVerified = true
	return nil
}

func (f *fakeSessions) Touch(_ context.Context, id uuid.UUID, idle time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[id].IdleExpiresAt = idle
	f.rows[id].LastActivityAt = time.Now()
	return nil
}

// fakeUsers is a user store in memory that counts reads.
type fakeUsers struct {
	user.Storage
	mu       sync.Mutex
	users    map[string]*identityv1.User
	verified map[string]*time.Time
	reads    int
}

func (f *fakeUsers) GetByID(_ context.Context, id string) (*identityv1.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	u, ok := f.users[id]
	if !ok {
		return nil, sql.ErrNoRows
	}
	return &identityv1.User{Id: u.Id, Username: u.Username, Description: u.Description, State: u.State}, nil
}

func (f *fakeUsers) GetAuthFieldsByID(_ context.Context, id string) (*user.AuthFields, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if _, ok := f.users[id]; !ok {
		return nil, sql.ErrNoRows
	}
	return &user.AuthFields{ID: id, EmailVerifiedAt: f.verified[id]}, nil
}

func (f *fakeUsers) SetEmailVerified(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	f.verified[id] = &now
	return nil
}

func (f *fakeUsers) UpdatePassword(context.Context, string, string) error { return nil }

func (f *fakeUsers) Update(_ context.Context, id, desc, _ string) (*identityv1.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[id].Description = desc
	return f.users[id], nil
}

// ttlCache records the TTL of each Set and can fail Gets or Sets.
type ttlCache struct {
	cache.Cache
	mu      sync.Mutex
	ttls    map[string]time.Duration
	failGet bool
	failSet bool
}

func (c *ttlCache) Set(ctx context.Context, k, v string, ttl time.Duration) error {
	if c.failSet {
		return errors.New("cache down")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.mu.Lock()
	c.ttls[k] = ttl
	c.mu.Unlock()
	return c.Cache.Set(ctx, k, v, ttl)
}

func (c *ttlCache) Get(ctx context.Context, k string) (string, bool, error) {
	if c.failGet {
		return "", false, errors.New("cache down")
	}
	return c.Cache.Get(ctx, k)
}

const (
	userID = "0b9d8f6e-1c2a-4e3b-9f00-000000000001"
	hashA  = "hash-a"
	hashB  = "hash-b"
)

var (
	sessA = uuid.MustParse("00000000-0000-0000-0000-00000000000a")
	sessB = uuid.MustParse("00000000-0000-0000-0000-00000000000b")
)

type env struct {
	db    *fakeSessions
	udb   *fakeUsers
	cache *ttlCache
	s     *Sessions
	u     *Users
}

func newEnv(t *testing.T) *env {
	t.Helper()
	now := time.Now()
	row := func(id uuid.UUID, hash string) *session.SessionRow {
		return &session.SessionRow{
			ID: id, UserID: userID, TokenHash: hash, TOTPVerified: true,
			LastActivityAt: now, IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour),
		}
	}
	e := &env{
		db:    &fakeSessions{rows: map[uuid.UUID]*session.SessionRow{sessA: row(sessA, hashA), sessB: row(sessB, hashB)}},
		udb:   &fakeUsers{users: map[string]*identityv1.User{userID: {Id: userID, Username: "alice"}}, verified: map[string]*time.Time{userID: &now}},
		cache: &ttlCache{Cache: cache.NewMemoryCache(), ttls: map[string]time.Duration{}},
	}
	e.s, e.u = Wrap(e.db, e.udb, e.cache, nil)
	return e
}

func (e *env) reads() int { return e.db.reads + e.udb.reads }

func (e *env) lookup(t *testing.T, hash string) *Auth {
	t.Helper()
	a, err := Lookup(context.Background(), e.s, e.u, hash)
	require.NoError(t, err)
	return a
}

func TestHitReadsNothing(t *testing.T) {
	e := newEnv(t)
	first := e.lookup(t, hashA)
	before := e.reads()
	second := e.lookup(t, hashA)
	assert.Equal(t, before, e.reads(), "a hit must not read the database")
	assert.Equal(t, first.User.Username, second.User.Username)
	assert.Equal(t, first.Session.ID, second.Session.ID)
	assert.NotNil(t, second.EmailVerifiedAt)
}

func TestUncachedLookupReadsTheDatabase(t *testing.T) {
	e := newEnv(t)
	a, err := Lookup(context.Background(), e.db, e.udb, hashA)
	require.NoError(t, err)
	assert.Equal(t, "alice", a.User.Username)
	_, err = Lookup(context.Background(), e.db, e.udb, "nope")
	assert.ErrorIs(t, err, sql.ErrNoRows)
}

func TestEveryWriteIsSeenOnTheNextLookup(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		write func(e *env) error
		check func(t *testing.T, a *Auth)
	}{
		{"Revoke", func(e *env) error { return e.s.Revoke(ctx, sessA) },
			func(t *testing.T, a *Auth) { assert.NotNil(t, a.Session.RevokedAt) }},
		{"RevokeAllForUser", func(e *env) error { return e.s.RevokeAllForUser(ctx, userID, uuid.Nil) },
			func(t *testing.T, a *Auth) { assert.NotNil(t, a.Session.RevokedAt) }},
		{"RevokeAllForUser with the dashless id", func(e *env) error {
			return e.s.RevokeAllForUser(ctx, strings.ReplaceAll(userID, "-", ""), uuid.Nil)
		}, nil},
		{"MarkTOTPVerified", func(e *env) error {
			e.db.rows[sessA].TOTPVerified = false
			_ = e.cache.Delete(ctx, entryKey(hashA))
			return e.s.MarkTOTPVerified(ctx, sessA)
		}, func(t *testing.T, a *Auth) { assert.True(t, a.Session.TOTPVerified) }},
		{"SetEmailVerified", func(e *env) error { return e.u.SetEmailVerified(ctx, userID) }, nil},
		{"UpdatePassword", func(e *env) error { return e.u.UpdatePassword(ctx, userID, "h") }, nil},
		{"Update", func(e *env) error { _, err := e.u.Update(ctx, userID, "new", ""); return err },
			func(t *testing.T, a *Auth) { assert.Equal(t, "new", a.User.Description) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.lookup(t, hashA)
			e.lookup(t, hashB)
			require.NoError(t, tc.write(e))
			before := e.reads()
			a := e.lookup(t, hashA)
			assert.Greater(t, e.reads(), before, "the write must make the entry stale")
			if tc.check != nil {
				tc.check(t, a)
			}
		})
	}
}

func TestBumpWaitsForCommit(t *testing.T) {
	e := newEnv(t)
	e.lookup(t, hashA)

	txCtx, run := txkeys.WithAfterCommit(context.Background())
	require.NoError(t, e.s.Revoke(txCtx, sessA))
	// Inside the transaction nothing is bumped yet. A reader could fill the
	// cache now; the bump after commit must still beat it.
	before := e.reads()
	e.lookup(t, hashA)
	assert.Equal(t, before, e.reads(), "still the old entry before commit")

	run(context.Background())
	a := e.lookup(t, hashA)
	assert.NotNil(t, a.Session.RevokedAt, "after commit the revoke is seen")

	// A rolled back transaction never runs its queue.
	e2 := newEnv(t)
	e2.lookup(t, hashA)
	txCtx2, _ := txkeys.WithAfterCommit(context.Background())
	require.NoError(t, e2.s.RevokeAllForUser(txCtx2, userID, uuid.Nil))
	before = e2.reads()
	e2.lookup(t, hashA)
	assert.Equal(t, before, e2.reads(), "no bump without a commit")
}

// A revoke that lands between the version read and the store must leave an
// entry that is never used.
func TestFillRace(t *testing.T) {
	e := newEnv(t)
	calls := 0
	e.db.onRead = func() {
		calls++
		if calls == 2 { // the read after the version read
			e.db.onRead = nil
			require.NoError(t, e.s.Revoke(context.Background(), sessA))
		}
	}
	e.lookup(t, hashA)
	a := e.lookup(t, hashA)
	assert.NotNil(t, a.Session.RevokedAt, "the revoked session must not come from the cache")
}

func TestEvictedVersionIsAMiss(t *testing.T) {
	e := newEnv(t)
	e.lookup(t, hashA)
	require.NoError(t, e.cache.Delete(context.Background(), versionKey(userID)))
	before := e.reads()
	e.lookup(t, hashA)
	assert.Greater(t, e.reads(), before)
}

func TestEntryTTLStopsAtIdleExpiry(t *testing.T) {
	e := newEnv(t)
	e.db.rows[sessA].IdleExpiresAt = time.Now().Add(2 * time.Second)
	e.lookup(t, hashA)
	ttl := e.cache.ttls[entryKey(hashA)]
	assert.Positive(t, ttl)
	assert.LessOrEqual(t, ttl, 2*time.Second)

	e.db.rows[sessB].IdleExpiresAt = time.Now().Add(-time.Second)
	e.lookup(t, hashB)
	_, stored := e.cache.ttls[entryKey(hashB)]
	assert.False(t, stored, "an expired session is not cached")
}

func TestTouchDropsOnlyThatSession(t *testing.T) {
	e := newEnv(t)
	e.lookup(t, hashA)
	e.lookup(t, hashB)
	require.NoError(t, e.s.Touch(context.Background(), sessA, time.Now().Add(2*time.Hour)))

	before := e.reads()
	e.lookup(t, hashB)
	assert.Equal(t, before, e.reads(), "the user's other session stays cached")
	a := e.lookup(t, hashA)
	assert.Greater(t, e.reads(), before)
	assert.WithinDuration(t, time.Now().Add(2*time.Hour), a.Session.IdleExpiresAt, time.Minute)
}

func TestCacheDownReadsTheDatabase(t *testing.T) {
	e := newEnv(t)
	e.cache.failGet = true
	e.lookup(t, hashA)
	before := e.reads()
	e.lookup(t, hashA)
	assert.Greater(t, e.reads(), before)
	_, stored := e.cache.ttls[entryKey(hashA)]
	assert.False(t, stored, "nothing is stored while the cache cannot answer")
}

func TestEnabled(t *testing.T) {
	assert.True(t, Enabled(true, false), "postgres + redis")
	assert.True(t, Enabled(false, true), "sqlite + memory")
	assert.True(t, Enabled(true, true), "sqlite + redis")
	assert.False(t, Enabled(false, false), "postgres + memory")
}

// A cache that cannot be written must not fail or stop a write. ChangePassword
// revokes the other sessions after it updates the password; a bump error used
// to return first and leave them live in the database.
func TestFailedBumpDoesNotFailTheWrite(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.lookup(t, hashA)
	e.cache.failSet = true
	require.NoError(t, e.u.UpdatePassword(ctx, userID, "h"))
	require.NoError(t, e.s.RevokeAllForUser(ctx, userID, uuid.Nil))
	require.NoError(t, e.s.Revoke(ctx, sessB))
	require.NoError(t, e.u.SetEmailVerified(ctx, userID))
	_, err := e.u.Update(ctx, userID, "d", "")
	require.NoError(t, err)
	assert.NotNil(t, e.db.rows[sessA].RevokedAt, "the database write happened")
}

// A bump does not use the request's deadline: a client that hangs up during
// Logout must not leave the revoked session cached.
func TestBumpIgnoresACancelledRequest(t *testing.T) {
	e := newEnv(t)
	e.lookup(t, hashA)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, e.s.Revoke(ctx, sessA))
	a := e.lookup(t, hashA)
	assert.NotNil(t, a.Session.RevokedAt)
}

func TestCachedEntryHasNoClientAddress(t *testing.T) {
	e := newEnv(t)
	e.db.rows[sessA].IPAddress, e.db.rows[sessA].UserAgent = "203.0.113.9", "curl"
	e.lookup(t, hashA)
	raw, ok, err := e.cache.Get(context.Background(), entryKey(hashA))
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotContains(t, raw, "203.0.113.9")
	assert.NotContains(t, raw, "curl")
}
