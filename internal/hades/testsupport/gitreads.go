package testsupport

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gitstorage "github.com/alipourhabibi/Hades/internal/hades/storage/git"
)

// commitReadFiles is the file set CheckCommitReads stores and reads back.
// Sizes sit on both sides of 61440, a stream chunk seen from Gitaly, and of
// 131072, Gitaly's write buffer. The bytes are random, so a lost, moved or
// repeated chunk changes them.
func commitReadFiles() map[string][]byte {
	r := rand.New(rand.NewSource(1)) // #nosec G404 -- test data, not a secret.
	random := func(n int) []byte {
		b := make([]byte, n)
		_, _ = r.Read(b)
		return b
	}
	files := map[string][]byte{
		"empty.proto":       {},
		"other/empty.proto": {},
		"a/b/c/deep.proto":  []byte("deep"),
		"big/1600000.bin":   random(1_600_000),
	}
	for _, n := range []int{1, 61439, 61440, 61441, 122880, 131071, 131072, 131073, 200466} {
		files[fmt.Sprintf("sizes/%d.bin", n)] = random(n)
	}
	// Two paths, the same bytes. Git stores them as one object.
	same := random(70000)
	files["same/a.proto"] = same
	files["same/again/a.proto"] = append([]byte(nil), same...)
	return files
}

// CheckCommitReads stores a file set in a new repository and checks that
// ListBlobs and StreamBlobsToDir give back every file, whole. It runs the
// same checks on any git.Storage, so both backends must agree.
func CheckCommitReads(t *testing.T, s gitstorage.Storage) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	repo := fmt.Sprintf("readcheck/commit-%d", time.Now().UnixNano())
	require.NoError(t, s.CreateRepository(ctx, repo, "main"))
	t.Cleanup(func() { _ = s.DeleteRepository(context.Background(), repo) })

	want := commitReadFiles()
	var files []*gitstorage.File
	for p, c := range want {
		files = append(files, &gitstorage.File{Path: p, Content: c})
	}
	sha, err := s.PutFiles(ctx, gitstorage.PutFilesRequest{
		RepoPath: repo, Branch: "main", Files: files,
		AuthorName: "t", AuthorEmail: "t@localhost", Message: "files",
	})
	require.NoError(t, err)

	t.Run("ListBlobs", func(t *testing.T) {
		got, err := s.ListBlobs(ctx, repo, sha)
		require.NoError(t, err)
		gotMap := map[string][]byte{}
		for _, f := range got {
			gotMap[f.Path] = f.Content
		}
		sameFiles(t, want, gotMap)
	})

	t.Run("StreamBlobsToDir", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, s.StreamBlobsToDir(ctx, repo, sha, dir))
		got := map[string][]byte{}
		root := os.DirFS(dir)
		err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			c, err := fs.ReadFile(root, p)
			got[p] = c
			return err
		})
		require.NoError(t, err)
		sameFiles(t, want, got)
	})

	t.Run("unknown commit", func(t *testing.T) {
		for _, h := range []string{"0123456789abcdef0123456789abcdef01234567", ""} {
			_, err := s.ListBlobs(ctx, repo, h)
			assert.ErrorIs(t, err, gitstorage.ErrNotFound, "ListBlobs %q", h)
			err = s.StreamBlobsToDir(ctx, repo, h, t.TempDir())
			assert.ErrorIs(t, err, gitstorage.ErrNotFound, "StreamBlobsToDir %q", h)
		}
	})

	t.Run("empty tree", func(t *testing.T) {
		var all []string
		for p := range want {
			all = append(all, p)
		}
		empty, err := s.PutFiles(ctx, gitstorage.PutFilesRequest{
			RepoPath: repo, Branch: "main", ExistingPaths: all, ExpectedHead: sha,
			AuthorName: "t", AuthorEmail: "t@localhost", Message: "delete all",
		})
		require.NoError(t, err)
		got, err := s.ListBlobs(ctx, repo, empty)
		require.NoError(t, err)
		assert.Empty(t, got)
		dir := t.TempDir()
		require.NoError(t, s.StreamBlobsToDir(ctx, repo, empty, dir))
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
}

func sameFiles(t *testing.T, want, got map[string][]byte) {
	t.Helper()
	for p, w := range want {
		g, ok := got[p]
		if !assert.True(t, ok, "%s: missing", p) {
			continue
		}
		assert.True(t, bytes.Equal(w, g), "%s: got %d bytes, want %d", p, len(g), len(w))
	}
	for p := range got {
		_, ok := want[p]
		assert.True(t, ok, "%s: not stored", p)
	}
}
