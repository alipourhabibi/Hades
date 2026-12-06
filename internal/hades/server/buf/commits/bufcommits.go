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
	commit "github.com/alipourhabibi/Hades/internal/hades/server/commit"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/resource"
	"github.com/alipourhabibi/Hades/utils/connerr"
	"github.com/alipourhabibi/Hades/utils/log"
)

// commitsProvider is the interface the Server delegates to.
// commits.Handler satisfies it; tests can provide a fake.
type commitsProvider interface {
	GetCommits(ctx context.Context, commitIDs []string, moduleRefs []*registryv1.ModuleRef) ([]*registryv1.Commit, error)
}

// resourceResolver resolves a resource UUID to its type.
type resourceResolver interface {
	ResolveType(ctx context.Context, id string) (resource.ResourceType, error)
}

// Server is the buf.build protocol adapter for commit queries.
// All business logic lives in commits.Handler (own handler).
type Server struct {
	modulev1connect.UnimplementedCommitServiceHandler

	handler  commitsProvider
	resolver resourceResolver
	logger   *log.LoggerWrapper
}

func NewServer(deps *server.Dependencies) *Server {
	return &Server{
		logger:   deps.Logger,
		handler:  commit.NewHandler(deps),
		resolver: deps.ResourceDB,
	}
}

func (s *Server) GetCommits(ctx context.Context, req *connect.Request[modulev1.GetCommitsRequest]) (*connect.Response[modulev1.GetCommitsResponse], error) {
	// Reject label/generic name refs before routing.
	for _, r := range req.Msg.ResourceRefs {
		if r.GetName().GetLabelName() != "" || r.GetName().GetRef() != "" {
			return nil, connerr.Unimplemented("label refs and generic refs are not yet supported; use a module owner/name or a direct commit id")
		}
	}

	// The refs are bucketed for one round trip. dto.ToGetCommitsResponsePB puts
	// them back in request order, which buf relies on.
	var commitIDs []string
	var moduleRefs []*registryv1.ModuleRef
	// refs records how each ref must be matched on the way back.
	refs := make([]dto.CommitRef, 0, len(req.Msg.ResourceRefs))

	for _, r := range req.Msg.ResourceRefs {
		if r.GetId() != "" {
			rt, err := s.resolver.ResolveType(ctx, r.GetId())
			if err != nil {
				// Translated rather than returned raw. The error interceptor
				// flattens anything that is not already a connect error to
				// Internal, so an unregistered id surfaced as a 500 and a
				// database failure surfaced as whatever the driver produced.
				return nil, connerr.FromDB(err)
			}
			switch rt {
			case resource.ResourceTypeCommit:
				commitIDs = append(commitIDs, r.GetId())
				refs = append(refs, dto.CommitRef{CommitID: r.GetId()})
			case resource.ResourceTypeModule:
				moduleRefs = append(moduleRefs, &registryv1.ModuleRef{Id: r.GetId()})
				refs = append(refs, dto.CommitRef{ModuleID: r.GetId()})
			case resource.ResourceTypeLabel:
				return nil, connerr.Unimplemented("label refs are not yet supported in GetCommits")
			default:
				return nil, connerr.Unimplemented("unknown resource type for id: " + r.GetId())
			}
		} else {
			moduleRefs = append(moduleRefs, &registryv1.ModuleRef{
				Owner:  r.GetName().GetOwner(),
				Module: r.GetName().GetModule(),
			})
			refs = append(refs, dto.CommitRef{ModuleName: r.GetName().GetOwner() + "/" + r.GetName().GetModule()})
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
