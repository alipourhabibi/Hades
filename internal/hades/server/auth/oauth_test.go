package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	dbuser "github.com/alipourhabibi/Hades/internal/hades/storage/db/user"
	"github.com/alipourhabibi/Hades/utils/connerr"
)

// newStubProviderClient returns an http.Client whose requests are all served by
// the given handler, so the provider API can be faked without touching the
// network.
func newStubProviderClient(t *testing.T, handler http.HandlerFunc) (*http.Client, func()) {
	t.Helper()
	srv := httptest.NewServer(handler)
	client := srv.Client()
	client.Transport = rewriteHost{base: client.Transport, target: srv.Listener.Addr().String()}
	return client, srv.Close
}

// rewriteHost redirects every request to the test server regardless of the URL
// the caller asked for.
type rewriteHost struct {
	base   http.RoundTripper
	target string
}

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = r.target
	return r.base.RoundTrip(clone)
}

func TestFetchGitHubProfile_UsesVerifiedPrimaryEmail(t *testing.T) {
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`{"id": 4242, "login": "alice", "email": "public-but-unverified@example.com"}`))
		case "/user/emails":
			_, _ = w.Write([]byte(`[
				{"email": "other@example.com", "primary": false, "verified": true},
				{"email": "real@example.com", "primary": true, "verified": true}
			]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer closeFn()

	uid, email, err := fetchGitHubProfile(client)

	require.NoError(t, err)
	assert.Equal(t, "4242", uid)
	// The profile email must be ignored: any GitHub account can set it to an
	// address it does not own, which would allow claiming another Hades account.
	assert.Equal(t, "real@example.com", email)
}

func TestFetchGitHubProfile_RejectsUnverifiedPrimaryEmail(t *testing.T) {
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`{"id": 4242, "login": "alice"}`))
		case "/user/emails":
			_, _ = w.Write([]byte(`[{"email": "victim@example.com", "primary": true, "verified": false}]`))
		}
	})
	defer closeFn()

	_, _, err := fetchGitHubProfile(client)

	require.Error(t, err)
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

func TestFetchGitHubProfile_RejectsNonOKStatus(t *testing.T) {
	// A 401 body unmarshals cleanly into the zero-value struct, producing
	// uid "0" and an empty email, which would then be looked up as a real
	// identity. The status must be checked before parsing.
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message": "Bad credentials"}`))
	})
	defer closeFn()

	uid, email, err := fetchGitHubProfile(client)

	require.Error(t, err)
	assert.Empty(t, uid)
	assert.Empty(t, email)
}

func TestFetchGitHubProfile_RejectsZeroAccountID(t *testing.T) {
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	defer closeFn()

	_, _, err := fetchGitHubProfile(client)
	require.Error(t, err)
}

func TestFetchGoogleProfile_RequiresEmailVerified(t *testing.T) {
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sub": "1234", "email": "victim@example.com", "email_verified": false}`))
	})
	defer closeFn()

	_, _, err := fetchGoogleProfile(client)

	require.Error(t, err)
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

func TestFetchGoogleProfile_AcceptsVerifiedEmail(t *testing.T) {
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sub": "1234", "email": "real@example.com", "email_verified": true}`))
	})
	defer closeFn()

	uid, email, err := fetchGoogleProfile(client)

	require.NoError(t, err)
	assert.Equal(t, "1234", uid)
	assert.Equal(t, "real@example.com", email)
}

func TestFetchGoogleProfile_RejectsNonOKStatus(t *testing.T) {
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error": "denied"}`))
	})
	defer closeFn()

	_, _, err := fetchGoogleProfile(client)
	require.Error(t, err)
}

// takenUsers answers GetByUsername from a set. The other methods are not used.
type takenUsers struct {
	dbuser.Storage
	taken map[string]bool
}

func (u takenUsers) GetByUsername(_ context.Context, name string) (*identityv1.User, error) {
	if u.taken[name] {
		return &identityv1.User{Username: name}, nil
	}
	return nil, connerr.ErrNotFound
}

// The username becomes a buf owner, so it must pass buf's owner rule, and the
// whoami reply built from it must pass buf's validator.
func TestGenerateOAuthUsername_IsAValidBufOwner(t *testing.T) {
	googleID := "123456789012345678901" // 21 digits, the longest Google subject seen
	s := &Server{userStorage: takenUsers{taken: map[string]bool{
		"github-42":                 true,
		"google-" + googleID:        true,
		"google-" + googleID + "-1": true,
	}}}

	cases := map[string]string{
		"github-7":                  "7",
		"github-42-1":               "42",
		"google-" + googleID + "-2": googleID,
	}
	for want, uid := range cases {
		provider := strings.SplitN(want, "-", 2)[0]
		got, err := s.generateOAuthUsername(context.Background(), provider, uid)
		require.NoError(t, err)
		assert.Equal(t, want, got)
		require.NoError(t, constants.ValidateOwnerName(got))

		reply, err := dto.ToGetCurrentUserResponsePB(&identityv1.User{
			Id:         "e802afb4-4358-45c0-be9e-adb4813df619",
			Username:   got,
			CreateTime: timestamppb.Now(),
			UpdateTime: timestamppb.Now(),
			State:      identityv1.UserState_USER_STATE_ACTIVE,
		})
		require.NoError(t, err)
		require.NoError(t, protovalidate.Validate(reply), "username %q", got)
	}
}

// A generated name may still land on a name the operator reserved. It is
// skipped like a taken one.
func TestGenerateOAuthUsername_SkipsAConfiguredReservedName(t *testing.T) {
	s := &Server{userStorage: takenUsers{taken: map[string]bool{}}, reservedOwners: config.OwnerNames{"github-7"}}
	got, err := s.generateOAuthUsername(context.Background(), "github", "7")
	require.NoError(t, err)
	assert.Equal(t, "github-7-1", got)
}

func TestFetchGoogleProfile_RejectsEmptySubject(t *testing.T) {
	client, closeFn := newStubProviderClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"email": "a@example.com", "email_verified": true}`))
	})
	defer closeFn()

	_, _, err := fetchGoogleProfile(client)
	require.Error(t, err)
}
