package gitaly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	gitstorage "github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/alipourhabibi/Hades/internal/hades/storage/git/gogit"
)

// writeDir makes a temp directory that holds files, keyed by relative path.
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func listed(t *testing.T, s *GitalyArtifactStorage, prefix string) []string {
	t.Helper()
	got, err := s.ListFiles(context.Background(), prefix)
	if err != nil {
		t.Fatalf("ListFiles(%q): %v", prefix, err)
	}
	slices.Sort(got)
	return got
}

// The store sits on gogit here, the p7 setup. It passed the branch name where
// ListBlobs wants a hash, so every read failed.
func TestGitalyArtifactStorage_OnGogit(t *testing.T) {
	ctx := context.Background()

	t.Run("empty store reads as empty", func(t *testing.T) {
		s := New(gogit.New(t.TempDir()))
		if err := s.ensureRepo(ctx); err != nil {
			t.Fatal(err)
		}
		if got := listed(t, s, "a"); len(got) != 0 {
			t.Fatalf("list on an empty store = %v, want none", got)
		}
		files, err := s.Download(ctx, "a")
		if err != nil || len(files) != 0 {
			t.Fatalf("download on an empty store = %v, %v; want none, nil", files, err)
		}
	})

	t.Run("upload then download", func(t *testing.T) {
		s := New(gogit.New(t.TempDir()))
		loc, err := s.Upload(ctx, "acme/mod/v1", writeDir(t, map[string]string{"go.mod": "module x", "pkg/a.go": "package pkg"}))
		if err != nil {
			t.Fatalf("first upload: %v", err)
		}
		if loc != "gitaly://sdk-artifacts/acme/mod/v1" {
			t.Fatalf("location = %q", loc)
		}
		files, err := s.Download(ctx, "acme/mod/v1")
		if err != nil {
			t.Fatalf("download: %v", err)
		}
		got := map[string]string{}
		for _, f := range files {
			got[f.Path] = string(f.Content)
		}
		if len(got) != 2 || got["go.mod"] != "module x" || got["pkg/a.go"] != "package pkg" {
			t.Fatalf("download = %v", got)
		}
		rc, _, err := s.GetFile(ctx, "acme/mod/v1/go.mod")
		if err != nil {
			t.Fatalf("GetFile: %v", err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(b) != "module x" {
			t.Fatalf("GetFile = %q", b)
		}
	})

	t.Run("re-upload drops a removed file and keeps other prefixes", func(t *testing.T) {
		s := New(gogit.New(t.TempDir()))
		if _, err := s.Upload(ctx, "p", writeDir(t, map[string]string{"a": "1", "b": "2"})); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Upload(ctx, "q", writeDir(t, map[string]string{"c": "3"})); err != nil {
			t.Fatal(err)
		}
		// Starts with "p" but is not under it.
		if _, err := s.Upload(ctx, "p-x", writeDir(t, map[string]string{"d": "5"})); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Upload(ctx, "p", writeDir(t, map[string]string{"a": "4"})); err != nil {
			t.Fatal(err)
		}
		if got := listed(t, s, "p"); !slices.Equal(got, []string{"a"}) {
			t.Fatalf("p = %v, want [a]", got)
		}
		if got := listed(t, s, "q"); !slices.Equal(got, []string{"c"}) {
			t.Fatalf("q = %v, want [c]", got)
		}
		if got := listed(t, s, "p-x"); !slices.Equal(got, []string{"d"}) {
			t.Fatalf("p-x = %v, want [d]", got)
		}
	})

	t.Run("upload retries when another job moved the branch", func(t *testing.T) {
		g := &racingGit{Storage: gogit.New(t.TempDir()), races: 2}
		s := New(g)
		g.other = s
		if _, err := s.Upload(ctx, "mine", writeDir(t, map[string]string{"a": "1"})); err != nil {
			t.Fatalf("upload: %v", err)
		}
		if got := listed(t, s, "mine"); !slices.Equal(got, []string{"a"}) {
			t.Fatalf("mine = %v, want [a]", got)
		}
		if got := listed(t, s, "other"); len(got) != 2 {
			t.Fatalf("other = %v, want the 2 racing uploads", got)
		}
	})

	t.Run("upload gives up after too many races", func(t *testing.T) {
		g := &racingGit{Storage: gogit.New(t.TempDir()), races: uploadAttempts}
		s := New(g)
		g.other = s
		_, err := s.Upload(ctx, "mine", writeDir(t, map[string]string{"a": "1"}))
		if !errors.Is(err, gitstorage.ErrRefMoved) {
			t.Fatalf("err = %v, want ErrRefMoved", err)
		}
		if g.races != 0 {
			t.Fatalf("%d races left, so Upload stopped before its last try", g.races)
		}
	})
}

// racingGit lands an "other" upload just before each of the first races
// PutFiles calls for "mine", so that call has a stale ExpectedHead.
type racingGit struct {
	gitstorage.Storage
	other *GitalyArtifactStorage
	races int
	n     int
}

func (r *racingGit) PutFiles(ctx context.Context, req gitstorage.PutFilesRequest) (string, error) {
	if r.races > 0 && req.Message == "sdk artifacts: mine" {
		r.races--
		r.n++
		// Each race keeps the files of the one before and adds one.
		var files []*gitstorage.File
		for i := 1; i <= r.n; i++ {
			files = append(files, &gitstorage.File{Path: fmt.Sprintf("other/f%d", i), Content: []byte("x")})
		}
		if err := r.other.commit(ctx, "other", files); err != nil {
			return "", err
		}
	}
	return r.Storage.PutFiles(ctx, req)
}
