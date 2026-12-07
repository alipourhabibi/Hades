package authorization_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/emptypb"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	authorizationsvc "github.com/alipourhabibi/Hades/internal/hades/server/authorization"
	"github.com/alipourhabibi/Hades/internal/hades/sessioncache"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/session"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/user"
	"github.com/alipourhabibi/Hades/internal/hades/testsupport"
	utilscrypto "github.com/alipourhabibi/Hades/utils/crypto"
)

// These tests send real HTTP requests through the auth interceptor. The
// handlers behind it are stubs. The interceptor picks its branch from the
// procedure name, and a direct call with connect.NewRequest has no name.

const (
	procProtected      = "/hades.api.registry.v1.ModuleService/UpdateModule"
	procOptional       = "/hades.api.registry.v1.ModuleService/GetModule"
	procLogin          = "/hades.api.auth.v1.AuthenticationService/Login"
	procLogout         = "/hades.api.auth.v1.AuthenticationService/Logout"
	procChangePassword = "/hades.api.auth.v1.AuthenticationService/ChangePassword"
	procResendEmail    = "/hades.api.auth.v1.AuthenticationService/ResendVerificationEmail"
	procVerifyTOTP     = "/hades.api.auth.v1.TOTPService/VerifyTOTP"
	procBufUpload      = "/buf.registry.module.v1.UploadService/Upload"
	// No service streams today. Any name shows the refusal.
	procStream = "/hades.test.v1.TestService/Watch"
)

// userHeader carries the id of the user the stub found in its context.
const userHeader = "X-Test-User"

// +03:30, so a zone bug shows up even on a UTC machine.
var tehran = time.FixedZone("tehran", 3*60*60+30*60)

type gate struct {
	env      *testsupport.Env
	authz    *authorizationsvc.Server
	sessions session.Storage
	users    user.Storage
	mem      *cache.MemoryCache
	url      string
	http     *http.Client
}

// newGate serves a stub for every procedure above behind the interceptor.
// With cached set, the session and user stores go through sessioncache.
func newGate(t *testing.T, cached bool) *gate {
	t.Helper()
	env := testsupport.NewEnv(t)
	mem := cache.NewMemoryCache()
	t.Cleanup(func() { _ = mem.Close() })

	sessions, users := env.DB.Session(), env.DB.User()
	if cached {
		sessions, users = sessioncache.Wrap(sessions, users, mem, env.Logger)
	}
	// The interceptor does not use the policy engine, so it is nil here.
	authz := authorizationsvc.NewServer(env.Logger, users, sessions, nil).
		WithAPITokenStorage(env.DB.APIToken()).
		WithTOTPSecretStorage(env.DB.TOTPSecret()).
		WithCache(mem)

	stub := func(ctx context.Context, _ *connect.Request[emptypb.Empty]) (*connect.Response[emptypb.Empty], error) {
		resp := connect.NewResponse(&emptypb.Empty{})
		who := "anonymous"
		if u, ok := ctx.Value(constants.ContextKeyUser).(*identityv1.User); ok {
			who = u.Id
		}
		resp.Header().Set(userHeader, who)
		return resp, nil
	}
	mux := http.NewServeMux()
	for _, proc := range []string{procProtected, procOptional, procLogin, procLogout, procChangePassword,
		procResendEmail, procVerifyTOTP, procBufUpload} {
		mux.Handle(proc, connect.NewUnaryHandler(proc, stub,
			connect.WithInterceptors(authz.NewAuthorizationInterceptor())))
	}
	mux.Handle(procStream, connect.NewServerStreamHandler(procStream,
		func(context.Context, *connect.Request[emptypb.Empty], *connect.ServerStream[emptypb.Empty]) error {
			return nil
		},
		connect.WithInterceptors(authz.NewAuthorizationInterceptor())))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return &gate{env: env, authz: authz, sessions: sessions, users: users, mem: mem, url: srv.URL, http: srv.Client()}
}

// call sends one request with the given Authorization header ("" for none).
// It returns the user the stub saw, or the error code.
func (g *gate) call(t *testing.T, proc, authHeader string) (string, connect.Code) {
	t.Helper()
	client := connect.NewClient[emptypb.Empty, emptypb.Empty](g.http, g.url+proc)
	req := connect.NewRequest(&emptypb.Empty{})
	if authHeader != "" {
		req.Header().Set("Authorization", authHeader)
	}
	resp, err := client.CallUnary(context.Background(), req)
	if err != nil {
		return "", connect.CodeOf(err)
	}
	return resp.Header().Get(userHeader), 0
}

// mustReach asserts the call got past the interceptor as the given user.
func (g *gate) mustReach(t *testing.T, proc, authHeader, wantUser string) {
	t.Helper()
	who, code := g.call(t, proc, authHeader)
	require.Equal(t, connect.Code(0), code, "%s should reach the handler", proc)
	assert.Equal(t, wantUser, who)
}

// mustRefuse asserts the interceptor refused with exactly code.
func (g *gate) mustRefuse(t *testing.T, proc, authHeader string, code connect.Code) {
	t.Helper()
	_, got := g.call(t, proc, authHeader)
	assert.Equal(t, code, got, "%s", proc)
}

func (g *gate) newUser(t *testing.T, name string, state identityv1.UserState, verified bool) *identityv1.User {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, g.env.DB.User().Create(ctx, name, name+"@example.com", "unused",
		identityv1.UserType_USER_TYPE_USER, state, "", ""))
	u, err := g.env.DB.User().GetByUsername(ctx, name)
	require.NoError(t, err)
	if verified {
		require.NoError(t, g.users.SetEmailVerified(ctx, u.Id))
	}
	return u
}

// newSession stores a session for u and returns its bearer header.
func (g *gate) newSession(t *testing.T, u *identityv1.User, idle, absolute time.Time) (string, *session.SessionRow) {
	t.Helper()
	raw, hash, err := utilscrypto.GenerateToken(utilscrypto.SessionTokenPrefix)
	require.NoError(t, err)
	_, err = g.sessions.CreateWithToken(context.Background(), u.Id, "session", hash, "127.0.0.1", "test", idle, absolute)
	require.NoError(t, err)
	row, err := g.sessions.GetByTokenHash(context.Background(), hash)
	require.NoError(t, err)
	return "Bearer " + raw, row
}

func (g *gate) liveSession(t *testing.T, u *identityv1.User) (string, *session.SessionRow) {
	t.Helper()
	now := time.Now().In(tehran)
	return g.newSession(t, u, now.Add(time.Hour), now.Add(2*time.Hour))
}

// newToken stores a personal access token for u and returns its bearer header.
func (g *gate) newToken(t *testing.T, u *identityv1.User, expiresAt *time.Time) (string, uuid.UUID) {
	t.Helper()
	raw, prefix, hash, err := utilscrypto.GenerateAPIToken()
	require.NoError(t, err)
	row, err := g.env.DB.APIToken().Create(context.Background(), u.Id, "test", prefix, hash, nil, expiresAt)
	require.NoError(t, err)
	return "Bearer " + raw, row.ID
}

func TestInterceptorRefusesMissingOrMalformedCredentials(t *testing.T) {
	g := newGate(t, false)

	g.mustRefuse(t, procProtected, "", connect.CodeUnauthenticated)
	g.mustRefuse(t, procProtected, "Basic x", connect.CodeUnauthenticated)
	g.mustRefuse(t, procProtected, "Bearer", connect.CodeUnauthenticated)
	g.mustRefuse(t, procProtected, "Bearer nottheformat", connect.CodeUnauthenticated)
	// A well-formed prefix with no row behind it.
	g.mustRefuse(t, procProtected, "Bearer "+utilscrypto.SessionTokenPrefix+"unknown", connect.CodeUnauthenticated)
	g.mustRefuse(t, procProtected, "Bearer "+utilscrypto.APITokenPrefix+"unknown", connect.CodeUnauthenticated)
}

func TestInterceptorLetsAnonymousCallersReachOpenProcedures(t *testing.T) {
	g := newGate(t, false)

	g.mustReach(t, procLogin, "", "anonymous")
	g.mustReach(t, procOptional, "", "anonymous")
	// A bad credential on an optional procedure is still refused.
	g.mustRefuse(t, procOptional, "Bearer nottheformat", connect.CodeUnauthenticated)
}

func TestInterceptorAcceptsALiveSession(t *testing.T) {
	g := newGate(t, false)
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)
	header, _ := g.liveSession(t, alice)

	g.mustReach(t, procProtected, header, alice.Id)
	g.mustReach(t, procOptional, header, alice.Id)
	// The scheme name is case-insensitive.
	g.mustReach(t, procProtected, "bearer"+header[len("Bearer"):], alice.Id)
}

func TestInterceptorRefusesARevokedSession(t *testing.T) {
	for name, cached := range map[string]bool{"direct": false, "sessioncache": true} {
		t.Run(name, func(t *testing.T) {
			g := newGate(t, cached)
			alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)
			header, row := g.liveSession(t, alice)

			g.mustReach(t, procProtected, header, alice.Id)
			// With the cache on, the first call stored the session, so the
			// revoke below must reach past a cached entry.
			_, hit, err := g.mem.Get(context.Background(), "sess:"+row.TokenHash)
			require.NoError(t, err)
			require.Equal(t, cached, hit)
			require.NoError(t, g.sessions.Revoke(context.Background(), row.ID))
			g.mustRefuse(t, procProtected, header, connect.CodeUnauthenticated)
		})
	}
}

func TestInterceptorRefusesAnExpiredSession(t *testing.T) {
	g := newGate(t, false)
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)
	now := time.Now().In(tehran)

	idleGone, _ := g.newSession(t, alice, now.Add(-time.Minute), now.Add(time.Hour))
	absoluteGone, _ := g.newSession(t, alice, now.Add(time.Hour), now.Add(-time.Minute))

	g.mustRefuse(t, procProtected, idleGone, connect.CodeUnauthenticated)
	g.mustRefuse(t, procProtected, absoluteGone, connect.CodeUnauthenticated)
}

func TestInterceptorHoldsATOTPPendingSessionToTheTOTPStep(t *testing.T) {
	g := newGate(t, false)
	ctx := context.Background()
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)
	require.NoError(t, g.env.DB.TOTPSecret().Upsert(ctx, alice.Id, "enc"))
	require.NoError(t, g.env.DB.TOTPSecret().Enable(ctx, alice.Id))
	header, row := g.liveSession(t, alice)
	require.False(t, row.TOTPVerified)

	g.mustReach(t, procVerifyTOTP, header, alice.Id)
	g.mustReach(t, procLogout, header, alice.Id)
	g.mustRefuse(t, procChangePassword, header, connect.CodeUnauthenticated)
	g.mustRefuse(t, procProtected, header, connect.CodeUnauthenticated)

	require.NoError(t, g.sessions.MarkTOTPVerified(ctx, row.ID))
	g.mustReach(t, procChangePassword, header, alice.Id)
}

func TestInterceptorHoldsAnUnverifiedEmailToTheVerifyStep(t *testing.T) {
	g := newGate(t, false)
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, false)
	header, _ := g.liveSession(t, alice)

	g.mustReach(t, procResendEmail, header, alice.Id)
	g.mustReach(t, procLogout, header, alice.Id)
	g.mustRefuse(t, procProtected, header, connect.CodeUnauthenticated)
}

func TestInterceptorKeepsSessionsAndTokensToTheirOwnProcedures(t *testing.T) {
	g := newGate(t, false)
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)
	sess, _ := g.liveSession(t, alice)
	pat, _ := g.newToken(t, alice, nil)

	g.mustRefuse(t, procChangePassword, pat, connect.CodePermissionDenied)
	g.mustRefuse(t, procBufUpload, sess, connect.CodePermissionDenied)

	g.mustReach(t, procChangePassword, sess, alice.Id)
	g.mustReach(t, procBufUpload, pat, alice.Id)
	g.mustReach(t, procProtected, pat, alice.Id)
}

func TestInterceptorRefusesARevokedOrExpiredToken(t *testing.T) {
	g := newGate(t, false)
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)

	revoked, id := g.newToken(t, alice, nil)
	g.mustReach(t, procProtected, revoked, alice.Id)
	require.NoError(t, g.env.DB.APIToken().Revoke(context.Background(), id))
	g.mustRefuse(t, procProtected, revoked, connect.CodeUnauthenticated)

	past := time.Now().Add(-time.Minute).In(tehran)
	expired, _ := g.newToken(t, alice, &past)
	g.mustRefuse(t, procProtected, expired, connect.CodeUnauthenticated)
}

// A deactivated account is refused on every procedure except Logout, so the
// user can still end their own session.
func TestInterceptorRefusesADeactivatedAccount(t *testing.T) {
	g := newGate(t, false)
	bob := g.newUser(t, "bob", identityv1.UserState_USER_STATE_DEACTIVATED, true)
	sess, _ := g.liveSession(t, bob)
	pat, _ := g.newToken(t, bob, nil)

	g.mustRefuse(t, procProtected, sess, connect.CodePermissionDenied)
	g.mustReach(t, procLogout, sess, bob.Id)
	g.mustRefuse(t, procProtected, pat, connect.CodePermissionDenied)
}

// UserFromToken serves callers outside Connect and applies the same rules.
func TestUserFromTokenAppliesTheInterceptorRules(t *testing.T) {
	g := newGate(t, false)
	ctx := context.Background()
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)
	sess, row := g.liveSession(t, alice)
	pat, _ := g.newToken(t, alice, nil)

	u, _, err := g.authz.UserFromToken(ctx, sess[len("Bearer "):])
	require.NoError(t, err)
	assert.Equal(t, alice.Id, u.Id)

	u, _, err = g.authz.UserFromToken(ctx, pat[len("Bearer "):])
	require.NoError(t, err)
	assert.Equal(t, alice.Id, u.Id)

	_, _, err = g.authz.UserFromToken(ctx, "nottheformat")
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	require.NoError(t, g.sessions.Revoke(ctx, row.ID))
	_, _, err = g.authz.UserFromToken(ctx, sess[len("Bearer "):])
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	// Outside Connect no procedure is exempt, so the email and TOTP gates
	// both hold.
	bob := g.newUser(t, "bob", identityv1.UserState_USER_STATE_ACTIVE, false)
	unverified, _ := g.liveSession(t, bob)
	_, _, err = g.authz.UserFromToken(ctx, unverified[len("Bearer "):])
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	carol := g.newUser(t, "carol", identityv1.UserState_USER_STATE_ACTIVE, true)
	require.NoError(t, g.env.DB.TOTPSecret().Upsert(ctx, carol.Id, "enc"))
	require.NoError(t, g.env.DB.TOTPSecret().Enable(ctx, carol.Id))
	pending, _ := g.liveSession(t, carol)
	_, _, err = g.authz.UserFromToken(ctx, pending[len("Bearer "):])
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

// Streams have no auth yet, so every stream is refused, even with a good
// session.
func TestInterceptorRefusesStreams(t *testing.T) {
	g := newGate(t, false)
	alice := g.newUser(t, "alice", identityv1.UserState_USER_STATE_ACTIVE, true)
	header, _ := g.liveSession(t, alice)

	client := connect.NewClient[emptypb.Empty, emptypb.Empty](g.http, g.url+procStream)
	req := connect.NewRequest(&emptypb.Empty{})
	req.Header().Set("Authorization", header)
	stream, err := client.CallServerStream(context.Background(), req)
	require.NoError(t, err)
	for stream.Receive() {
	}
	assert.Equal(t, connect.CodeUnimplemented, connect.CodeOf(stream.Err()))
	require.NoError(t, stream.Close())
}
