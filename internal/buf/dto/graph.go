package dto

import (
	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/bufid"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commitdep"
)

// Graph is the dependency graph as the handler produces it.
//
// Declared here rather than taking commit.Graph so this package keeps its
// single direction of dependency: the adapters import dto, and dto imports no
// handler.
type Graph struct {
	Commits []*registryv1.Commit
	Edges   []commitdep.Edge
}

// ToGetGraphResponsePB builds the GetGraph reply.
func ToGetGraphResponsePB(in *Graph) (*modulev1.GetGraphResponse, error) {
	graph, err := ToBufGraphPB(in)
	if err != nil {
		return nil, err
	}
	return &modulev1.GetGraphResponse{Graph: graph}, nil
}

// ToBufGraphPB converts a dependency graph to the buf.build wire type.
//
// The edges are the point. buf builds its DAG from Graph.edges and calls
// TopoSort on it to find a module's transitive dependencies, so a response with
// commits and no edges says every module depends on nothing. That is what this
// endpoint returned for the life of the project.
func ToBufGraphPB(in *Graph) (*modulev1.Graph, error) {
	commits := make([]*modulev1.Commit, 0, len(in.Commits))
	for _, c := range in.Commits {
		cmt, err := ToCommitPB(c)
		if err != nil {
			return nil, err
		}
		commits = append(commits, cmt)
	}

	edges := make([]*modulev1.Graph_Edge, 0, len(in.Edges))
	for _, e := range in.Edges {
		from, err := bufid.TrimRequired(e.CommitID)
		if err != nil {
			return nil, err
		}
		to, err := bufid.TrimRequired(e.DepCommitID)
		if err != nil {
			return nil, err
		}
		edges = append(edges, &modulev1.Graph_Edge{
			FromNode: &modulev1.Graph_Node{CommitId: from},
			ToNode:   &modulev1.Graph_Node{CommitId: to},
		})
	}

	return &modulev1.Graph{
		Commits: commits,
		Edges:   edges,
		// Only set when a graph spans registries, which needs the legacy
		// federation path in v1beta1. Hades serves one registry.
		RegistryCommitIds: nil,
	}, nil
}
