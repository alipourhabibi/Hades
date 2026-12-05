package sqlite

import (
	"context"
	"database/sql"
	"sort"
	"strings"

	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commitdep"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sqlutil"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
)

// SQLiteCommitDepStorage implements commitdep.Storage against SQLite.
type SQLiteCommitDepStorage struct {
	db *sql.DB
}

func NewCommitDep(db *sql.DB) *SQLiteCommitDepStorage {
	return &SQLiteCommitDepStorage{db: db}
}

func (c *SQLiteCommitDepStorage) q(ctx context.Context) txkeys.SQLQuerier {
	if tx, ok := txkeys.SQLTxFromContext(ctx); ok {
		return tx
	}
	return c.db
}

// Add records the edges for one commit.
//
// Every id is normalised in Go, never in SQL. Wrapping the column in REPLACE
// would make the primary key unusable and turn this into a table scan; see
// docs/adr/011.
func (c *SQLiteCommitDepStorage) Add(ctx context.Context, commitID string, depCommitIDs []string) error {
	if len(depCommitIDs) == 0 {
		return nil
	}
	commitID = sqlutil.ID(commitID)

	placeholders := make([]string, 0, len(depCommitIDs))
	args := make([]any, 0, len(depCommitIDs)*2)
	for _, dep := range depCommitIDs {
		placeholders = append(placeholders, "(?, ?)")
		args = append(args, commitID, sqlutil.ID(dep))
	}
	_, err := c.q(ctx).ExecContext(ctx,
		`INSERT OR IGNORE INTO commit_deps (commit_id, dep_commit_id) VALUES `+
			strings.Join(placeholders, ", "), args...)
	return err
}

// Closure walks the edges forwards and returns everything reachable.
//
// SQLite has WITH RECURSIVE, so the walk is one query here as well. The depth
// column is the cycle guard: without a bound the query does not terminate on a
// cycle, and the server does not get to trust that a client never makes one.
func (c *SQLiteCommitDepStorage) Closure(ctx context.Context, commitIDs []string) ([]string, []commitdep.Edge, error) {
	if len(commitIDs) == 0 {
		return nil, nil, nil
	}
	placeholders := make([]string, 0, len(commitIDs))
	args := make([]any, 0, len(commitIDs)+1)
	for _, id := range commitIDs {
		placeholders = append(placeholders, "?")
		args = append(args, sqlutil.ID(id))
	}
	args = append(args, commitdep.MaxDepth)

	rows, err := c.q(ctx).QueryContext(ctx, `
WITH RECURSIVE walk(commit_id, dep_commit_id, depth) AS (
    SELECT d.commit_id, d.dep_commit_id, 1
      FROM commit_deps d
     WHERE d.commit_id IN (`+strings.Join(placeholders, ", ")+`)
    UNION ALL
    SELECT d.commit_id, d.dep_commit_id, w.depth + 1
      FROM commit_deps d
      JOIN walk w ON d.commit_id = w.dep_commit_id
     WHERE w.depth < ?
)
SELECT DISTINCT commit_id, dep_commit_id, depth FROM walk`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var edges []commitdep.Edge
	seen := make(map[string]struct{})
	atLimit := false
	for rows.Next() {
		var commitID, depCommitID string
		var depth int
		if err := rows.Scan(&commitID, &depCommitID, &depth); err != nil {
			return nil, nil, err
		}
		if depth >= commitdep.MaxDepth {
			atLimit = true
		}
		// Canonical on the way out. SQLite stores ids without hyphens and the
		// API must not expose that: the same call would return different text
		// on the two backends.
		edges = append(edges, commitdep.Edge{
			CommitID:    sqlutil.Canonical(commitID),
			DepCommitID: sqlutil.Canonical(depCommitID),
		})
		seen[sqlutil.Canonical(depCommitID)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if atLimit {
		return nil, nil, commitdep.ErrCycle
	}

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

var _ commitdep.Storage = (*SQLiteCommitDepStorage)(nil)
