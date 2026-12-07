package auth_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authv1 "github.com/alipourhabibi/Hades/api/gen/api/auth/v1"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
)

type enrolled struct {
	ctx         context.Context
	secret      string
	backupCodes []string
	sessionID   uuid.UUID
	enrolCode   string
}

// enrol logs alice in, turns TOTP on, and returns a context that looks like
// one the interceptor builds for her session. It uses one TOTP attempt.
func (f *authFixture) enrol(t *testing.T, alice *identityv1.User) enrolled {
	t.Helper()
	ctx, sess := f.sessionCtx(t, alice)

	begin, err := f.srv.BeginEnrollTOTP(ctx, connect.NewRequest(&authv1.BeginEnrollTOTPRequest{Password: goodPassword}))
	require.NoError(t, err)
	code, err := totp.GenerateCode(begin.Msg.Secret, time.Now())
	require.NoError(t, err)
	_, err = f.srv.ConfirmEnrollTOTP(ctx, connect.NewRequest(&authv1.ConfirmEnrollTOTPRequest{Code: code}))
	require.NoError(t, err)

	return enrolled{ctx: ctx, secret: begin.Msg.Secret, backupCodes: begin.Msg.BackupCodes,
		sessionID: sess.ID, enrolCode: code}
}

func (f *authFixture) verify(ctx context.Context, code string) error {
	_, err := f.srv.VerifyTOTP(ctx, connect.NewRequest(&authv1.VerifyTOTPRequest{Code: code}))
	return err
}

func TestVerifyTOTPRefusesAReplayedCode(t *testing.T) {
	f := newAuthFixture(t)
	e := f.enrol(t, f.newUser(t, "alice", true))

	// The enrolment code was consumed, so it cannot be used again.
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(f.verify(e.ctx, e.enrolCode)))

	// The next step is still inside the skew window.
	next, err := totp.GenerateCode(e.secret, time.Now().Add(30*time.Second))
	require.NoError(t, err)
	require.NoError(t, f.verify(e.ctx, next))
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(f.verify(e.ctx, next)), "a code works once")

	sess, err := f.env.DB.Session().GetByID(context.Background(), e.sessionID)
	require.NoError(t, err)
	assert.True(t, sess.TOTPVerified, "a good code marks the session verified")
}

func TestVerifyTOTPAcceptsABackupCodeOnce(t *testing.T) {
	f := newAuthFixture(t)
	e := f.enrol(t, f.newUser(t, "alice", true))
	require.NotEmpty(t, e.backupCodes)

	require.NoError(t, f.verify(e.ctx, e.backupCodes[0]))
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(f.verify(e.ctx, e.backupCodes[0])))
	assert.NoError(t, f.verify(e.ctx, e.backupCodes[1]), "other backup codes still work")
}

// Five attempts per user per window. Enrolment used the first one.
func TestVerifyTOTPLimitsAttempts(t *testing.T) {
	f := newAuthFixture(t)
	e := f.enrol(t, f.newUser(t, "alice", true))

	for i := range 4 {
		assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(f.verify(e.ctx, "not-a-code")), "attempt %d", i+2)
	}
	assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(f.verify(e.ctx, "not-a-code")))
}

func TestBeginEnrollTOTPNeedsThePassword(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)
	ctx := context.WithValue(context.Background(), constants.ContextKeyUser, alice)

	_, err := f.srv.BeginEnrollTOTP(ctx, connect.NewRequest(&authv1.BeginEnrollTOTPRequest{Password: badPassword}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "a signed-in caller with a wrong password is not signed out")
}

// A signed-in caller who types a wrong password or code gets InvalidArgument,
// so the web app does not sign them out. VerifyTOTP is the second login step,
// the caller is not signed in yet, so it stays Unauthenticated.
func TestTOTPWrongSecretsFromASignedInCallerAreInvalidArgument(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)
	ctx, _ := f.sessionCtx(t, alice)

	_, err := f.srv.BeginEnrollTOTP(ctx, connect.NewRequest(&authv1.BeginEnrollTOTPRequest{Password: goodPassword}))
	require.NoError(t, err)
	_, err = f.srv.ConfirmEnrollTOTP(ctx, connect.NewRequest(&authv1.ConfirmEnrollTOTPRequest{Code: "000000"}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "ConfirmEnrollTOTP wrong code")

	e := f.enrol(t, f.newUser(t, "bob", true))
	_, err = f.srv.DisableTOTP(e.ctx, connect.NewRequest(&authv1.DisableTOTPRequest{Password: badPassword}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "DisableTOTP wrong password")

	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(f.verify(e.ctx, "not-a-code")), "VerifyTOTP wrong code")
}

// An enabled second factor cannot be replaced in one call.
func TestBeginEnrollTOTPRefusesWhenAlreadyEnabled(t *testing.T) {
	f := newAuthFixture(t)
	alice := f.newUser(t, "alice", true)
	e := f.enrol(t, alice)

	_, err := f.srv.BeginEnrollTOTP(e.ctx, connect.NewRequest(&authv1.BeginEnrollTOTPRequest{Password: goodPassword}))
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

	_, err = f.srv.DisableTOTP(e.ctx, connect.NewRequest(&authv1.DisableTOTPRequest{Password: goodPassword}))
	require.NoError(t, err)
	_, err = f.srv.BeginEnrollTOTP(e.ctx, connect.NewRequest(&authv1.BeginEnrollTOTPRequest{Password: goodPassword}))
	assert.NoError(t, err, "after disable, enrolment starts again")
}
