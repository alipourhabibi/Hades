-- Dependency edges between commits. See migration/038 for why.
--
-- Ids are stored without hyphens here, the way every other SQLite id column
-- holds them, so the join against commits.id works without a REPLACE on either
-- side. sqlutil normalises the parameter in Go.
CREATE TABLE IF NOT EXISTS commit_deps (
    commit_id     TEXT NOT NULL REFERENCES commits(id) ON DELETE CASCADE,
    dep_commit_id TEXT NOT NULL REFERENCES commits(id) ON DELETE CASCADE,
    PRIMARY KEY (commit_id, dep_commit_id),
    CHECK (commit_id <> dep_commit_id)
);

CREATE INDEX IF NOT EXISTS idx_commit_deps_dep_commit_id ON commit_deps(dep_commit_id);
