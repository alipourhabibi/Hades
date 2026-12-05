-- Store the owner and the module name as two values. See migration/039.
--
-- SQLite cannot drop a UNIQUE constraint, so the table is rebuilt. The column
-- list is the one migration/sqlite/004 left behind.
UPDATE modules
SET name = substr(name, instr(name, '/') + 1)
WHERE instr(name, '/') > 0;

CREATE TABLE modules_new (
    id                TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(16)))),
    create_time       DATETIME NOT NULL DEFAULT (datetime('now')),
    update_time       DATETIME NOT NULL DEFAULT (datetime('now')),
    name              TEXT NOT NULL,
    owner_id          TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    visibility        INTEGER NOT NULL DEFAULT 1,
    state             INTEGER NOT NULL DEFAULT 1,
    description       TEXT,
    url               TEXT,
    default_label_name TEXT,
    default_branch    TEXT NOT NULL DEFAULT 'main',
    lint_preset       INTEGER NOT NULL DEFAULT 1,
    breaking_enabled  INTEGER NOT NULL DEFAULT 1,
    -- The pair, not the name alone. Two owners may each have a "foo".
    UNIQUE (owner_id, name)
);

INSERT INTO modules_new (
    id, create_time, update_time, name, owner_id, visibility, state,
    description, url, default_label_name, default_branch,
    lint_preset, breaking_enabled
)
SELECT
    id, create_time, update_time, name, owner_id, visibility, state,
    description, url, default_label_name, default_branch,
    lint_preset, breaking_enabled
FROM modules;

DROP TABLE modules;
ALTER TABLE modules_new RENAME TO modules;

CREATE INDEX IF NOT EXISTS idx_modules_owner_id ON modules(owner_id);
CREATE INDEX IF NOT EXISTS idx_modules_url ON modules(url);
