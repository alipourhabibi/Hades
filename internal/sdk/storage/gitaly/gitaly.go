// Package gitaly implements sdkstorage.Backend by storing SDK artifact
// blobs in Gitaly repositories. It acts as a production artifact backend
// when git storage is already Gitaly and colocation of artifacts is desired.
package gitaly

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	gitstorage "github.com/alipourhabibi/Hades/internal/hades/storage/git"
	sdkstorage "github.com/alipourhabibi/Hades/internal/sdk/storage"
	"github.com/alipourhabibi/Hades/utils/paths"
)

const (
	artifactRepo   = "sdk-artifacts"
	artifactBranch = "main"
)

// GitalyArtifactStorage stores SDK artifact files in a dedicated Gitaly-backed
// git repository via the git.Storage abstraction.
type GitalyArtifactStorage struct {
	git gitstorage.Storage
}

// New creates a GitalyArtifactStorage backed by the given git.Storage.
func New(g gitstorage.Storage) *GitalyArtifactStorage {
	return &GitalyArtifactStorage{git: g}
}

// ensureRepo makes sure the one shared artifact repository exists.
//
// git.Storage.CreateRepository is documented idempotent, which is what makes
// this the whole implementation. It was not idempotent on the Gitaly backend,
// so this returned AlreadyExists from the second SDK job onwards and every job
// after the first failed permanently: nothing deletes the artifact repository,
// so there was no recovery short of intervening in Gitaly by hand.
func (g *GitalyArtifactStorage) ensureRepo(ctx context.Context) error {
	return g.git.CreateRepository(ctx, artifactRepo, artifactBranch)
}

// Upload commits every file under localDir into the artifact repository at
// keyPrefix and returns the location URI.
//
// It used to discard localDir and return a synthesised URI, so every SDK job
// was marked succeeded with a plausible-looking location and nothing was
// stored. The failure was invisible until someone tried to download a
// generated SDK.
func (g *GitalyArtifactStorage) Upload(ctx context.Context, keyPrefix string, localDir string) (string, error) {
	if err := paths.ValidatePath(keyPrefix); err != nil {
		return "", fmt.Errorf("gitaly artifact: key prefix %q: %w", keyPrefix, err)
	}
	if err := g.ensureRepo(ctx); err != nil {
		return "", fmt.Errorf("gitaly artifact: ensure repository: %w", err)
	}

	var files []*gitstorage.File
	err := filepath.WalkDir(localDir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(localDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if err := paths.ValidatePath(rel); err != nil {
			return fmt.Errorf("gitaly artifact: refusing %q: %w", rel, err)
		}
		// #nosec G304,G122 -- p comes from WalkDir over the temporary directory this process created; the relative path is validated above.
		content, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files = append(files, &gitstorage.File{
			Path:    path.Join(keyPrefix, rel),
			Content: content,
		})
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", fmt.Errorf("gitaly artifact: %s produced no files to store", localDir)
	}

	// Every SDK job writes to the same branch, and the worker runs several at
	// once. A job that loses the race reads the new head and tries again. The
	// other job wrote a different prefix, so our change is still right.
	// The wait is random, so jobs that lost together do not retry together.
	for attempt := 1; ; attempt++ {
		err := g.commit(ctx, keyPrefix, files)
		if err == nil {
			break
		}
		if !errors.Is(err, gitstorage.ErrRefMoved) || attempt == uploadAttempts {
			return "", err
		}
		wait := time.Duration(rand.Int64N(int64(retryWait) * int64(attempt))) // #nosec G404 -- jitter, not a secret.
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(wait):
		}
	}

	return fmt.Sprintf("gitaly://%s/%s", artifactRepo, keyPrefix), nil
}

// uploadAttempts is how many times Upload tries when another job moved the
// branch first.
const uploadAttempts = 5

// retryWait is the longest wait after the first lost race. It grows with
// each try.
const retryWait = 50 * time.Millisecond

// commit replaces every file under keyPrefix with files, on top of the
// current head. It returns git.ErrRefMoved when the head moved meanwhile.
func (g *GitalyArtifactStorage) commit(ctx context.Context, keyPrefix string, files []*gitstorage.File) error {
	// One head read for both the listing and ExpectedHead, so the files we
	// remove are the files of the commit we build on.
	head, err := g.head(ctx)
	if err != nil {
		return err
	}
	keys, err := g.pathsAt(ctx, head, keyPrefix)
	if err != nil {
		return err
	}

	// The existing paths under this prefix are replaced wholesale, so a
	// regenerated SDK that no longer emits a file removes it.
	var existingKeys []string
	for _, p := range keys {
		if _, ok := underPrefix(p, keyPrefix); ok {
			existingKeys = append(existingKeys, p)
		}
	}

	if _, err := g.git.PutFiles(ctx, gitstorage.PutFilesRequest{
		RepoPath:      artifactRepo,
		Branch:        artifactBranch,
		Files:         files,
		ExistingPaths: existingKeys,
		AuthorName:    "hades",
		AuthorEmail:   "hades@localhost",
		Message:       "sdk artifacts: " + keyPrefix,
		ExpectedHead:  head,
	}); err != nil {
		return fmt.Errorf("gitaly artifact: commit %s: %w", keyPrefix, err)
	}
	return nil
}

// head returns the artifact branch head, or "" when the branch does not exist.
func (g *GitalyArtifactStorage) head(ctx context.Context) (string, error) {
	commits, err := g.git.ListCommits(ctx, artifactRepo, artifactBranch, 1)
	if err != nil {
		if errors.Is(err, gitstorage.ErrNotFound) {
			return "", nil
		}
		return "", fmt.Errorf("gitaly artifact: read branch head: %w", err)
	}
	if len(commits) == 0 {
		return "", nil
	}
	return commits[0].SHA, nil
}

// pathsAt lists the file paths under keyPrefix at the commit head, as paths
// from the repository root, without the content. An empty head, or a prefix
// with nothing stored, means no files. It lists only that directory: the repo
// holds every SDK ever stored.
func (g *GitalyArtifactStorage) pathsAt(ctx context.Context, head, keyPrefix string) ([]string, error) {
	if head == "" {
		return nil, nil
	}
	keys, err := g.git.ListFiles(ctx, artifactRepo, head, keyPrefix)
	if errors.Is(err, gitstorage.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("gitaly artifact: list paths: %w", err)
	}
	return keys, nil
}

// underPrefix reports whether p is inside keyPrefix, and returns the remainder.
//
// The comparison is on a path boundary. A plain string prefix test, which is
// what this did, matched "abc-other/x" for the key "abc".
func underPrefix(p, keyPrefix string) (string, bool) {
	if keyPrefix == "" {
		return p, true
	}
	if !strings.HasPrefix(p, keyPrefix+"/") {
		return "", false
	}
	return p[len(keyPrefix)+1:], true
}

// Download retrieves all files stored under keyPrefix from the artifact repository.
//
// It reads only the files under key, at one head, in one batch read. Reading
// the whole repo and then filtering read every SDK ever stored.
func (g *GitalyArtifactStorage) Download(ctx context.Context, key string) ([]*sdkstorage.File, error) {
	head, err := g.head(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := g.pathsAt(ctx, head, key)
	if err != nil {
		return nil, err
	}
	var rels []string
	for _, p := range keys {
		if rel, ok := underPrefix(p, key); ok {
			rels = append(rels, rel)
		}
	}
	var files []*sdkstorage.File
	err = g.readAt(ctx, head, key, rels, func(rel string, content []byte) error {
		files = append(files, &sdkstorage.File{Path: rel, Content: content})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// ReadFiles reads keyPrefix/rel for each rel in one batch read at the branch
// head. The Go module proxy uses it to build a zip.
func (g *GitalyArtifactStorage) ReadFiles(ctx context.Context, keyPrefix string, rels []string, fn func(rel string, content []byte) error) error {
	head, err := g.head(ctx)
	if err != nil {
		return err
	}
	if head == "" {
		if len(rels) == 0 {
			return nil
		}
		return fmt.Errorf("gitaly artifact %s: %w", keyPrefix, sdkstorage.ErrNotFound)
	}
	return g.readAt(ctx, head, keyPrefix, rels, fn)
}

func (g *GitalyArtifactStorage) readAt(ctx context.Context, head, keyPrefix string, rels []string, fn func(rel string, content []byte) error) error {
	if len(rels) == 0 {
		return nil
	}
	full := make([]string, len(rels))
	byFull := make(map[string]string, len(rels))
	for i, r := range rels {
		full[i] = r
		if keyPrefix != "" {
			full[i] = keyPrefix + "/" + r
		}
		byFull[full[i]] = r
	}
	err := g.git.ReadFiles(ctx, artifactRepo, head, full, func(p string, content []byte) error {
		return fn(byFull[p], content)
	})
	if errors.Is(err, gitstorage.ErrNotFound) {
		return fmt.Errorf("gitaly artifact %s: %w", keyPrefix, sdkstorage.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("gitaly artifact: read %s: %w", keyPrefix, err)
	}
	return nil
}

// ListFiles returns the relative paths of every blob under keyPrefix.
// It reads paths only, not content. The Go module proxy calls it on every
// zip request.
func (g *GitalyArtifactStorage) ListFiles(ctx context.Context, keyPrefix string) ([]string, error) {
	head, err := g.head(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := g.pathsAt(ctx, head, keyPrefix)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range keys {
		if rel, ok := underPrefix(p, keyPrefix); ok {
			out = append(out, rel)
		}
	}
	return out, nil
}

// GetFile fetches a single artifact blob by its exact key path.
func (g *GitalyArtifactStorage) GetFile(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	content, size, err := g.git.GetFile(ctx, artifactRepo, artifactBranch, key, 0)
	if err != nil {
		// The interface sentinel, so the Go module proxy classifies a missing
		// artifact the same way on every backend.
		if errors.Is(err, gitstorage.ErrNotFound) {
			return nil, 0, fmt.Errorf("gitaly artifact %s: %w", key, sdkstorage.ErrNotFound)
		}
		return nil, 0, err
	}
	return io.NopCloser(bytes.NewReader(content)), size, nil
}

var (
	_ sdkstorage.Backend    = (*GitalyArtifactStorage)(nil)
	_ sdkstorage.FileReader = (*GitalyArtifactStorage)(nil)
)
