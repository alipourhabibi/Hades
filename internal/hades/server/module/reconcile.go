package module

import (
	"context"
	"errors"
	"strings"
	"time"

	"connectrpc.com/connect"
	registrypbv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/gitalyoplog"
	gitstorage "github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/google/uuid"
)

// cleanupMargin is added to each deadline before the cleanup touches a row.
const cleanupMargin = 30 * time.Second

// staleCreateAge is how old a pending create must be before the cleanup
// touches it. A pending push that git and the database agree on is settled
// at the same age: settling only writes the log row.
const staleCreateAge = gitalyoplog.CreateDeadline + cleanupMargin

// stalePushAge is how old a pending push must be before the cleanup may roll
// its branch back. Before that, the push may still be about to write its
// database rows.
const stalePushAge = gitalyoplog.PushDeadline + cleanupMargin

// reconcileInterval is how often RunReconciler looks for stale rows.
const reconcileInterval = 30 * time.Second

// RunReconciler runs Reconcile now and then every reconcileInterval, until ctx
// ends. A crash can stop a create or a push half way. This finishes the job.
func (s *Server) RunReconciler(ctx context.Context) {
	if s.gitalyOpLog == nil {
		return
	}
	t := time.NewTicker(reconcileInterval)
	defer t.Stop()
	for {
		if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("crash cleanup failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Reconcile settles stale pending creates and pushes. Every step can run twice
// without harm, so two servers may run it at once.
func (s *Server) Reconcile(ctx context.Context) error {
	return errors.Join(s.reconcileCreates(ctx), s.reconcilePushes(ctx))
}

// reconcileCreates settles each stale pending create:
//   - the module row exists: the create finished, so mark it completed
//   - no module row: delete the repository and mark it rolled back
func (s *Server) reconcileCreates(ctx context.Context) error {
	entries, err := s.gitalyOpLog.ListStalePending(ctx, gitalyoplog.OpCreateModule, staleCreateAge)
	if err != nil {
		return err
	}
	for _, e := range entries {
		_, err := s.moduleOf(ctx, e)
		switch {
		case err == nil:
			if err := s.gitalyOpLog.UpdateStatus(ctx, e.ID, gitalyoplog.StatusCompleted, "", ""); err != nil {
				return err
			}
		case connect.CodeOf(err) == connect.CodeNotFound:
			// shortcut: a new create of the same name that starts while this
			// delete runs can lose its repository. ListStalePending skips names
			// with a recent create, so the window is one delete call.
			if err := s.gitStorage.DeleteRepository(ctx, e.ModuleName); err != nil && !errors.Is(err, gitstorage.ErrNotFound) {
				s.logger.Error("crash cleanup: delete repository", "error", err, "module", e.ModuleName)
				continue
			}
			if err := s.gitalyOpLog.UpdateStatus(ctx, e.ID, gitalyoplog.StatusRolledBack, "",
				"cleaned up after a crash: no module row, repository removed"); err != nil {
				return err
			}
			s.logger.Info("crash cleanup: removed an orphan repository", "module", e.ModuleName, "log_id", e.ID)
		default:
			s.logger.Error("crash cleanup: read module", "error", err, "module", e.ModuleName)
		}
	}
	return nil
}

// reconcilePushes settles each stale pending push. The push writes git first,
// then the commit row. So a crash leaves one of two states:
//   - git and the newest commit row agree: mark the row completed if that
//     commit row is newer than the log row, else failed (nothing landed)
//   - git is ahead: once the push deadline has passed, move the branch back
//     to the newest commit row and mark the row rolled back
func (s *Server) reconcilePushes(ctx context.Context) error {
	entries, err := s.gitalyOpLog.ListStalePending(ctx, gitalyoplog.OpCommitFiles, staleCreateAge)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	old, err := s.gitalyOpLog.ListStalePending(ctx, gitalyoplog.OpCommitFiles, stalePushAge)
	if err != nil {
		return err
	}
	pastDeadline := make(map[uuid.UUID]bool, len(old))
	for _, e := range old {
		pastDeadline[e.ID] = true
	}

	for _, e := range entries {
		mod, err := s.moduleOf(ctx, e)
		if connect.CodeOf(err) == connect.CodeNotFound {
			if err := s.gitalyOpLog.UpdateStatus(ctx, e.ID, gitalyoplog.StatusFailed, "",
				"cleaned up after a crash: the module is gone"); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			s.logger.Error("crash cleanup: read module", "error", err, "module", e.ModuleName)
			continue
		}
		if err := s.settlePush(ctx, e, mod, pastDeadline[e.ID]); err != nil {
			s.logger.Error("crash cleanup: settle push", "error", err, "module", e.ModuleName, "log_id", e.ID)
		}
	}
	return nil
}

func (s *Server) settlePush(ctx context.Context, e gitalyoplog.Entry, mod *registrypbv1.Module, pastDeadline bool) error {
	heads, err := s.gitStorage.ListCommits(ctx, e.ModuleName, mod.DefaultBranch, 1)
	if err != nil {
		return err
	}
	rows, err := s.commitDBStorage.ListByModule(ctx, mod.Id, 1, 0)
	if err != nil {
		return err
	}
	if len(heads) == 0 || len(rows) == 0 {
		return errors.New("the module has no commit in git or in the database")
	}
	gitHead, newest := heads[0].SHA, rows[0]

	if strings.EqualFold(gitHead, newest.CommitHash) {
		if newest.GetCreateTime().AsTime().After(e.CreatedAt) {
			return s.gitalyOpLog.UpdateStatus(ctx, e.ID, gitalyoplog.StatusCompleted, gitHead, "")
		}
		return s.gitalyOpLog.UpdateStatus(ctx, e.ID, gitalyoplog.StatusFailed, "",
			"cleaned up after a crash: the push stopped before it wrote anything")
	}
	if !pastDeadline {
		// The push may still be about to write its commit row. Look again later.
		return nil
	}
	// RollbackCommit only moves the branch if it is still at gitHead.
	if err := s.gitStorage.RollbackCommit(ctx, e.ModuleName, mod.DefaultBranch, gitHead, newest.CommitHash); err != nil {
		return err
	}
	s.logger.Info("crash cleanup: rolled a branch back to the newest commit row",
		"module", e.ModuleName, "from", gitHead, "to", newest.CommitHash)
	return s.gitalyOpLog.UpdateStatus(ctx, e.ID, gitalyoplog.StatusRolledBack, "",
		"cleaned up after a crash: git had a commit with no commit row, branch moved back")
}

// moduleOf reads the module a log row names, "owner/module".
func (s *Server) moduleOf(ctx context.Context, e gitalyoplog.Entry) (*registrypbv1.Module, error) {
	owner, name, ok := strings.Cut(e.ModuleName, "/")
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("bad module name in the log: "+e.ModuleName))
	}
	return s.moduleDBStorage.GetModuleByOwnerAndName(ctx, owner, name)
}
