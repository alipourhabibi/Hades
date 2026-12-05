package commit

import (
	"context"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commitdep"
	"github.com/alipourhabibi/Hades/utils/connerr"
)

// GetCommits returns commits for the given refs. Used by the buf/commits adapter.
func (h *Handler) GetCommits(ctx context.Context, commitIDs []string, moduleRefs []*registryv1.ModuleRef) ([]*registryv1.Commit, error) {
	user, _ := ctx.Value(constants.ContextKeyUser).(*identityv1.User)

	var result []*registryv1.Commit

	for _, id := range commitIDs {
		cmt, err := h.commitDBStorage.GetCommitById(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := h.authz.CheckReadAccess(ctx, user, []*registryv1.Module{cmt.Module}); err != nil {
			return nil, err
		}
		result = append(result, cmt)
	}

	if len(moduleRefs) > 0 {
		modules, err := h.moduleDBStorage.GetModulesByRefs(ctx, moduleRefs...)
		if err != nil {
			return nil, err
		}
		if err := h.authz.CheckReadAccess(ctx, user, modules); err != nil {
			return nil, err
		}
		commits, err := h.commitDBStorage.GetCommitByOwnerModule(ctx, moduleRefs)
		if err != nil {
			return nil, err
		}
		result = append(result, commits...)
	}

	return result, nil
}

// Graph is the dependency graph for a set of roots: every commit reachable
// through dependency edges, and the edges themselves.
//
// It is a struct rather than two returns because the edges are meaningless
// without the commits they join, and a caller that took only one would build a
// graph with dangling nodes.
type Graph struct {
	Commits []*registryv1.Commit
	Edges   []commitdep.Edge
}

// GetGraph returns the dependency graph for the given refs. Used by the
// buf/graph adapter.
//
// This used to be a copy of GetCommits: it resolved the roots and returned
// them, walked nothing and produced no edges. buf builds its DAG from the edges
// and calls TopoSort on it, so with none every remote module looked like it had
// no dependencies and no dependency tree ever resolved.
func (h *Handler) GetGraph(ctx context.Context, commitIDs []string, moduleRefs []*registryv1.ModuleRef) (*Graph, error) {
	user, _ := ctx.Value(constants.ContextKeyUser).(*identityv1.User)

	roots, err := h.resolveRoots(ctx, user, commitIDs, moduleRefs)
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 {
		return &Graph{}, nil
	}
	if h.commitDepDB == nil {
		return &Graph{Commits: roots}, nil
	}

	rootIDs := make([]string, 0, len(roots))
	for _, c := range roots {
		rootIDs = append(rootIDs, c.Id)
	}
	reachable, edges, err := h.commitDepDB.Closure(ctx, rootIDs)
	if err != nil {
		return nil, connerr.FromDB(err)
	}

	// Load every commit the walk reached that is not already a root, and check
	// read access on each.
	//
	// Reachability is not permission. A public module may depend on one the
	// caller cannot read, and returning that commit because an edge pointed at
	// it would disclose it. CheckReadAccess runs on the dependency's module, not
	// on the module that named it.
	have := make(map[string]struct{}, len(roots))
	for _, c := range roots {
		have[c.Id] = struct{}{}
	}
	result := roots
	for _, id := range reachable {
		if _, ok := have[id]; ok {
			continue
		}
		cmt, err := h.commitDBStorage.GetCommitById(ctx, id)
		if err != nil {
			return nil, connerr.FromDB(err)
		}
		modules, err := h.moduleDBStorage.GetModulesByRefs(ctx, &registryv1.ModuleRef{Id: cmt.ModuleId})
		if err != nil {
			return nil, connerr.FromDB(err)
		}
		if err := h.authz.CheckReadAccess(ctx, user, modules); err != nil {
			return nil, err
		}
		have[id] = struct{}{}
		result = append(result, cmt)
	}

	return &Graph{Commits: result, Edges: edges}, nil
}

// resolveRoots turns the requested refs into the commits the walk starts from,
// checking read access on each.
func (h *Handler) resolveRoots(
	ctx context.Context,
	user *identityv1.User,
	commitIDs []string,
	moduleRefs []*registryv1.ModuleRef,
) ([]*registryv1.Commit, error) {
	var roots []*registryv1.Commit

	for _, id := range commitIDs {
		cmt, err := h.commitDBStorage.GetCommitById(ctx, id)
		if err != nil {
			return nil, connerr.FromDB(err)
		}
		modules, err := h.moduleDBStorage.GetModulesByRefs(ctx, &registryv1.ModuleRef{Id: cmt.ModuleId})
		if err != nil {
			return nil, connerr.FromDB(err)
		}
		if err := h.authz.CheckReadAccess(ctx, user, modules); err != nil {
			return nil, err
		}
		roots = append(roots, cmt)
	}

	if len(moduleRefs) > 0 {
		modules, err := h.moduleDBStorage.GetModulesByRefs(ctx, moduleRefs...)
		if err != nil {
			return nil, connerr.FromDB(err)
		}
		if err := h.authz.CheckReadAccess(ctx, user, modules); err != nil {
			return nil, err
		}
		commits, err := h.commitDBStorage.GetCommitByOwnerModule(ctx, moduleRefs)
		if err != nil {
			return nil, connerr.FromDB(err)
		}
		roots = append(roots, commits...)
	}

	return roots, nil
}
