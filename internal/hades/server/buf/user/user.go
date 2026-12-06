// Package bufuser implements buf.registry.owner.v1.UserService.
//
// Only GetCurrentUser is served. `buf registry whoami` calls it.
package bufuser

import (
	"context"

	"buf.build/gen/go/bufbuild/registry/connectrpc/go/buf/registry/owner/v1/ownerv1connect"
	ownerv1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/owner/v1"
	"connectrpc.com/connect"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	"github.com/alipourhabibi/Hades/utils/connerr"
	"github.com/alipourhabibi/Hades/utils/log"
)

// Server is the buf.registry.owner.v1.UserService adapter.
type Server struct {
	ownerv1connect.UnimplementedUserServiceHandler

	logger *log.LoggerWrapper
}

func NewServer(deps *server.Dependencies) *Server {
	return &Server{logger: deps.Logger}
}

// GetCurrentUser returns the user the auth interceptor put in the context.
// With no user it returns Unauthenticated, and buf prints "Not currently
// logged in".
func (s *Server) GetCurrentUser(
	ctx context.Context,
	_ *connect.Request[ownerv1.GetCurrentUserRequest],
) (*connect.Response[ownerv1.GetCurrentUserResponse], error) {
	u, ok := ctx.Value(constants.ContextKeyUser).(*identityv1.User)
	if !ok || u == nil {
		return nil, connerr.Unauthenticated("not authenticated")
	}

	resp, err := dto.ToGetCurrentUserResponsePB(u)
	if err != nil {
		s.logger.Error("failed to build the current user", "error", err, "procedure", "GetCurrentUser")
		return nil, err
	}
	return connect.NewResponse(resp), nil
}
