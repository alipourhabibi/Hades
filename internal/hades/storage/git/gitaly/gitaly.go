// Package gitaly implements git.Storage by wrapping the Gitaly gRPC services.
package gitaly

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/alipourhabibi/Hades/utils/paths"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GitalyStorage implements git.Storage using the Gitaly gRPC sub-services.
type GitalyStorage struct {
	repo      *RepositoryService
	op        *OperationService
	commitSvc *CommitService
	treeSvc   *TreeService
	diffSvc   *DiffService
	svc       *StorageService
}

// New creates a GitalyStorage from the sub-service clients in StorageService.
// The StorageService owns the shared connection, which Close releases.
func New(svc *StorageService) *GitalyStorage {
	return &GitalyStorage{
		repo:      svc.RepositoryService,
		op:        svc.OperattionService,
		commitSvc: svc.CommitService,
		treeSvc:   svc.TreeService,
		diffSvc:   svc.DiffService,
		svc:       svc,
	}
}

// Close releases the shared Gitaly connection.
func (g *GitalyStorage) Close() error {
	return g.svc.Close()
}

func (g *GitalyStorage) CreateRepository(ctx context.Context, repoPath, defaultBranch string) error {
	// The same guard gogit applies. repoPath becomes Gitaly's RelativePath, so
	// an unvalidated module name escapes the storage layout here too.
	if err := git.ValidateRepoPath(repoPath); err != nil {
		return err
	}
	err := g.repo.CreateRepository(ctx, &registryv1.Module{
		Name:          repoPath,
		DefaultBranch: defaultBranch,
	})
	// git.Storage documents CreateRepository as idempotent, and gogit already
	// is. Gitaly reports AlreadyExists, which is the same outcome the caller
	// asked for, so it is success here rather than an error to be handled at
	// every call site.
	if grpcCode(err) == codes.AlreadyExists {
		return nil
	}
	return err
}

func (g *GitalyStorage) DeleteRepository(ctx context.Context, repoPath string) error {
	if err := git.ValidateRepoPath(repoPath); err != nil {
		return err
	}
	// A missing repository is already deleted. gogit agrees, and the crash
	// cleanup deletes a repository that may never have been made.
	if err := g.repo.DeleteRepository(ctx, &registryv1.Module{Name: repoPath}); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

func (g *GitalyStorage) PutFiles(ctx context.Context, req git.PutFilesRequest) (string, error) {
	user := &identityv1.User{
		Id:       req.AuthorEmail,
		Username: req.AuthorName,
		Email:    req.AuthorEmail,
	}
	if req.ExpectedHead == "" {
		return g.createBranch(ctx, user, req)
	}
	return g.op.UserCommitFiles(ctx, user, req)
}

// createBranch makes the first commit on a branch that must not exist yet.
//
// Gitaly reads an empty expected_old_oid as "no check", and it rejects the
// zero ID there. So two first commits to one branch both landed. Instead we
// commit to a temp branch, then create the real branch with WriteRef. WriteRef
// with the zero ID fails if the branch exists, so only one first commit wins.
func (g *GitalyStorage) createBranch(ctx context.Context, user *identityv1.User, req git.PutFilesRequest) (string, error) {
	tmp := "hades-tmp/" + rand.Text()
	tmpReq := req
	tmpReq.Branch = tmp
	sha, err := g.op.UserCommitFiles(ctx, user, tmpReq)
	if err != nil {
		return "", err
	}
	defer func() {
		// Cleanup runs even when the request was cancelled.
		_ = g.repo.DeleteRef(context.WithoutCancel(ctx), req.RepoPath, "refs/heads/"+tmp)
	}()

	if err := g.repo.CreateRef(ctx, req.RepoPath, "refs/heads/"+req.Branch, sha); err != nil {
		// Do not trust the error code. If the branch is there now, someone
		// else made it first.
		if commits, lerr := g.ListCommits(ctx, req.RepoPath, req.Branch, 1); lerr == nil && len(commits) > 0 {
			return "", fmt.Errorf("%w: %w", git.ErrRefMoved, err)
		}
		return "", fmt.Errorf("gitaly: create branch %s: %w", req.Branch, err)
	}
	return sha, nil
}

func (g *GitalyStorage) RollbackCommit(ctx context.Context, repoPath, branch, currentHead, previousHead string) error {
	return g.op.RollbackCommit(ctx, &registryv1.Module{Name: repoPath, DefaultBranch: branch}, currentHead, previousHead)
}

func (g *GitalyStorage) GetFile(ctx context.Context, repoPath, ref, filePath string, maxSize int64) ([]byte, int64, error) {
	content, size, err := g.treeSvc.GetFileContent(ctx, repoPath, ref, filePath, maxSize)
	if err != nil {
		// Gitaly refuses an object over max_size with FailedPrecondition.
		if maxSize > 0 && grpcCode(err) == codes.FailedPrecondition {
			return nil, 0, fmt.Errorf("%w: %w", git.ErrTooLarge, err)
		}
		if isTreeNotFound(err) {
			return nil, 0, notFound(err)
		}
		return nil, 0, err
	}
	return content, size, nil
}

func (g *GitalyStorage) ReadFiles(ctx context.Context, repoPath, ref string, paths []string, fn func(path string, content []byte) error) error {
	// An error from fn is the caller's. It goes back as it is, never read as
	// a gRPC not-found.
	var fnErr error
	err := g.treeSvc.ReadFiles(ctx, repoPath, ref, paths, func(p string, c []byte) error {
		fnErr = fn(p, c)
		return fnErr
	})
	if err != nil && fnErr == nil && isTreeNotFound(err) {
		return notFound(err)
	}
	return err
}

// isNotFound reports whether err means the requested path or revision is not in
// the repository, from either our own sentinel or Gitaly's gRPC status.
func isNotFound(err error) bool {
	if errors.Is(err, ErrTreeNotFound) {
		return true
	}
	return grpcCode(err) == codes.NotFound
}

// isTreeNotFound is isNotFound for the tree calls: GetFile, ReadFiles and
// GetTreeEntries.
// Gitaly answers a missing path or revision with InvalidArgument. gogit says
// not found, so we do too. A bad gitaly config also gives InvalidArgument and
// reads as not found here, but every other call still fails loudly.
// Other calls do not use this: InvalidArgument there can be a real bug.
func isTreeNotFound(err error) bool {
	return isNotFound(err) || grpcCode(err) == codes.InvalidArgument
}

// grpcCode returns the gRPC status code carried by err, unwrapping first.
//
// status.Code does a bare type assertion, so it reports Unknown for any error
// that has been wrapped, and the sub-services here wrap everything with
// fmt.Errorf("%w"). That is why a missing file came back as Internal on the
// Gitaly backend and NotFound on gogit: the status was there, the check could
// not see it, and a client's error code depended on a server-side
// configuration choice it cannot see.
func grpcCode(err error) codes.Code {
	if err == nil {
		return codes.OK
	}
	var se interface{ GRPCStatus() *status.Status }
	if errors.As(err, &se) {
		return se.GRPCStatus().Code()
	}
	return codes.Unknown
}

// ListFiles lists the paths at ref.
//
// ref is honoured. It used to be accepted and ignored, so a caller asking for a
// specific commit was silently answered from the default branch.
func (g *GitalyStorage) ListFiles(ctx context.Context, repoPath, ref, dir string) ([]string, error) {
	if dir == "" {
		return g.commitSvc.ListFilesAtRef(ctx, repoPath, ref)
	}
	// One directory, not the whole repository. The shared artifact repo holds
	// every SDK ever stored, and a Go proxy zip needs only one.
	paths, err := g.treeSvc.ListFilesUnder(ctx, repoPath, ref, dir)
	if err != nil && isTreeNotFound(err) {
		return nil, notFound(err)
	}
	return paths, err
}

// ListBlobs lists the paths, then reads them with GetBlobs.
// We do not use Gitaly's ListBlobs call. It sends the path on every chunk of
// a big file, and it lists two files with the same bytes only once.
func (g *GitalyStorage) ListBlobs(ctx context.Context, repoPath, commitHash string) ([]*git.File, error) {
	ps, err := g.commitPaths(ctx, repoPath, commitHash)
	if err != nil {
		return nil, err
	}
	files := make([]*git.File, 0, len(ps))
	err = g.ReadFiles(ctx, repoPath, commitHash, ps, func(p string, c []byte) error {
		files = append(files, &git.File{Path: p, Content: c})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// StreamBlobsToDir writes every file at commitHash under dir, one file in
// memory at a time.
func (g *GitalyStorage) StreamBlobsToDir(ctx context.Context, repoPath, commitHash, dir string) error {
	ps, err := g.commitPaths(ctx, repoPath, commitHash)
	if err != nil {
		return err
	}
	return g.ReadFiles(ctx, repoPath, commitHash, ps, func(p string, c []byte) error {
		dest := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			return fmt.Errorf("mkdir for %s: %w", p, err)
		}
		// #nosec G304 -- commitPaths checked p with paths.ValidatePath, and it is rooted at dir.
		f, err := os.Create(dest)
		if err != nil {
			return fmt.Errorf("create %s: %w", p, err)
		}
		if _, err := f.Write(c); err != nil {
			_ = f.Close()
			return fmt.Errorf("write %s: %w", p, err)
		}
		// A failed close can leave a short file on disk.
		if err := f.Close(); err != nil {
			return fmt.Errorf("closing %s: %w", p, err)
		}
		return nil
	})
}

// commitPaths returns every file path at commitHash.
// Gitaly answers an unknown revision with an empty list, so an empty list
// asks if the commit exists. A commit can have an empty tree.
func (g *GitalyStorage) commitPaths(ctx context.Context, repoPath, commitHash string) ([]string, error) {
	// An empty revision would read HEAD. That is not a commit read.
	if commitHash == "" {
		return nil, git.ErrNotFound
	}
	ps, err := g.commitSvc.ListFilesAtRef(ctx, repoPath, commitHash)
	if err != nil {
		return nil, g.listBlobsError(ctx, repoPath, commitHash, err)
	}
	if len(ps) == 0 {
		commits, err := g.ListCommits(ctx, repoPath, commitHash, 1)
		if errors.Is(err, git.ErrNotFound) || (err == nil && len(commits) == 0) {
			return nil, git.ErrNotFound
		}
		return nil, err
	}
	// Check on the way out too. These paths become files on disk.
	for _, p := range ps {
		if err := paths.ValidatePath(p); err != nil {
			return nil, fmt.Errorf("gitaly: refusing blob %q: %w", p, err)
		}
	}
	return ps, nil
}

// listBlobsError turns a ListBlobs error into git.ErrNotFound when the
// revision does not exist, like gogit does. Gitaly reports that case as
// Internal, so we ask if the revision resolves. This costs one call, and only
// on the error path. We do not match the text, because it is git's English.
func (g *GitalyStorage) listBlobsError(ctx context.Context, repoPath, commitHash string, err error) error {
	if isNotFound(err) {
		return notFound(err)
	}
	// A cancelled or timed out request is not worth one more call.
	if ctx.Err() != nil {
		return err
	}
	commits, lerr := g.ListCommits(ctx, repoPath, commitHash, 1)
	if errors.Is(lerr, git.ErrNotFound) || (lerr == nil && len(commits) == 0) {
		return notFound(err)
	}
	return err
}

// notFound is git.ErrNotFound with gitaly's error kept inside, for a caller
// that logs it.
func notFound(err error) error {
	return fmt.Errorf("%w: %w", git.ErrNotFound, err)
}

func (g *GitalyStorage) GetTreeEntries(ctx context.Context, repoPath, ref, dir string) ([]*git.TreeEntry, error) {
	pbEntries, err := g.treeSvc.GetTreeEntries(ctx, repoPath, ref, dir)
	if err != nil {
		if isTreeNotFound(err) {
			return nil, notFound(err)
		}
		return nil, err
	}
	entries := make([]*git.TreeEntry, len(pbEntries))
	for i, e := range pbEntries {
		t := git.TreeEntryTypeFile
		if e.Type == registryv1.FileEntryType_FILE_ENTRY_TYPE_DIR {
			t = git.TreeEntryTypeDir
		}
		entries[i] = &git.TreeEntry{
			Name: e.Name,
			Path: e.Path,
			OID:  e.Oid,
			Type: t,
			Mode: e.Mode,
		}
	}
	return entries, nil
}

// ListCommits returns commits reachable from ref, newest first.
//
// It previously returned "not yet implemented" while satisfying the interface
// at compile time, so the Gitaly backend answered a supported API call with an
// error at runtime and nothing said so at wiring time.
func (g *GitalyStorage) ListCommits(ctx context.Context, repoPath, ref string, limit int) ([]*git.CommitInfo, error) {
	if limit <= 0 {
		limit = git.DefaultCommitLimit
	}
	commits, err := g.commitSvc.ListCommits(ctx, repoPath, ref, limit)
	if err != nil {
		if isNotFound(err) {
			return nil, git.ErrNotFound
		}
		return nil, err
	}
	return commits, nil
}

func (g *GitalyStorage) GetCommitDiff(ctx context.Context, repoPath, commitHash string) ([]*git.FileDiff, error) {
	gitalyDiffs, err := g.diffSvc.GetCommitDiff(ctx, repoPath, commitHash)
	if err != nil {
		return nil, err
	}
	diffs := make([]*git.FileDiff, len(gitalyDiffs))
	for i, d := range gitalyDiffs {
		diffs[i] = &git.FileDiff{
			FromPath:      d.FromPath,
			ToPath:        d.ToPath,
			IsNewFile:     d.IsNewFile,
			IsDeletedFile: d.IsDeletedFile,
			IsRenamedFile: d.IsRenamedFile,
			Additions:     d.Additions,
			Deletions:     d.Deletions,
			Patch:         d.Patch,
			Binary:        d.Binary,
			TooLarge:      d.TooLarge,
		}
	}
	return diffs, nil
}

var _ git.Storage = (*GitalyStorage)(nil)
