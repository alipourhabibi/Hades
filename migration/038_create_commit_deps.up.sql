-- Dependency edges between commits.
--
-- buf sends the set in UploadRequest.dep_commit_ids on every push, and it was
-- read by nothing: there was no table for it. Without these rows GetGraph can
-- return no edges, so every remote module looks like it has no dependencies and
-- no dependency tree resolves.
--
-- One row per edge, from the commit that declares the dependency to the commit
-- it depends on.
CREATE TABLE IF NOT EXISTS commit_deps (
    commit_id     UUID NOT NULL REFERENCES commits(id) ON DELETE CASCADE,
    dep_commit_id UUID NOT NULL REFERENCES commits(id) ON DELETE CASCADE,
    PRIMARY KEY (commit_id, dep_commit_id),
    -- A commit cannot depend on itself. buf will not create one, and the server
    -- does not get to trust that.
    CHECK (commit_id <> dep_commit_id)
);

-- The graph walk goes forwards, from a commit to what it needs. The primary key
-- already serves that direction.
--
-- This index serves the reverse question, "what depends on this commit", which
-- is what a deletion check and an impact view need.
CREATE INDEX IF NOT EXISTS idx_commit_deps_dep_commit_id ON commit_deps(dep_commit_id);
