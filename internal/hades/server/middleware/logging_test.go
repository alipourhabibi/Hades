package middleware

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	authv1 "github.com/alipourhabibi/Hades/api/gen/api/auth/v1"
	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/utils/log"
)

func TestRedactMessageHidesCredentialFields(t *testing.T) {
	cases := map[string]struct {
		in   proto.Message
		want proto.Message
	}{
		"password": {
			in:   &authv1.LoginRequest{Username: "alice", Password: "hunter2"},
			want: &authv1.LoginRequest{Username: "alice", Password: redactedPlaceholder},
		},
		"token and new password": {
			in:   &authv1.ResetPasswordRequest{Token: "t0k", NewPassword: "n3w"},
			want: &authv1.ResetPasswordRequest{Token: redactedPlaceholder, NewPassword: redactedPlaceholder},
		},
		"secret and backup codes": {
			in:   &authv1.BeginEnrollTOTPResponse{Secret: "JBSW", TotpUrl: "otpauth://x", BackupCodes: []string{"a", "b"}},
			want: &authv1.BeginEnrollTOTPResponse{Secret: redactedPlaceholder, TotpUrl: redactedPlaceholder},
		},
		"totp code, exact name": {
			in:   &authv1.VerifyTOTPRequest{Code: "123456"},
			want: &authv1.VerifyTOTPRequest{Code: redactedPlaceholder},
		},
		"oauth code and state, not provider": {
			in:   &authv1.OAuthCallbackRequest{Provider: authv1.OAuthProvider_OAUTH_PROVIDER_GITHUB, Code: "c", State: "s"},
			want: &authv1.OAuthCallbackRequest{Provider: authv1.OAuthProvider_OAUTH_PROVIDER_GITHUB, Code: redactedPlaceholder, State: redactedPlaceholder},
		},
		"nested token": {
			in:   &authv1.VerifyTOTPResponse{Login: &authv1.LoginResponse{Token: "hds_sess_x", PendingTotp: true}},
			want: &authv1.VerifyTOTPResponse{Login: &authv1.LoginResponse{Token: redactedPlaceholder}},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			before := proto.Clone(c.in)
			got := redactMessage(c.in)
			assert.True(t, proto.Equal(c.want, got), "got %v", got)
			assert.True(t, proto.Equal(before, c.in), "the caller's message must not change")
		})
	}
}

func TestRedactMessageReturnsACleanMessageAsIs(t *testing.T) {
	in := &authv1.LogoutRequest{}
	assert.Same(t, in, redactMessage(in))
	assert.Nil(t, redactMessage(nil))
}

func TestFormatHeadersLogsOnlyAllowlistedValues(t *testing.T) {
	h := http.Header{}
	h.Set("Content-Type", "application/proto")
	h.Add("Accept-Encoding", "zstd")
	h.Add("Accept-Encoding", "gzip")
	for _, name := range []string{"Authorization", "Cookie", "Set-Cookie", "Proxy-Authorization", "X-Api-Key"} {
		h.Set(name, "secret-"+name)
	}

	got := formatHeaders(h)

	assert.Equal(t, "application/proto", got["Content-Type"])
	assert.Equal(t, "gzip,zstd", got["Accept-Encoding"])
	for _, name := range []string{"Authorization", "Cookie", "Set-Cookie", "Proxy-Authorization", "X-Api-Key"} {
		assert.Equal(t, redactedPlaceholder, got[name], "%s keeps its name but not its value", name)
	}
}

// The interceptor writes the redacted body and headers, never the raw ones.
func TestRequestLoggingWritesNoCredential(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hades.log")
	logger, err := log.NewWithConfig(config.Logger{Level: "debug", Output: path})
	require.NoError(t, err)

	intercept := NewRequestLoggingInterceptor(logger)
	ok := intercept(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
		return connect.NewResponse(&authv1.LoginResponse{}), nil
	})
	fail := intercept(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
		return nil, connect.NewError(connect.CodeInternal, errors.New("boom"))
	})

	req := connect.NewRequest(&authv1.LoginRequest{Username: "alice", Password: "hunter2"})
	req.Header().Set("Authorization", "Bearer hds_sess_secret")
	_, err = ok(context.Background(), req)
	require.NoError(t, err)
	_, err = fail(context.Background(), req)
	require.Error(t, err)
	require.NoError(t, logger.Close())

	out, err := os.ReadFile(path) // #nosec G304 -- a path the test made
	require.NoError(t, err)
	assert.Contains(t, string(out), "alice")
	assert.Contains(t, string(out), "boom")
	assert.NotContains(t, string(out), "hunter2")
	assert.NotContains(t, string(out), "hds_sess_secret")
}

func TestIsServerFault(t *testing.T) {
	assert.True(t, isServerFault(connect.CodeInternal))
	assert.True(t, isServerFault(connect.CodeUnavailable))
	assert.False(t, isServerFault(connect.CodePermissionDenied))
	assert.False(t, isServerFault(connect.CodeInvalidArgument))
}
