// Package bufcommits implements the buf.build CommitService protocol adapter.
// It translates buf.build wire types to internal types and delegates all
// business logic to the commits.Handler.
package bufcommits

import (
	"context"
	"fmt"

	"buf.build/gen/go/bufbuild/registry/connectrpc/go/buf/registry/module/v1/modulev1connect"
	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	"connectrpc.com/connect"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/bufid"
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

// refKind says how one requested ref is matched against the result set.
// Exactly one field is set.
type refKind struct {
	byCommitID   string
	byModuleID   string
	byModuleName string
}

func (s *Server) GetCommits(ctx context.Context, req *connect.Request[modulev1.GetCommitsRequest]) (*connect.Response[modulev1.GetCommitsResponse], error) {
	// Reject label/generic name refs before routing.
	for _, r := range req.Msg.ResourceRefs {
		if r.GetName().GetLabelName() != "" || r.GetName().GetRef() != "" {
			return nil, connerr.Unimplemented("label refs and generic refs are not yet supported; use a module owner/name or a direct commit id")
		}
	}

	// The refs are bucketed for one round trip and put back in request order
	// afterwards.
	//
	// Order and count are part of the contract, not a detail: buf checks that it
	// got as many commits as it asked for and then reads them by position, so a
	// response that bucketed ids before names would attach the wrong module to
	// a commit. That is worse than an error, and it was latent only because
	// every buf caller happens to send refs of a single kind.
	var commitIDs []string
	var moduleRefs []*registryv1.ModuleRef
	// kinds records how each ref must be matched on the way back.
	kinds := make([]refKind, 0, len(req.Msg.ResourceRefs))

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
				kinds = append(kinds, refKind{byCommitID: bufid.Trim(r.GetId())})
			case resource.ResourceTypeModule:
				moduleRefs = append(moduleRefs, &registryv1.ModuleRef{Id: r.GetId()})
				kinds = append(kinds, refKind{byModuleID: bufid.Trim(r.GetId())})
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
			kinds = append(kinds, refKind{byModuleName: r.GetName().GetOwner() + "/" + r.GetName().GetModule()})
		}
	}

	result, err := s.handler.GetCommits(ctx, commitIDs, moduleRefs)
	if err != nil {
		return nil, err
	}

	byCommitID := make(map[string]*registryv1.Commit, len(result))
	byModuleID := make(map[string]*registryv1.Commit, len(result))
	byModuleName := make(map[string]*registryv1.Commit, len(result))
	for _, c := range result {
		byCommitID[bufid.Trim(c.GetId())] = c
		byModuleID[bufid.Trim(c.GetModuleId())] = c
		if m := c.GetModule(); m.GetName() != "" {
			byModuleName[m.GetOwnerName()+"/"+m.GetName()] = c
		}
	}

	moduleV1Commits := make([]*modulev1.Commit, 0, len(kinds))
	for i, k := range kinds {
		var c *registryv1.Commit
		switch {
		case k.byCommitID != "":
			c = byCommitID[k.byCommitID]
		case k.byModuleID != "":
			c = byModuleID[k.byModuleID]
		default:
			c = byModuleName[k.byModuleName]
		}
		if c == nil {
			// A short response is worse than an error. buf would take the
			// count mismatch as a protocol failure, and if the counts happened
			// to line up it would pair a commit with the wrong ref.
			return nil, connerr.NotFound(fmt.Sprintf(
				"no commit for resource_refs[%d]", i))
		}
		cmt, err := dto.ToCommitPB(c)
		if err != nil {
			return nil, err
		}
		moduleV1Commits = append(moduleV1Commits, cmt)
	}

	return &connect.Response[modulev1.GetCommitsResponse]{
		Msg: &modulev1.GetCommitsResponse{Commits: moduleV1Commits},
	}, nil
}
