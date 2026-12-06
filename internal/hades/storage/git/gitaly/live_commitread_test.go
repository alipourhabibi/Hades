package gitaly

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	pb "gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/alipourhabibi/Hades/internal/hades/testsupport"
)

// The whole-commit reads against a real Gitaly. gogit runs the same check.
func TestLive_CommitReads(t *testing.T) {
	testsupport.CheckCommitReads(t, liveStorage(t))
}

// A big file must reach the reader in more than one message, or the check
// above never tests the chunk path.
func TestLive_BigFileIsChunked(t *testing.T) {
	g := liveStorage(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	repo := fmt.Sprintf("readcheck/chunks-%d", time.Now().UnixNano())
	require.NoError(t, g.CreateRepository(ctx, repo, "main"))
	t.Cleanup(func() { _ = g.DeleteRepository(context.Background(), repo) })
	big := bytes.Repeat([]byte("0123456789abcdef"), 100_000)
	sha, err := g.PutFiles(ctx, git.PutFilesRequest{
		RepoPath: repo, Branch: "main", Files: []*git.File{{Path: "big.bin", Content: big}},
		AuthorName: "t", AuthorEmail: "t@localhost", Message: "m",
	})
	require.NoError(t, err)

	stream, err := g.treeSvc.blobClient.GetBlobs(ctx, &pb.GetBlobsRequest{
		Repository:    g.treeSvc.repo(repo),
		RevisionPaths: []*pb.GetBlobsRequest_RevisionPath{{Revision: sha, Path: []byte("big.bin")}},
		Limit:         -1,
	})
	require.NoError(t, err)
	n := 0
	for {
		_, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		n++
	}
	require.Greater(t, n, 1)
}
