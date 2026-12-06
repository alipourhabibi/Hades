package gitaly

import (
	"context"
	"errors"
	"testing"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git/gogit"
	sdkstorage "github.com/alipourhabibi/Hades/internal/sdk/storage"
)

func TestGitalyArtifactStorage_ReadFiles(t *testing.T) {
	ctx := context.Background()
	s := New(gogit.New(t.TempDir()))
	if _, err := s.Upload(ctx, "acme/mod/v1/go", writeDir(t, map[string]string{"go.mod": "module x", "pkg/a.go": "package pkg"})); err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	err := s.ReadFiles(ctx, "acme/mod/v1/go", []string{"pkg/a.go", "go.mod"}, func(rel string, c []byte) error {
		got[rel] = string(c)
		return nil
	})
	if err != nil || got["go.mod"] != "module x" || got["pkg/a.go"] != "package pkg" || len(got) != 2 {
		t.Fatalf("ReadFiles = %v, %v", got, err)
	}

	err = s.ReadFiles(ctx, "acme/mod/v1/go", []string{"go.mod", "missing.go"}, func(string, []byte) error { return nil })
	if !errors.Is(err, sdkstorage.ErrNotFound) {
		t.Fatalf("missing key = %v, want sdkstorage.ErrNotFound", err)
	}

	empty := New(gogit.New(t.TempDir()))
	if err := empty.ensureRepo(ctx); err != nil {
		t.Fatal(err)
	}
	err = empty.ReadFiles(ctx, "acme", []string{"go.mod"}, func(string, []byte) error { return nil })
	if !errors.Is(err, sdkstorage.ErrNotFound) {
		t.Fatalf("empty store = %v, want sdkstorage.ErrNotFound", err)
	}
}
