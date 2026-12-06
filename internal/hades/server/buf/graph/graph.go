// Package bufgraph implements the buf.build GraphService protocol adapter.
// It translates buf.build wire types to internal types and delegates all
// business logic to the graph.Handler.
package bufgraph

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

// graphProvider is the interface the Server delegates to.
// graph.Handler satisfies it; tests can provide a fake.
type graphProvider interface {
	GetGraph(ctx context.Context, commitIDs []string, moduleRefs []*registryv1.ModuleRef) (*commit.Graph, error)
}

// Server is the buf.build protocol adapter for the graph query.
// All business logic lives in graph.Handler (own handler).
type Server struct {
	modulev1connect.UnimplementedGraphServiceHandler

	handler graphProvider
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

func (s *Server) GetGraph(ctx context.Context, req *connect.Request[modulev1.GetGraphRequest]) (*connect.Response[modulev1.GetGraphResponse], error) {
	var commitIDs []string
	var moduleRefs []*registryv1.ModuleRef

	// buf names every node by owner/module and its commit id in ref, so the
	// ref has to be read: the head is the wrong commit for a pinned dep.
	for _, r := range req.Msg.ResourceRefs {
		t, err := s.refs.Resolve(ctx, r)
		if err != nil {
			return nil, err
		}
		if t.CommitID != "" {
			commitIDs = append(commitIDs, t.CommitID)
		} else {
			moduleRefs = append(moduleRefs, t.Module)
		}
	}

	result, err := s.handler.GetGraph(ctx, commitIDs, moduleRefs)
	if err != nil {
		return nil, err
	}

	resp, err := dto.ToGetGraphResponsePB(&dto.Graph{Commits: result.Commits, Edges: result.Edges})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}
