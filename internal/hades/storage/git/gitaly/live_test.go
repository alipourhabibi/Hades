package gitaly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"

	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
)

// liveStorage connects to the gitaly in HADES_TEST_GITALY_ADDR (host:port).
// The test is skipped when it is unset, because CI has no gitaly.
// Run it with the dev compose up: HADES_TEST_GITALY_ADDR=127.0.0.1:9999.
func liveStorage(t *testing.T) *GitalyStorage {
	t.Helper()
	addr := os.Getenv("HADES_TEST_GITALY_ADDR")
	if addr == "" {
		t.Skip("HADES_TEST_GITALY_ADDR is not set")
	}
	host, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	p, err := strconv.Atoi(port)
	require.NoError(t, err)
	svc, err := NewStorage(config.Gitaly{Host: host, Port: p, DefaultStorageName: "default"})
	require.NoError(t, err)
	g := New(svc)
	t.Cleanup(func() { _ = g.Close() })
	return g
}

func put(ctx context.Context, g *GitalyStorage, repo, expected, name string) (string, error) {
	return g.PutFiles(ctx, git.PutFilesRequest{
		RepoPath:     repo,
		Branch:       "main",
		Files:        []*git.File{{Path: name, Content: []byte(name)}},
		AuthorName:   "test",
		AuthorEmail:  "test@localhost",
		Message:      name,
		ExpectedHead: expected,
	})
}

// An empty ExpectedHead means the branch must not exist yet. gogit checks
// this. Gitaly read an empty expected_old_oid as "no check", so two first
// pushes to one branch both landed.
func TestLive_PutFilesExpectedHead(t *testing.T) {
	g := liveStorage(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := fmt.Sprintf("livetest/cas-%d", time.Now().UnixNano())
	require.NoError(t, g.CreateRepository(ctx, repo, "main"))
	t.Cleanup(func() { _ = g.DeleteRepository(context.Background(), repo) })

	first, err := put(ctx, g, repo, "", "a")
	require.NoError(t, err, "first commit on a new branch")

	_, err = put(ctx, g, repo, "", "b")
	assert.ErrorIs(t, err, git.ErrRefMoved, "a second 'branch must not exist' commit")

	second, err := put(ctx, g, repo, first, "c")
	require.NoError(t, err, "the right head")

	_, err = put(ctx, g, repo, first, "d")
	assert.ErrorIs(t, err, git.ErrRefMoved, "a stale head")

	commits, err := g.ListCommits(ctx, repo, "main", 10)
	require.NoError(t, err)
	require.Len(t, commits, 2, "only the two good commits landed")
	assert.Equal(t, second, commits[0].SHA)
}

// Eight first commits at once: exactly one wins, and no temp branch is left.
func TestLive_ConcurrentFirstCommits(t *testing.T) {
	g := liveStorage(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	repo := fmt.Sprintf("livetest/cas-race-%d", time.Now().UnixNano())
	require.NoError(t, g.CreateRepository(ctx, repo, "main"))
	t.Cleanup(func() { _ = g.DeleteRepository(context.Background(), repo) })

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, err := put(ctx, g, repo, "", fmt.Sprintf("f%d", i))
			errs <- err
		})
	}
	wg.Wait()
	close(errs)

	won := 0
	for err := range errs {
		if err == nil {
			won++
			continue
		}
		assert.ErrorIs(t, err, git.ErrRefMoved)
	}
	assert.Equal(t, 1, won, "exactly one first commit wins")

	commits, err := g.ListCommits(ctx, repo, "main", 10)
	require.NoError(t, err)
	assert.Len(t, commits, 1)

	stream, err := g.repo.refClient.FindLocalBranches(ctx, &pb.FindLocalBranchesRequest{Repository: g.repo.pbRepo(repo)})
	require.NoError(t, err)
	var branches []string
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		for _, b := range resp.GetLocalBranches() {
			branches = append(branches, string(b.GetName()))
		}
	}
	assert.Equal(t, []string{"refs/heads/main"}, branches, "temp branches are deleted")
}

// Deleting a repository that is not there is not an error, as on gogit.
func TestLive_DeleteMissingRepository(t *testing.T) {
	g := liveStorage(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	assert.NoError(t, g.DeleteRepository(ctx, fmt.Sprintf("livetest/missing-%d", time.Now().UnixNano())))
}
