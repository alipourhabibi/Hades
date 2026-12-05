package postgres

import (
	"context"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commitdep"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
)

// CommitDepStorage implements commitdep.Storage against PostgreSQL.
type CommitDepStorage struct {
	pool *pgxpool.Pool
}

func NewCommitDep(pool *pgxpool.Pool) *CommitDepStorage {
	return &CommitDepStorage{pool: pool}
}

func (c *CommitDepStorage) q(ctx context.Context) txkeys.PgxQuerier {
	if tx, ok := txkeys.PgxTxFromContext(ctx); ok {
		return tx
	}
	return c.pool
}

// Add records the edges for one commit.
//
// ON CONFLICT DO NOTHING because a push whose content is unchanged produces the
// same set, and that is not an error.
func (c *CommitDepStorage) Add(ctx context.Context, commitID string, depCommitIDs []string) error {
	if len(depCommitIDs) == 0 {
		return nil
	}
	_, err := c.q(ctx).Exec(ctx, `
INSERT INTO commit_deps (commit_id, dep_commit_id)
SELECT $1, dep FROM unnest($2::uuid[]) AS dep
ON CONFLICT DO NOTHING`, commitID, depCommitIDs)
	return err
}

// Closure walks the edges forwards and returns everything reachable.
//
// The depth column is the cycle guard. buf will not create a cycle but the
// server does not get to trust that, and a recursive CTE with no bound does not
// terminate on one.
func (c *CommitDepStorage) Closure(ctx context.Context, commitIDs []string) ([]string, []commitdep.Edge, error) {
	if len(commitIDs) == 0 {
		return nil, nil, nil
	}
	rows, err := c.q(ctx).Query(ctx, `
WITH RECURSIVE walk(commit_id, dep_commit_id, depth) AS (
    SELECT d.commit_id, d.dep_commit_id, 1
      FROM commit_deps d
     WHERE d.commit_id = ANY($1::uuid[])
    UNION ALL
    SELECT d.commit_id, d.dep_commit_id, w.depth + 1
      FROM commit_deps d
      JOIN walk w ON d.commit_id = w.dep_commit_id
     WHERE w.depth < $2
)
SELECT DISTINCT commit_id, dep_commit_id, depth FROM walk`, commitIDs, commitdep.MaxDepth)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var edges []commitdep.Edge
	seen := make(map[string]struct{})
	atLimit := false
	for rows.Next() {
		var e commitdep.Edge
		var depth int
		if err := rows.Scan(&e.CommitID, &e.DepCommitID, &depth); err != nil {
			return nil, nil, err
		}
		if depth >= commitdep.MaxDepth {
			atLimit = true
		}
		edges = append(edges, e)
		if _, ok := seen[e.DepCommitID]; !ok {
			seen[e.DepCommitID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// Reaching the cap means the walk was truncated, so what we have is not the
	// closure. Returning it would be a wrong answer rather than an error.
	if atLimit {
		return nil, nil, commitdep.ErrCycle
	}

	// Sorted, because a map iteration is not ordered and this feeds a response.
	// An endpoint whose output changes order between identical calls is one no
	// test can assert on.
	reachable := make([]string, 0, len(seen))
	for id := range seen {
		reachable = append(reachable, id)
	}
	sort.Strings(reachable)
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].CommitID != edges[j].CommitID {
			return edges[i].CommitID < edges[j].CommitID
		}
		return edges[i].DepCommitID < edges[j].DepCommitID
	})
	return reachable, edges, nil
}

var _ commitdep.Storage = (*CommitDepStorage)(nil)
