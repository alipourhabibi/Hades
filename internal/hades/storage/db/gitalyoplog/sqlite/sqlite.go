// Package sqlite provides the SQLite implementation of gitalyoplog.Storage.
package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/alipourhabibi/Hades/internal/hades/storage/db/gitalyoplog"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sqltypes"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sqlutil"
	"github.com/google/uuid"
)

// SQLiteGitalyOpLogStorage persists git operation metadata.
//
// Like the PostgreSQL implementation it writes through the pool directly and
// never through a unit-of-work transaction, so a 'pending' row is durable
// before the git call it describes begins.
type SQLiteGitalyOpLogStorage struct {
	db *sql.DB
}

// NewGitalyOpLog returns a storage backed by the given database handle.
func NewGitalyOpLog(db *sql.DB) *SQLiteGitalyOpLogStorage {
	return &SQLiteGitalyOpLogStorage{db: db}
}

var _ gitalyoplog.Storage = (*SQLiteGitalyOpLogStorage)(nil)

func (s *SQLiteGitalyOpLogStorage) CreatePending(ctx context.Context, opType, moduleName, userID string) (uuid.UUID, error) {
	id := uuid.New()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO gitaly_operation_log (id, operation_type, status, module_name, user_id)
		 VALUES (?, ?, ?, ?, ?)`,
		sqlutil.UUID(id), opType, gitalyoplog.StatusPending, moduleName, sqlutil.ID(userID))
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func (s *SQLiteGitalyOpLogStorage) ListStalePending(ctx context.Context, opType string, olderThan time.Duration) ([]gitalyoplog.Entry, error) {
	age := fmt.Sprintf("-%d seconds", int(olderThan.Seconds()))
	rows, err := s.db.QueryContext(ctx,
		`SELECT l.id, l.module_name, l.create_time FROM gitaly_operation_log l
		 WHERE l.operation_type = ? AND l.status = ?
		   AND datetime(l.create_time) < datetime('now', ?)
		   AND NOT EXISTS (
		       SELECT 1 FROM gitaly_operation_log n
		       WHERE n.module_name = l.module_name AND n.operation_type = l.operation_type
		         AND n.status = ? AND datetime(n.create_time) >= datetime('now', ?))
		 ORDER BY l.create_time`,
		opType, gitalyoplog.StatusPending, age, gitalyoplog.StatusPending, age)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []gitalyoplog.Entry
	for rows.Next() {
		var id string
		var created sqltypes.Time
		var e gitalyoplog.Entry
		if err := rows.Scan(&id, &e.ModuleName, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = created.V
		if e.ID, err = uuid.Parse(id); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *SQLiteGitalyOpLogStorage) UpdateStatus(ctx context.Context, id uuid.UUID, status, commitHash, errorReason string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE gitaly_operation_log
		 SET status = ?, commit_hash = NULLIF(?, ''), error_reason = NULLIF(?, ''), update_time = datetime('now')
		 WHERE id = ?`,
		status, commitHash, errorReason, sqlutil.UUID(id))
	return err
}
