package postgres

import (
	"context"
	"errors"
	"time"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commit"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/resource"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sqlutil"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/txkeys"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// CommitStorage handles commit CRUD against PostgreSQL.
type CommitStorage struct {
	pool *pgxpool.Pool
	res  resource.Storage
}

func New(pool *pgxpool.Pool, res resource.Storage) *CommitStorage {
	return &CommitStorage{pool: pool, res: res}
}

func (c *CommitStorage) q(ctx context.Context) txkeys.PgxQuerier {
	if tx, ok := txkeys.PgxTxFromContext(ctx); ok {
		return tx
	}
	return c.pool
}

func (c *CommitStorage) Create(
	ctx context.Context,
	id uuid.UUID,
	commitHash, ownerId, moduleId string,
	digestType registryv1.DigestType,
	digestValue, createdByUserId, sourceControlUrl string,
) error {
	query := `
INSERT INTO commits (
  id, commit_hash, owner_id, module_id,
  digest_type, digest_value, created_by_user_id, source_control_url
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`

	_, err := c.q(ctx).Exec(ctx, query,
		id, commitHash, ownerId, moduleId,
		digestType, digestValue, createdByUserId, sourceControlUrl,
	)
	if err != nil {
		return err
	}
	return c.res.Register(ctx, id.String(), resource.ResourceTypeCommit)
}

func (c *CommitStorage) GetCommitById(ctx context.Context, id string) (*registryv1.Commit, error) {
	query := `
SELECT
  c.id, c.commit_hash, c.create_time, c.update_time,
  c.owner_id, c.module_id, c.digest_type, c.digest_value,
  c.created_by_user_id, c.source_control_url,
  m.id, m.create_time, m.update_time, m.name, m.owner_id, mo.username,
  m.visibility, m.description, m.default_branch, m.state, m.url, m.default_label_name
FROM commits c
LEFT JOIN modules m ON m.id = c.module_id
LEFT JOIN users mo ON mo.id = m.owner_id
WHERE c.id = $1`

	cmt := &registryv1.Commit{
		Digest: &registryv1.Digest{},
		Module: &registryv1.Module{},
	}
	var createTime, updateTime time.Time
	var mCreateTime, mUpdateTime *time.Time
	// digest_value is hex text in the column and raw bytes on the wire.
	var digestHex *string

	err := c.q(ctx).QueryRow(ctx, query, id).Scan(
		&cmt.Id, &cmt.CommitHash, &createTime, &updateTime,
		&cmt.OwnerId, &cmt.ModuleId, &cmt.Digest.Type, &digestHex,
		&cmt.CreatedByUserId, &cmt.SourceControlUrl,
		&cmt.Module.Id, &mCreateTime, &mUpdateTime,
		&cmt.Module.Name, &cmt.Module.OwnerId, &cmt.Module.OwnerName,
		&cmt.Module.Visibility, &cmt.Module.Description,
		&cmt.Module.DefaultBranch, &cmt.Module.State,
		&cmt.Module.Url, &cmt.Module.DefaultLabelName,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commit.ErrNotFound
		}
		return nil, err
	}
	cmt.Digest.Value = commit.DecodeDigest(digestHex)
	cmt.CreateTime = timestamppb.New(createTime)
	cmt.UpdateTime = timestamppb.New(updateTime)
	if mCreateTime != nil {
		cmt.Module.CreateTime = timestamppb.New(*mCreateTime)
	}
	if mUpdateTime != nil {
		cmt.Module.UpdateTime = timestamppb.New(*mUpdateTime)
	}
	return cmt, nil
}

func (c *CommitStorage) GetCommitByDigest(ctx context.Context, moduleID, digestValue string) (*registryv1.Commit, error) {
	q := `
SELECT id, commit_hash, create_time, update_time,
  owner_id, module_id, digest_type, digest_value,
  created_by_user_id, source_control_url
FROM commits
WHERE module_id = $1 AND digest_value = $2
LIMIT 1`

	cmt := &registryv1.Commit{Digest: &registryv1.Digest{}}
	var createTime, updateTime time.Time
	var digestHex *string
	err := c.q(ctx).QueryRow(ctx, q, moduleID, digestValue).Scan(
		&cmt.Id, &cmt.CommitHash, &createTime, &updateTime,
		&cmt.OwnerId, &cmt.ModuleId,
		&cmt.Digest.Type, &digestHex,
		&cmt.CreatedByUserId, &cmt.SourceControlUrl,
	)
	// The scan error is checked before anything is derived from the scanned
	// values, which is the order every other method here uses. It used to run
	// the three conversions first: on ErrNoRows that meant stamping the zero
	// time, so a row that does not exist was decorated as though it did before
	// being thrown away, and any future line added to that block would run
	// against a struct pgx never filled in.
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	cmt.Digest.Value = commit.DecodeDigest(digestHex)
	cmt.CreateTime = timestamppb.New(createTime)
	cmt.UpdateTime = timestamppb.New(updateTime)
	return cmt, nil
}

func (c *CommitStorage) GetCommitByOwnerModule(ctx context.Context, moduleRefs []*registryv1.ModuleRef) ([]*registryv1.Commit, error) {
	if len(moduleRefs) == 0 {
		return nil, nil
	}

	var idRefs []string
	// A module is identified by the pair now, not by a joined string, so the
	// two halves travel as parallel arrays and are matched together below.
	var refOwners, refModules []string
	for _, ref := range moduleRefs {
		if ref.Id != "" {
			idRefs = append(idRefs, ref.Id)
		} else {
			refOwners = append(refOwners, ref.Owner)
			refModules = append(refModules, ref.Module)
		}
	}

	var commits []*registryv1.Commit

	if len(idRefs) > 0 {
		q := `
SELECT
  c.id, c.commit_hash, c.create_time, c.update_time,
  c.owner_id, c.module_id, c.digest_type, c.digest_value,
  c.created_by_user_id, c.source_control_url,
  u.username AS owner_name, u.id AS owner_id,
  m.name AS module_name, m.id AS module_id, mo.username AS module_owner_name
FROM commits c
JOIN users u ON u.id = c.owner_id
JOIN modules m ON m.id = c.module_id
JOIN users mo ON mo.id = m.owner_id
WHERE c.id = ANY($1::uuid[])`
		rows, err := c.q(ctx).Query(ctx, q, idRefs)
		if err != nil {
			return nil, err
		}
		result, err := scanCommitRows(rows)
		rows.Close()
		if err != nil {
			return nil, err
		}
		commits = append(commits, result...)
	}

	if len(refModules) > 0 {
		// The ordering carries a tiebreaker. TIMESTAMP here has sub-second
		// resolution so a tie is unlikely rather than routine, which is exactly
		// what made the same missing key on SQLite, where resolution is one
		// second, so hard to see: DISTINCT ON picks the first row of each
		// group, and with a tie that row is whichever the planner produced.
		q := `
SELECT DISTINCT ON (c.module_id)
  c.id, c.commit_hash, c.create_time, c.update_time,
  c.owner_id, c.module_id, c.digest_type, c.digest_value,
  c.created_by_user_id, c.source_control_url,
  u.username AS owner_name, u.id AS owner_id,
  m.name AS module_name, m.id AS module_id, mo.username AS module_owner_name
FROM commits c
JOIN users u ON u.id = c.owner_id
JOIN modules m ON m.id = c.module_id
JOIN users mo ON mo.id = m.owner_id
JOIN unnest($1::text[], $2::text[]) AS want(owner_name, module_name)
  ON want.owner_name = mo.username AND want.module_name = m.name
ORDER BY c.module_id, c.create_time DESC, c.id DESC`
		rows, err := c.q(ctx).Query(ctx, q, refOwners, refModules)
		if err != nil {
			return nil, err
		}
		result, err := scanCommitRows(rows)
		rows.Close()
		if err != nil {
			return nil, err
		}
		commits = append(commits, result...)
	}

	return commits, nil
}

func scanCommitRows(rows pgx.Rows) ([]*registryv1.Commit, error) {
	var commits []*registryv1.Commit
	for rows.Next() {
		cmt := &registryv1.Commit{Digest: &registryv1.Digest{}}
		var ownerName string
		var ownerID uuid.UUID
		var moduleName, moduleOwnerName string
		var moduleID uuid.UUID
		var createTime, updateTime time.Time
		var digestHex *string

		if err := rows.Scan(
			&cmt.Id, &cmt.CommitHash, &createTime, &updateTime,
			&cmt.OwnerId, &cmt.ModuleId,
			&cmt.Digest.Type, &digestHex,
			&cmt.CreatedByUserId, &cmt.SourceControlUrl,
			&ownerName, &ownerID, &moduleName, &moduleID, &moduleOwnerName,
		); err != nil {
			return nil, err
		}
		cmt.Digest.Value = commit.DecodeDigest(digestHex)
		cmt.CreateTime = timestamppb.New(createTime)
		cmt.UpdateTime = timestamppb.New(updateTime)
		cmt.Owner = &identityv1.User{Username: ownerName}
		// OwnerName as well as Name: module.FullName joins the two, and the git
		// repository lives at <root>/<owner>/<module>.
		cmt.Module = &registryv1.Module{Name: moduleName, OwnerName: moduleOwnerName}
		commits = append(commits, cmt)
	}
	return commits, rows.Err()
}

func (c *CommitStorage) ListByModule(ctx context.Context, moduleID string, limit, offset int) ([]*registryv1.Commit, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	q := `
SELECT
  c.id, c.commit_hash, c.create_time, c.update_time,
  c.owner_id, c.module_id, c.digest_type, c.digest_value,
  c.created_by_user_id, c.source_control_url,
  u.username, u.id, m.name, m.id, mo.username
FROM commits c
JOIN users u ON u.id = c.owner_id
JOIN modules m ON m.id = c.module_id
JOIN users mo ON mo.id = m.owner_id
WHERE c.module_id = $1
ORDER BY c.create_time DESC, c.id DESC LIMIT $2 OFFSET $3`

	rows, err := c.q(ctx).Query(ctx, q, moduleID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCommitRows(rows)
}

func (c *CommitStorage) GetByHash(ctx context.Context, commitHash string) (*registryv1.Commit, error) {
	q := `
SELECT
  c.id, c.commit_hash, c.create_time, c.update_time,
  c.owner_id, c.module_id, c.digest_type, c.digest_value,
  c.created_by_user_id, c.source_control_url,
  u.username, u.id, m.name, m.id, mo.username
FROM commits c
JOIN users u ON u.id = c.owner_id
JOIN modules m ON m.id = c.module_id
JOIN users mo ON mo.id = m.owner_id
WHERE c.commit_hash = $1`

	rows, err := c.q(ctx).Query(ctx, q, commitHash)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	commits, err := scanCommitRows(rows)
	if err != nil {
		return nil, err
	}
	if len(commits) == 0 {
		return nil, commit.ErrNotFound
	}
	return commits[0], nil
}

func (c *CommitStorage) GetByHashPrefix(ctx context.Context, prefix string) (*registryv1.Commit, error) {
	q := `
SELECT
  c.id, c.commit_hash, c.create_time, c.update_time,
  c.owner_id, c.module_id, c.digest_type, c.digest_value,
  c.created_by_user_id, c.source_control_url,
  u.username, u.id, m.name, m.id, mo.username
FROM commits c
JOIN users u ON u.id = c.owner_id
JOIN modules m ON m.id = c.module_id
JOIN users mo ON mo.id = m.owner_id
WHERE c.commit_hash ILIKE $1 || '%' ESCAPE '\'
LIMIT 1`

	// The prefix is escaped and an ESCAPE clause declared. A caller-supplied
	// "%" would otherwise match everything and return an arbitrary commit to
	// someone who supplied no real prefix at all.
	//
	// One backslash in the literal, not two. The query is a raw string, where
	// there are no escape sequences, so "\\" is two characters and ESCAPE takes
	// exactly one: PostgreSQL rejected every call with SQLSTATE 22025, which
	// meant .info, .mod and .zip all returned 500 from the Go module proxy.
	rows, err := c.q(ctx).Query(ctx, q, sqlutil.LikePrefix(prefix))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	commits, err := scanCommitRows(rows)
	if err != nil {
		return nil, err
	}
	if len(commits) == 0 {
		return nil, commit.ErrNotFound
	}
	return commits[0], nil
}

func (c *CommitStorage) DeleteByIds(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := c.q(ctx).Exec(ctx, `DELETE FROM commits WHERE id = ANY($1::uuid[])`, ids)
	return err
}

var _ commit.Storage = (*CommitStorage)(nil)
