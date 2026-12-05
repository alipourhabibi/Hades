package module

import (
	"context"
	"testing"
	"time"

	registrypbv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	commitdb "github.com/alipourhabibi/Hades/internal/hades/storage/db/commit"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/gitalyoplog"
	gitstorage "github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/alipourhabibi/Hades/internal/hades/storage/git/gogit"
	"github.com/alipourhabibi/Hades/utils/connerr"
	"github.com/alipourhabibi/Hades/utils/log"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// namedModules knows modules by "owner/name".
type namedModules struct {
	moduleStorage
	known map[string]*registrypbv1.Module
}

func (n *namedModules) GetModuleByOwnerAndName(_ context.Context, owner, name string) (*registrypbv1.Module, error) {
	if m, ok := n.known[owner+"/"+name]; ok {
		return m, nil
	}
	return nil, connerr.NotFound("module not found")
}

// newestCommits answers ListByModule with one fixed commit per module id.
type newestCommits struct {
	commitdb.Storage
	newest map[string]*registrypbv1.Commit
}

func (n *newestCommits) ListByModule(_ context.Context, moduleID string, _, _ int) ([]*registrypbv1.Commit, error) {
	if c, ok := n.newest[moduleID]; ok {
		return []*registrypbv1.Commit{c}, nil
	}
	return nil, nil
}

// fakeOpLog returns fixed stale rows per op type and records status updates.
// Rows in pastDeadline are also returned for the push-deadline age.
type fakeOpLog struct {
	stale        map[string][]gitalyoplog.Entry
	pastDeadline map[uuid.UUID]bool
	status       map[uuid.UUID]string
}

func (f *fakeOpLog) CreatePending(context.Context, string, string, string) (uuid.UUID, error) {
	return uuid.New(), nil
}

func (f *fakeOpLog) UpdateStatus(_ context.Context, id uuid.UUID, status, _, _ string) error {
	f.status[id] = status
	return nil
}

func (f *fakeOpLog) ListStalePending(_ context.Context, opType string, olderThan time.Duration) ([]gitalyoplog.Entry, error) {
	var out []gitalyoplog.Entry
	for _, e := range f.stale[opType] {
		if olderThan == stalePushAge && !f.pastDeadline[e.ID] {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func seedRepo(t *testing.T, git gitstorage.Storage, repo string) string {
	t.Helper()
	require.NoError(t, git.CreateRepository(context.Background(), repo, "main"))
	return commitTo(t, git, repo, "", "README.md")
}

func commitTo(t *testing.T, git gitstorage.Storage, repo, head, file string) string {
	t.Helper()
	sha, err := git.PutFiles(context.Background(), gitstorage.PutFilesRequest{
		RepoPath: repo, Branch: "main", Message: file, ExpectedHead: head,
		Files: []*gitstorage.File{{Path: file, Content: []byte(file)}},
	})
	require.NoError(t, err)
	return sha
}

func TestReconcileCreates(t *testing.T) {
	ctx := context.Background()
	git := gogit.New(t.TempDir())

	// A crash after CreateRepository: a repository and no module row.
	seedRepo(t, git, "alice/orphan")
	// A crash after the database commit: both exist.
	seedRepo(t, git, "alice/done")

	orphan, done, never := uuid.New(), uuid.New(), uuid.New()
	oplog := &fakeOpLog{
		status: map[uuid.UUID]string{},
		stale: map[string][]gitalyoplog.Entry{gitalyoplog.OpCreateModule: {
			{ID: orphan, ModuleName: "alice/orphan"},
			{ID: done, ModuleName: "alice/done"},
			// A crash before CreateRepository: nothing to delete.
			{ID: never, ModuleName: "alice/never"},
		}},
	}
	s := &Server{
		logger:          log.DefaultLogger(),
		moduleDBStorage: &namedModules{known: map[string]*registrypbv1.Module{"alice/done": {Name: "done"}}},
		gitStorage:      git,
		gitalyOpLog:     oplog,
	}

	require.NoError(t, s.Reconcile(ctx))

	assert.Equal(t, gitalyoplog.StatusRolledBack, oplog.status[orphan])
	assert.Equal(t, gitalyoplog.StatusCompleted, oplog.status[done])
	assert.Equal(t, gitalyoplog.StatusRolledBack, oplog.status[never])

	_, err := git.ListCommits(ctx, "alice/orphan", "main", 1)
	assert.Error(t, err, "the orphan repository is gone")
	commits, err := git.ListCommits(ctx, "alice/done", "main", 1)
	require.NoError(t, err, "keep the module's repository")
	assert.Len(t, commits, 1)

	// Running it again changes nothing and does not fail.
	require.NoError(t, s.Reconcile(ctx))
}

func TestReconcilePushes(t *testing.T) {
	ctx := context.Background()
	git := gogit.New(t.TempDir())
	logTime := time.Now().Add(-time.Hour)
	before, after := timestamppb.New(logTime.Add(-time.Minute)), timestamppb.New(logTime.Add(time.Minute))

	// landed: git and the newest row agree, and the row is newer than the log.
	landedHead := seedRepo(t, git, "alice/landed")
	// nothing: they agree, but the row is older. The push wrote nothing.
	nothingHead := seedRepo(t, git, "alice/nothing")
	// ahead: git has a commit with no row, and the push deadline has passed.
	aheadBase := seedRepo(t, git, "alice/ahead")
	commitTo(t, git, "alice/ahead", aheadBase, "x.proto")
	// young: git is ahead, but the push may still be running.
	youngBase := seedRepo(t, git, "alice/young")
	youngHead := commitTo(t, git, "alice/young", youngBase, "x.proto")

	mods := map[string]*registrypbv1.Module{}
	newest := map[string]*registrypbv1.Commit{}
	for name, c := range map[string]*registrypbv1.Commit{
		"landed":  {CommitHash: landedHead, CreateTime: after},
		"nothing": {CommitHash: nothingHead, CreateTime: before},
		"ahead":   {CommitHash: aheadBase, CreateTime: before},
		"young":   {CommitHash: youngBase, CreateTime: before},
	} {
		mods["alice/"+name] = &registrypbv1.Module{Id: name, Name: name, DefaultBranch: "main"}
		newest[name] = c
	}

	landed, nothing, ahead, young, gone := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	oplog := &fakeOpLog{
		status:       map[uuid.UUID]string{},
		pastDeadline: map[uuid.UUID]bool{ahead: true, gone: true},
		stale: map[string][]gitalyoplog.Entry{gitalyoplog.OpCommitFiles: {
			{ID: landed, ModuleName: "alice/landed", CreatedAt: logTime},
			{ID: nothing, ModuleName: "alice/nothing", CreatedAt: logTime},
			{ID: ahead, ModuleName: "alice/ahead", CreatedAt: logTime},
			{ID: young, ModuleName: "alice/young", CreatedAt: logTime},
			{ID: gone, ModuleName: "alice/gone", CreatedAt: logTime},
		}},
	}
	s := &Server{
		logger:          log.DefaultLogger(),
		moduleDBStorage: &namedModules{known: mods},
		commitDBStorage: &newestCommits{newest: newest},
		gitStorage:      git,
		gitalyOpLog:     oplog,
	}

	require.NoError(t, s.Reconcile(ctx))

	assert.Equal(t, gitalyoplog.StatusCompleted, oplog.status[landed])
	assert.Equal(t, gitalyoplog.StatusFailed, oplog.status[nothing])
	assert.Equal(t, gitalyoplog.StatusRolledBack, oplog.status[ahead])
	assert.Empty(t, oplog.status[young], "a push inside its deadline is left alone")
	assert.Equal(t, gitalyoplog.StatusFailed, oplog.status[gone])

	head := func(repo string) string {
		c, err := git.ListCommits(ctx, repo, "main", 1)
		require.NoError(t, err)
		return c[0].SHA
	}
	assert.Equal(t, aheadBase, head("alice/ahead"), "the branch moved back to the newest commit row")
	assert.Equal(t, youngHead, head("alice/young"), "a young push keeps its commit")
}
