// Package postgres provides the PostgreSQL implementation of cirun.Storage.
package postgres

import (
	"context"
	"encoding/json"
	"time"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/cirun"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// CIRunStorage implements cirun.Storage against PostgreSQL.
type CIRunStorage struct {
	pool *pgxpool.Pool
}

// New creates a CIRunStorage backed by a connection pool.
func New(pool *pgxpool.Pool) *CIRunStorage {
	return &CIRunStorage{pool: pool}
}

var _ cirun.Storage = (*CIRunStorage)(nil)

func (s *CIRunStorage) q(ctx context.Context) txkeys.PgxQuerier {
	if tx, ok := txkeys.PgxTxFromContext(ctx); ok {
		return tx
	}
	return s.pool
}

func (s *CIRunStorage) GetByModuleAndCommit(ctx context.Context, moduleID, commitHash string) (*registryv1.CIRun, error) {
	query := `
SELECT id, module_id, commit_hash, lint_passed, breaking_passed, breaking_ran, lint_ran,
       COALESCE(lint_errors, '[]'::jsonb),
       COALESCE(breaking_errors, '[]'::jsonb),
       created_at
FROM ci_runs
WHERE module_id = $1 AND commit_hash = $2`

	run := &registryv1.CIRun{}
	var createdAt time.Time
	var lintRaw, breakingRaw []byte

	err := s.q(ctx).QueryRow(ctx, query, moduleID, commitHash).Scan(
		&run.Id, &run.ModuleId, &run.CommitHash,
		&run.LintPassed, &run.BreakingPassed, &run.BreakingRan, &run.LintRan,
		&lintRaw, &breakingRaw, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	run.CreateTime = timestamppb.New(createdAt)
	if err := json.Unmarshal(lintRaw, &run.LintErrors); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(breakingRaw, &run.BreakingErrors); err != nil {
		return nil, err
	}
	return run, nil
}

func (s *CIRunStorage) Create(ctx context.Context, params cirun.CreateParams) (*registryv1.CIRun, error) {
	lintRaw, err := json.Marshal(params.LintErrors)
	if err != nil {
		return nil, err
	}
	breakingRaw, err := json.Marshal(params.BreakingErrors)
	if err != nil {
		return nil, err
	}

	query := `
INSERT INTO ci_runs (module_id, commit_hash, lint_passed, breaking_passed, breaking_ran, lint_ran, lint_errors, breaking_errors)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb)
ON CONFLICT (module_id, commit_hash) DO UPDATE
  SET lint_passed = EXCLUDED.lint_passed,
      breaking_passed = EXCLUDED.breaking_passed,
      breaking_ran = EXCLUDED.breaking_ran,
      lint_ran = EXCLUDED.lint_ran,
      lint_errors = EXCLUDED.lint_errors,
      breaking_errors = EXCLUDED.breaking_errors
RETURNING id, module_id, commit_hash, lint_passed, breaking_passed, breaking_ran, lint_ran, lint_errors, breaking_errors, created_at`

	run := &registryv1.CIRun{}
	var createdAt time.Time
	var lintRes, breakingRes []byte

	err = s.q(ctx).QueryRow(ctx, query, params.ModuleID, params.CommitHash,
		params.LintPassed, params.BreakingPassed, params.BreakingRan, params.LintRan, lintRaw, breakingRaw).Scan(
		&run.Id, &run.ModuleId, &run.CommitHash,
		&run.LintPassed, &run.BreakingPassed, &run.BreakingRan, &run.LintRan,
		&lintRes, &breakingRes, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	run.CreateTime = timestamppb.New(createdAt)
	if err := json.Unmarshal(lintRes, &run.LintErrors); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(breakingRes, &run.BreakingErrors); err != nil {
		return nil, err
	}
	return run, nil
}
