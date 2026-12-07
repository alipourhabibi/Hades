package auth_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	authv1 "github.com/alipourhabibi/Hades/api/gen/api/auth/v1"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	"github.com/alipourhabibi/Hades/internal/hades/server/auth"
	dbsession "github.com/alipourhabibi/Hades/internal/hades/storage/db/session"
	"github.com/alipourhabibi/Hades/internal/hades/testsupport"
	utilscrypto "github.com/alipourhabibi/Hades/utils/crypto"
)

const (
	goodPassword = "correct horse battery"
	badPassword  = "wrong horse battery"
	// A fixed test key. TOTP secrets are encrypted with it at rest.
	testTOTPKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
)

// +03:30, so a zone bug shows up even on a UTC machine.
var tehran = time.FixedZone("tehran", 3*60*60+30*60)

type authFixture struct {
	env *testsupport.Env
	srv *auth.Server
}

// newAuthFixture builds the auth handlers on SQLite. Lockout is 3 attempts
// and 15 minutes, so the tests stay under the login rate limit.
func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	env := testsupport.NewEnv(t)
	mem := cache.NewMemoryCache()
	t.Cleanup(func() { _ = mem.Close() })

	srv := auth.NewServer(&server.Dependencies{
		Logger:          env.Logger,
		UserDB:          env.DB.User(),
		SessionDB:       env.DB.Session(),
		PasswordResetDB: env.DB.PasswordReset(),
		AuditLogDB:      env.DB.AuditLog(),
		TOTPSecretDB:    env.DB.TOTPSecret(),
		BackupCodeDB:    env.DB.BackupCode(),
		UoW:             env.DB,
		Cache:           mem,
		AuthConfig: config.AuthConfig{
			Password: config.PasswordConfig{BcryptCost: bcrypt.MinCost},
			Lockout:  config.LockoutConfig{MaxAttempts: 3, CooldownMinutes: 15},
		},
		TOTPConfig: config.TOTPConfig{EncryptionKey: testTOTPKey},
	})
	return &authFixture{env: env, srv: srv}
}

// newUser stores an active user with goodPassword.
func (f *authFixture) newUser(t *testing.T, name string, verified bool) *identityv1.User {
	t.Helper()
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte(goodPassword), bcrypt.MinCost)
	require.NoError(t, err)
	require.NoError(t, f.env.DB.User().Create(ctx, name, name+"@example.com", string(hash),
		identityv1.UserType_USER_TYPE_USER, identityv1.UserState_USER_STATE_ACTIVE, "", ""))
	u, err := f.env.DB.User().GetByUsername(ctx, name)
	require.NoError(t, err)
	if verified {
		require.NoError(t, f.env.DB.User().SetEmailVerified(ctx, u.Id))
	}
	return u
}

func (f *authFixture) login(name, password string) (*connect.Response[authv1.LoginResponse], error) {
	return f.srv.Login(context.Background(), connect.NewRequest(&authv1.LoginRequest{Username: name, Password: password}))
}

func (f *authFixture) auditCount(t *testing.T, u *identityv1.User, event authv1.AuditEventType) int {
	t.Helper()
	rows, err := f.env.DB.AuditLog().List(context.Background(), u.Id, 50, 0)
	require.NoError(t, err)
	n := 0
	for _, r := range rows {
		if r.EventType == event {
			n++
		}
	}
	return n
}

func TestLoginLocksTheAccountAfterTooManyWrongPasswords(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)

	for range 3 {
		_, err := f.login("alice", badPassword)
		require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	}

	_, err := f.login("alice", goodPassword)
	assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err), "the right password is refused while locked")
	assert.Equal(t, 1, f.auditCount(t, alice, authv1.AuditEventType_AUDIT_EVENT_TYPE_ACCOUNT_LOCKED))

	af, err := f.env.DB.User().GetAuthFieldsByID(context.Background(), alice.Id)
	require.NoError(t, err)
	require.NotNil(t, af.LockedUntil)
	assert.WithinDuration(t, time.Now().Add(15*time.Minute), *af.LockedUntil, time.Minute)
}

func TestLoginResetsTheCounterOnSuccess(t *testing.T) {
	f := newAuthFixture(t)
	f.newUser(t, "alice", true)

	for range 2 {
		for range 2 {
			_, err := f.login("alice", badPassword)
			require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
		}
		resp, err := f.login("alice", goodPassword)
		require.NoError(t, err, "two misses then a hit must not lock")
		assert.NotEmpty(t, resp.Msg.Token)
	}
}

func TestLoginRefusesAnUnverifiedEmail(t *testing.T) {
	f := newAuthFixture(t)
	f.newUser(t, "alice", false)

	_, err := f.login("alice", goodPassword)
	assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

// sessionCtx logs u in and returns a context like the one the interceptor
// builds, plus the session row.
func (f *authFixture) sessionCtx(t *testing.T, u *identityv1.User) (context.Context, *dbsession.SessionRow) {
	t.Helper()
	resp, err := f.login(u.Username, goodPassword)
	require.NoError(t, err)
	row, err := f.env.DB.Session().GetByTokenHash(context.Background(), utilscrypto.HashToken(resp.Msg.Token))
	require.NoError(t, err)
	ctx := context.WithValue(context.Background(), constants.ContextKeyUser, u)
	return context.WithValue(ctx, constants.ContextKeyAuthorization, resp.Msg.Token), row
}

func TestLogoutRevokesTheSession(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)
	ctx, row := f.sessionCtx(t, alice)

	_, err := f.srv.Logout(ctx, connect.NewRequest(&authv1.LogoutRequest{}))
	require.NoError(t, err)

	after, err := f.env.DB.Session().GetByID(context.Background(), row.ID)
	require.NoError(t, err)
	assert.NotNil(t, after.RevokedAt)
	assert.Equal(t, 1, f.auditCount(t, alice, authv1.AuditEventType_AUDIT_EVENT_TYPE_LOGOUT))
}

func TestChangePasswordChecksTheOldOneAndEndsEverySession(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)
	ctx, row := f.sessionCtx(t, alice)
	change := func(old, next string) error {
		_, err := f.srv.ChangePassword(ctx, connect.NewRequest(&authv1.ChangePasswordRequest{OldPassword: old, NewPassword: next}))
		return err
	}

	// A wrong old password is a wrong field. Unauthenticated made the web app
	// sign the user out, and the session must still be live after it.
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(change(badPassword, newPassword)))
	still, err := f.env.DB.Session().GetByID(context.Background(), row.ID)
	require.NoError(t, err)
	assert.Nil(t, still.RevokedAt, "a wrong old password does not end the session")
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(change(goodPassword, "short")))
	require.NoError(t, change(goodPassword, newPassword))

	// The caller's own session ends too.
	after, err := f.env.DB.Session().GetByID(context.Background(), row.ID)
	require.NoError(t, err)
	assert.NotNil(t, after.RevokedAt)

	_, err = f.login("alice", goodPassword)
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	_, err = f.login("alice", newPassword)
	assert.NoError(t, err)
}

func TestLoginRefusesAnUnknownUser(t *testing.T) {
	f := newAuthFixture(t)

	_, err := f.login("nobody", goodPassword)
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}
