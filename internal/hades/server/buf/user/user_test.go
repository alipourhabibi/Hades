package bufuser

import (
	"context"
	"testing"

	ownerv1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/owner/v1"
	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/utils/log"
)

func newServer(t *testing.T) *Server {
	t.Helper()
	logger, err := log.NewWithConfig(config.Logger{Level: "error", Output: "stdout"})
	require.NoError(t, err)
	return &Server{logger: logger}
}

func call(t *testing.T, ctx context.Context) (*connect.Response[ownerv1.GetCurrentUserResponse], error) {
	t.Helper()
	return newServer(t).GetCurrentUser(ctx, connect.NewRequest(&ownerv1.GetCurrentUserRequest{}))
}

func TestGetCurrentUserReturnsTheCallerWithATrimmedID(t *testing.T) {
	u := &identityv1.User{
		Id:         "e802afb4-4358-55c0-fe9e-adb4813df619",
		Username:   "alice",
		Type:       identityv1.UserType_USER_TYPE_USER,
		State:      identityv1.UserState_USER_STATE_ACTIVE,
		CreateTime: timestamppb.Now(),
		UpdateTime: timestamppb.Now(),
	}
	ctx := context.WithValue(context.Background(), constants.ContextKeyUser, u)

	resp, err := call(t, ctx)
	require.NoError(t, err)
	assert.Equal(t, "alice", resp.Msg.GetUser().GetName())
	assert.Equal(t, "e802afb4435855c0fe9eadb4813df619", resp.Msg.GetUser().GetId())
	require.NoError(t, protovalidate.Validate(resp.Msg))
}

// buf turns Unauthenticated into "Not currently logged in".
func TestGetCurrentUserWithNoUserIsUnauthenticated(t *testing.T) {
	_, err := call(t, context.Background())
	require.Error(t, err)
	assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

func TestGetCurrentUserWithABadStoredIDIsInternal(t *testing.T) {
	u := &identityv1.User{Id: "not-a-uuid", Username: "alice"}
	ctx := context.WithValue(context.Background(), constants.ContextKeyUser, u)

	_, err := call(t, ctx)
	require.Error(t, err)
	assert.Equal(t, connect.CodeInternal, connect.CodeOf(err))
}
