package gitaly

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
)

// GetFile and ReadFiles against a real Gitaly: by branch and by hash, a
// nested, an empty and a multi-chunk file, a directory, a missing path.
func TestLive_ReadByPath(t *testing.T) {
	g := liveStorage(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	repo := fmt.Sprintf("livetest/read-%d", time.Now().UnixNano())
	require.NoError(t, g.CreateRepository(ctx, repo, "main"))
	t.Cleanup(func() { _ = g.DeleteRepository(context.Background(), repo) })

	big := bytes.Repeat([]byte("0123456789abcdef"), 100_000) // 1.6 MB, many read chunks
	files := map[string][]byte{
		"root.proto":       []byte("root"),
		"a/b/c/deep.proto": []byte("deep"),
		"empty":            {},
		"big/blob.bin":     big,
	}
	var fs []*git.File
	for p, c := range files {
		fs = append(fs, &git.File{Path: p, Content: c})
	}
	sha, err := g.PutFiles(ctx, git.PutFilesRequest{
		RepoPath: repo, Branch: "main", Files: fs,
		AuthorName: "t", AuthorEmail: "t@localhost", Message: "m",
	})
	require.NoError(t, err)

	for _, ref := range []string{"main", sha, ""} {
		t.Run("ref="+ref, func(t *testing.T) {
			for p, want := range files {
				got, size, err := g.GetFile(ctx, repo, ref, p, 0)
				require.NoError(t, err, p)
				assert.True(t, bytes.Equal(want, got), "%s: content differs", p)
				assert.Equal(t, int64(len(want)), size, p)
			}
			paths := []string{"big/blob.bin", "empty", "a/b/c/deep.proto", "a//b/c/deep.proto"}
			var order []string
			err := g.ReadFiles(ctx, repo, ref, paths, func(p string, c []byte) error {
				order = append(order, p)
				want := files[strings.ReplaceAll(p, "//", "/")]
				assert.True(t, bytes.Equal(want, c), "%s: content differs", p)
				return nil
			})
			require.NoError(t, err)
			assert.Equal(t, paths, order)
		})
	}

	for _, p := range []string{"missing.proto", "a/b", "a/b/c/none.proto", "./root.proto", "a/../root.proto"} {
		_, _, err := g.GetFile(ctx, repo, "main", p, 0)
		assert.ErrorIs(t, err, git.ErrNotFound, "GetFile %s", p)
		err = g.ReadFiles(ctx, repo, "main", []string{"root.proto", p}, func(string, []byte) error { return nil })
		assert.ErrorIs(t, err, git.ErrNotFound, "ReadFiles %s", p)
	}
	_, _, err = g.GetFile(ctx, repo, "main", "big/blob.bin", 1<<20)
	assert.ErrorIs(t, err, git.ErrTooLarge, "Gitaly refuses before sending")
	_, _, err = g.GetFile(ctx, repo, "main", "root.proto", 1<<20)
	require.NoError(t, err)

	under, err := g.ListFiles(ctx, repo, "main", "a/b")
	require.NoError(t, err)
	assert.Equal(t, []string{"a/b/c/deep.proto"}, under)
	all, err := g.ListFiles(ctx, repo, "main", "")
	require.NoError(t, err)
	assert.Len(t, all, len(files))
	_, err = g.ListFiles(ctx, repo, "main", "nope")
	assert.ErrorIs(t, err, git.ErrNotFound)

	_, _, err = g.GetFile(ctx, repo, "nobranch", "root.proto", 0)
	assert.ErrorIs(t, err, git.ErrNotFound, "bad revision")
}
