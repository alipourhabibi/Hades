-- See migration/040: whether lint actually ran.
ALTER TABLE ci_runs ADD COLUMN lint_ran INTEGER NOT NULL DEFAULT 0;
