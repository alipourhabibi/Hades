// Package bufcommits implements the buf.build CommitService protocol adapter.
// It translates buf.build wire types to internal types and delegates all
// business logic to the commits.Handler.
package bufcommits

import (
	"context"

	"buf.build/gen/go/bufbuild/registry/connectrpc/go/buf/registry/module/v1/modulev1connect"
	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	"connectrpc.com/connect"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/bufref"
	commit "github.com/alipourhabibi/Hades/internal/hades/server/commit"
	"github.com/alipourhabibi/Hades/utils/log"
)

// commitsProvider is the interface the Server delegates to.
// commits.Handler satisfies it; tests can provide a fake.
type commitsProvider interface {
	GetCommits(ctx context.Context, commitIDs []string, moduleRefs []*registryv1.ModuleRef) ([]*registryv1.Commit, error)
}

// Server is the buf.build protocol adapter for commit queries.
// All business logic lives in commits.Handler (own handler).
type Server struct {
	modulev1connect.UnimplementedCommitServiceHandler

	handler commitsProvider
	refs    *bufref.Resolver
	logger  *log.LoggerWrapper
}

func NewServer(deps *server.Dependencies) *Server {
	return &Server{
		logger:  deps.Logger,
		handler: commit.NewHandler(deps),
		refs:    bufref.NewFromDeps(deps),
	}
}

func (s *Server) GetCommits(ctx context.Context, req *connect.Request[modulev1.GetCommitsRequest]) (*connect.Response[modulev1.GetCommitsResponse], error) {
	// The refs are bucketed for one round trip. dto.ToGetCommitsResponsePB puts
	// them back in request order, which buf relies on.
	var commitIDs []string
	var moduleRefs []*registryv1.ModuleRef
	// refs records how each ref must be matched on the way back.
	refs := make([]dto.CommitRef, 0, len(req.Msg.ResourceRefs))

	for _, r := range req.Msg.ResourceRefs {
		t, err := s.refs.Resolve(ctx, r)
		if err != nil {
			return nil, err
		}
		switch {
		case t.CommitID != "":
			commitIDs = append(commitIDs, t.CommitID)
			refs = append(refs, dto.CommitRef{CommitID: t.CommitID})
		case t.Module.GetId() != "":
			moduleRefs = append(moduleRefs, t.Module)
			refs = append(refs, dto.CommitRef{ModuleID: t.Module.GetId()})
		default:
			moduleRefs = append(moduleRefs, t.Module)
			refs = append(refs, dto.CommitRef{ModuleName: t.Module.GetOwner() + "/" + t.Module.GetModule()})
		}
	}

	result, err := s.handler.GetCommits(ctx, commitIDs, moduleRefs)
	if err != nil {
		return nil, err
	}

	resp, err := dto.ToGetCommitsResponsePB(refs, result)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}
