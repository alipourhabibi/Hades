package auth_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authv1 "github.com/alipourhabibi/Hades/api/gen/api/auth/v1"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	utilscrypto "github.com/alipourhabibi/Hades/utils/crypto"
)

const newPassword = "a brand new passphrase"

// newResetToken stores a reset token for u. RequestPasswordReset only makes
// one when mail is wired, so the test writes the row through storage.
func (f *authFixture) newResetToken(t *testing.T, u *identityv1.User, expiresAt time.Time) string {
	t.Helper()
	raw, hash, err := utilscrypto.GenerateToken("")
	require.NoError(t, err)
	require.NoError(t, f.env.DB.PasswordReset().Create(context.Background(), u.Id, hash, expiresAt))
	return raw
}

func (f *authFixture) reset(token string) error {
	_, err := f.srv.ResetPassword(context.Background(), connect.NewRequest(&authv1.ResetPasswordRequest{
		Token: token, NewPassword: newPassword,
	}))
	return err
}

func TestResetPasswordWorksOnce(t *testing.T) {
	f := newAuthFixture(t)
	ctx := context.Background()
	alice := f.newUser(t, "alice", true)
	_, err := f.login("alice", goodPassword)
	require.NoError(t, err)
	sessions, err := f.env.DB.Session().ListByUserID(ctx, alice.Id)
	require.NoError(t, err)
	require.Len(t, sessions, 1)

	token := f.newResetToken(t, alice, time.Now().Add(time.Hour).In(tehran))
	require.NoError(t, f.reset(token))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(f.reset(token)), "a used token is refused")

	// The reset ends every session that existed before it.
	old, err := f.env.DB.Session().GetByID(ctx, sessions[0].ID)
	require.NoError(t, err)
	assert.NotNil(t, old.RevokedAt)

	_, err = f.login("alice", goodPassword)
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err), "the old password is gone")
	_, err = f.login("alice", newPassword)
	assert.NoError(t, err)
}

func TestResetPasswordRefusesAnExpiredToken(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)

	token := f.newResetToken(t, alice, time.Now().Add(-time.Minute).In(tehran))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(f.reset(token)))

	_, err := f.login("alice", goodPassword)
	assert.NoError(t, err, "a refused reset leaves the password alone")
}

func TestResetPasswordRefusesAnUnknownToken(t *testing.T) {
	f := newAuthFixture(t)

	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(f.reset("no-such-token")))
}

// A user who resets because they were locked out can log in afterwards.
func TestResetPasswordClearsTheLockout(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)
	require.NoError(t, f.env.DB.User().LockUntil(context.Background(), alice.Id, time.Now().Add(time.Hour).In(tehran)))
	_, err := f.login("alice", goodPassword)
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))

	require.NoError(t, f.reset(f.newResetToken(t, alice, time.Now().Add(time.Hour).In(tehran))))

	_, err = f.login("alice", newPassword)
	assert.NoError(t, err)
}
