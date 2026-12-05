// Package commitdep defines the storage interface for dependency edges between
// commits.
//
// buf sends the set on every push in UploadRequest.dep_commit_ids. Nothing read
// it before this table existed, so GetGraph could return no edges and no
// dependency tree resolved.
package commitdep

import (
	"context"
	"fmt"

	"github.com/alipourhabibi/Hades/utils/connerr"
)

// ErrNotFound is returned when a dependency names a commit that does not exist.
//
// It wraps connerr.ErrNotFound so connerr.FromDB translates it at the handler
// boundary, the same as every other storage sentinel.
var ErrNotFound = fmt.Errorf("commitdep: %w", connerr.ErrNotFound)

// ErrCycle is returned when the walk exceeds MaxDepth.
//
// buf refuses to create a cycle, and the server does not get to trust a client.
// The alternative to a cap is a query that does not terminate.
var ErrCycle = fmt.Errorf("commitdep: dependency graph is deeper than %d levels or contains a cycle", MaxDepth)

// MaxDepth bounds the transitive walk.
//
// A real dependency tree is a handful of levels. This is high enough that no
// honest graph reaches it and low enough that a malformed one stops quickly.
const MaxDepth = 64

// Edge is one dependency: CommitID depends on DepCommitID.
//
// This is a custom struct because there is no proto message for it. The buf
// wire type, Graph.Edge, nests two Graph.Node messages and carries the trimmed
// id spelling, which is a wire concern that must not reach storage.
type Edge struct {
	CommitID    string
	DepCommitID string
}

// Storage is the domain interface for dependency edges.
type Storage interface {
	// Add records that commitID depends on every id in depCommitIDs.
	//
	// Called inside the upload transaction, so a failed push leaves no edges.
	// Duplicates are ignored: a re-push of the same content is not an error.
	Add(ctx context.Context, commitID string, depCommitIDs []string) error

	// Closure returns every commit reachable from the given commits through
	// dependency edges, plus the edges themselves.
	//
	// The roots are not included in commitIDs on the way out; the caller
	// already has them. Returns ErrCycle past MaxDepth.
	Closure(ctx context.Context, commitIDs []string) (reachable []string, edges []Edge, err error)
}
