package auth_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authv1 "github.com/alipourhabibi/Hades/api/gen/api/auth/v1"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	"github.com/alipourhabibi/Hades/internal/hades/server/auth"
	"github.com/alipourhabibi/Hades/internal/hades/testsupport"
)

// A device login is held to the same token cap as CreateAPIToken. At the cap
// the poll is refused and the grant stays usable, so revoking a token lets the
// next poll succeed.
func TestPollDeviceToken_RespectsTheTokenCap(t *testing.T) {
	env := testsupport.NewEnv(t)
	alice := env.CreateUser(t, "alice", "alice@example.com")
	srv := auth.NewServer(&server.Dependencies{
		Logger:        env.Logger,
		UserDB:        env.DB.User(),
		SessionDB:     env.DB.Session(),
		APITokenDB:    env.DB.APIToken(),
		AuditLogDB:    env.DB.AuditLog(),
		DeviceGrantDB: env.DB.DeviceGrant(),
		Cache:         cache.NewMemoryCache(),
		UoW:           env.DB,
	})
	ctx := context.Background()
	aliceCtx := context.WithValue(ctx, constants.ContextKeyUser, alice)

	// Fill the cap.
	var last string
	for i := range 50 {
		row, err := env.DB.APIToken().Create(ctx, alice.Id, "t", "p", fmt.Sprintf("hash-%d", i), []string{"module:read"}, nil)
		require.NoError(t, err)
		last = row.ID.String()
	}

	code, err := srv.RequestDeviceCode(ctx, connect.NewRequest(&authv1.RequestDeviceCodeRequest{}))
	require.NoError(t, err)
	_, err = srv.ApproveDeviceGrant(aliceCtx, connect.NewRequest(&authv1.ApproveDeviceGrantRequest{UserCode: code.Msg.UserCode}))
	require.NoError(t, err)

	poll := func() (*connect.Response[authv1.PollDeviceTokenResponse], error) {
		return srv.PollDeviceToken(ctx, connect.NewRequest(&authv1.PollDeviceTokenRequest{DeviceCode: code.Msg.DeviceCode}))
	}

	_, err = poll()
	require.Error(t, err)
	assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))

	_, err = srv.RevokeAPIToken(aliceCtx, connect.NewRequest(&authv1.RevokeAPITokenRequest{Id: last}))
	require.NoError(t, err)

	resp, err := poll()
	require.NoError(t, err)
	assert.NotEmpty(t, resp.Msg.Token, "the grant still works once there is room")

	live := 0
	rows, err := env.DB.APIToken().ListByUserID(ctx, alice.Id, 100, 0)
	require.NoError(t, err)
	for _, r := range rows {
		if r.RevokedAt == nil && (r.ExpiresAt == nil || r.ExpiresAt.After(time.Now())) {
			live++
		}
	}
	assert.Equal(t, 50, live)
}
