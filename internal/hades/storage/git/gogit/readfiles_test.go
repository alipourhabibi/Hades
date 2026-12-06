package gogit_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
)

func putFiles(t *testing.T, s git.Storage, repo, head string, files map[string]string) string {
	t.Helper()
	var fs []*git.File
	for p, c := range files {
		fs = append(fs, &git.File{Path: p, Content: []byte(c)})
	}
	sha, err := s.PutFiles(context.Background(), git.PutFilesRequest{
		RepoPath: repo, Branch: "main", Files: fs, ExpectedHead: head,
		AuthorName: "t", AuthorEmail: "t@localhost", Message: "m",
	})
	require.NoError(t, err)
	return sha
}

func TestReadFiles(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	putFiles(t, s, "o/r", "", map[string]string{"a.proto": "A", "x/y/b.proto": "B", "empty": ""})

	t.Run("in order", func(t *testing.T) {
		var order []string
		got := map[string]string{}
		err := s.ReadFiles(ctx, "o/r", "main", []string{"x/y/b.proto", "empty", "a.proto"}, func(p string, c []byte) error {
			order = append(order, p)
			got[p] = string(c)
			return nil
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"x/y/b.proto", "empty", "a.proto"}, order)
		assert.Equal(t, map[string]string{"a.proto": "A", "x/y/b.proto": "B", "empty": ""}, got)
	})

	t.Run("missing path and directory are not found", func(t *testing.T) {
		for _, p := range []string{"nope", "x/y"} {
			err := s.ReadFiles(ctx, "o/r", "main", []string{"a.proto", p}, func(string, []byte) error { return nil })
			assert.ErrorIs(t, err, git.ErrNotFound, p)
		}
	})

	t.Run("bad ref is not found", func(t *testing.T) {
		err := s.ReadFiles(ctx, "o/r", "nobranch", []string{"a.proto"}, func(string, []byte) error { return nil })
		assert.ErrorIs(t, err, git.ErrNotFound)
	})

	t.Run("fn error stops the read", func(t *testing.T) {
		stop := fmt.Errorf("stop")
		calls := 0
		err := s.ReadFiles(ctx, "o/r", "main", []string{"a.proto", "empty"}, func(string, []byte) error {
			calls++
			return stop
		})
		assert.ErrorIs(t, err, stop)
		assert.Equal(t, 1, calls)
	})
}

// The object cache is shared by every repo. A commit from one repo must still
// be unknown to another, loose and packed.
func TestSharedCacheDoesNotCrossRepos(t *testing.T) {
	for _, packed := range []bool{false, true} {
		t.Run(fmt.Sprintf("packed=%v", packed), func(t *testing.T) {
			s, root := newTestStorage(t)
			ctx := context.Background()
			require.NoError(t, s.CreateRepository(ctx, "o/x", "main"))
			require.NoError(t, s.CreateRepository(ctx, "o/y", "main"))
			shaX := putFiles(t, s, "o/x", "", map[string]string{"secret.proto": "only in x"})
			putFiles(t, s, "o/y", "", map[string]string{"other.proto": "y"})

			if packed {
				r, err := gogit.PlainOpen(filepath.Join(root, "o/x"))
				require.NoError(t, err)
				require.NoError(t, r.RepackObjects(&gogit.RepackConfig{}))
			}

			// Warm the cache with x's objects.
			got, _, err := s.GetFile(ctx, "o/x", shaX, "secret.proto", 0)
			require.NoError(t, err)
			require.Equal(t, "only in x", string(got))

			_, _, err = s.GetFile(ctx, "o/y", shaX, "secret.proto", 0)
			assert.ErrorIs(t, err, git.ErrNotFound)
			err = s.ReadFiles(ctx, "o/y", shaX, []string{"secret.proto"}, func(string, []byte) error { return nil })
			assert.ErrorIs(t, err, git.ErrNotFound)
		})
	}
}

// Readers and a writer on one repo, sharing the object cache. Run with -race.
// The readers ask by commit hash; TestReadBranchDuringPush covers the branch.
func TestSharedCacheConcurrentReadWrite(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	first := putFiles(t, s, "o/r", "", map[string]string{"a.proto": "0"})

	var wg sync.WaitGroup
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				got, _, err := s.GetFile(ctx, "o/r", first, "a.proto", 0)
				assert.NoError(t, err)
				assert.Equal(t, "0", string(got))
				assert.NoError(t, s.ReadFiles(ctx, "o/r", first, []string{"a.proto"}, func(string, []byte) error { return nil }))
			}
		}()
	}
	head := first
	for i := 1; i <= 20; i++ {
		head = putFiles(t, s, "o/r", head, map[string]string{"a.proto": fmt.Sprint(i)})
	}
	close(done)
	wg.Wait()

	got, _, err := s.GetFile(ctx, "o/r", "main", "a.proto", 0)
	require.NoError(t, err)
	assert.Equal(t, "20", string(got), "refs are read from disk, so the last write is seen")
}

// A read of the branch during a push must see the old head or the new one.
// go-git's SetReference truncated the ref file and then wrote it, so a read
// in between saw an empty ref and answered not found.
func TestReadBranchDuringPush(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	head := putFiles(t, s, "o/r", "", map[string]string{"a.proto": "0"})

	var wg sync.WaitGroup
	done := make(chan struct{})
	var failures atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if _, _, err := s.GetFile(ctx, "o/r", "main", "a.proto", 0); err != nil {
					failures.Add(1)
				}
			}
		}()
	}
	for i := 1; i <= 30; i++ {
		head = putFiles(t, s, "o/r", head, map[string]string{"a.proto": fmt.Sprint(i)})
	}
	require.NoError(t, s.RollbackCommit(ctx, "o/r", "main", head, head))
	close(done)
	wg.Wait()
	assert.Zero(t, failures.Load(), "a read during a push must never be not found")
}

// A crash between the temp write and the rename must not leave a branch.
func TestSetRefLeavesNoBranchBehind(t *testing.T) {
	s, root := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	putFiles(t, s, "o/r", "", map[string]string{"a.proto": "0"})
	entries, err := os.ReadDir(filepath.Join(root, "o/r/refs/heads"))
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"main"}, names)
}

func TestRollbackRefusesARefOutsideRefs(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	head := putFiles(t, s, "o/r", "", map[string]string{"a.proto": "0"})
	err := s.RollbackCommit(ctx, "o/r", "../../x", "", head)
	require.Error(t, err)
}

func TestListFilesUnderDir(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	putFiles(t, s, "o/r", "", map[string]string{"a/b/x.proto": "1", "a/b/c/y.proto": "2", "a/bc/z.proto": "3", "top": "4"})

	got, err := s.ListFiles(ctx, "o/r", "main", "a/b")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a/b/x.proto", "a/b/c/y.proto"}, got, "paths from the root, and a/bc is not under a/b")

	all, err := s.ListFiles(ctx, "o/r", "main", "")
	require.NoError(t, err)
	assert.Len(t, all, 4)

	_, err = s.ListFiles(ctx, "o/r", "main", "nope")
	assert.ErrorIs(t, err, git.ErrNotFound)
}

func TestGetFileMaxSize(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	putFiles(t, s, "o/r", "", map[string]string{"big": "0123456789"})

	_, _, err := s.GetFile(ctx, "o/r", "main", "big", 9)
	assert.ErrorIs(t, err, git.ErrTooLarge)
	got, size, err := s.GetFile(ctx, "o/r", "main", "big", 10)
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(got))
	assert.Equal(t, int64(10), size)
	_, _, err = s.GetFile(ctx, "o/r", "main", "big", 0)
	require.NoError(t, err, "0 is no limit")
}

// A file over maxSize is refused without reading it into memory.
func TestGetFileMaxSizeReadsNoContent(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	require.NoError(t, s.CreateRepository(ctx, "o/r", "main"))
	putFiles(t, s, "o/r", "", map[string]string{"big": strings.Repeat("0123456789abcdef", 4<<20)}) // 64 MiB
	runtime.GC()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, _, err := s.GetFile(ctx, "o/r", "main", "big", 16<<20)
	runtime.ReadMemStats(&after)
	assert.ErrorIs(t, err, git.ErrTooLarge)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8<<20), "the 64 MiB blob must not be read")

	got, size, err := s.GetFile(ctx, "o/r", "main", "big", 0)
	require.NoError(t, err)
	assert.Equal(t, int64(64<<20), size)
	assert.Len(t, got, 64<<20, "a large object still reads whole when asked")
}
