package gitaly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/config"
	pb "gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
)

// ErrTreeNotFound is returned when a requested path or revision is absent from
// the repository. GitalyStorage maps it onto git.ErrNotFound, which is the
// error the git.Storage interface documents.
var ErrTreeNotFound = errors.New("gitaly: tree entry not found")

// TreeService wraps Gitaly's CommitServiceClient and BlobServiceClient.
type TreeService struct {
	commitClient       pb.CommitServiceClient
	blobClient         pb.BlobServiceClient
	defaultStorageName string
}

func newTreeService(conn *grpc.ClientConn, c config.Gitaly) *TreeService {
	return &TreeService{
		commitClient:       pb.NewCommitServiceClient(conn),
		blobClient:         pb.NewBlobServiceClient(conn),
		defaultStorageName: c.DefaultStorageName,
	}
}

// revisionOrHead returns the git revision to read, defaulting to HEAD.
//
// Callers pass a commit hash when the request named one. Reading HEAD in that
// case would silently answer from the default branch, so the caller would get
// content from a commit other than the one it asked for.
func revisionOrHead(ref string) []byte {
	if ref == "" {
		return []byte("HEAD")
	}
	return []byte(ref)
}

// GetFileContent fetches the raw byte content of a single file at ref.
// An empty ref reads the repository HEAD.
//
// repoPath is used as it is. It was split into owner and module and joined
// again, so the one-part "sdk-artifacts" repo was read as
// "sdk-artifacts/sdk-artifacts", and every artifact read was not found.
//
// It is one TreeEntry call. Listing the parent directory and then reading the
// blob cost two streams and a scan of every sibling.
func (s *TreeService) GetFileContent(ctx context.Context, repoPath, ref, filePath string, maxSize int64) ([]byte, int64, error) {
	clean, ok := filePathOf(filePath)
	if !ok {
		return nil, 0, ErrTreeNotFound
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := s.commitClient.TreeEntry(ctx, &pb.TreeEntryRequest{
		Repository: s.repo(repoPath),
		Revision:   revisionOrHead(ref),
		Path:       []byte(clean),
		// Gitaly checks the size before it sends anything. 0 is no limit.
		MaxSize: maxSize,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("TreeEntry: %w", err)
	}

	var content []byte
	var size int64
	first := true
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, fmt.Errorf("TreeEntry recv: %w", err)
		}
		if first {
			first = false
			// Gitaly answers a directory or a submodule with OK and no data.
			// Neither is the file.
			if msg.GetType() != pb.TreeEntryResponse_BLOB {
				return nil, 0, ErrTreeNotFound
			}
			size = msg.GetSize()
		}
		content = append(content, msg.GetData()...)
	}
	if first {
		return nil, 0, ErrTreeNotFound
	}
	return content, size, nil
}

// getBlobsBatch is how many paths go in one GetBlobs request. It keeps a big
// SDK far under the gRPC message limit.
const getBlobsBatch = 500

// ReadFiles reads each path at ref and calls fn once per path, in order.
// It is one GetBlobs stream per getBlobsBatch paths, not one call per file.
// A path that is missing, a directory or a submodule is ErrTreeNotFound.
func (s *TreeService) ReadFiles(ctx context.Context, repoPath, ref string, paths []string, fn func(path string, content []byte) error) error {
	for i := 0; i < len(paths); i += getBlobsBatch {
		end := min(i+getBlobsBatch, len(paths))
		if err := s.readBlobs(ctx, repoPath, ref, paths[i:end], fn); err != nil {
			return err
		}
	}
	return nil
}

func (s *TreeService) readBlobs(ctx context.Context, repoPath, ref string, paths []string, fn func(string, []byte) error) error {
	// Cancel closes the stream if fn fails part way.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	rev := string(revisionOrHead(ref))
	want := make([]string, len(paths))
	req := make([]*pb.GetBlobsRequest_RevisionPath, len(paths))
	for i, p := range paths {
		clean, ok := filePathOf(p)
		if !ok {
			return fmt.Errorf("%s: %w", p, ErrTreeNotFound)
		}
		want[i] = clean
		req[i] = &pb.GetBlobsRequest_RevisionPath{Revision: rev, Path: []byte(want[i])}
	}
	stream, err := s.blobClient.GetBlobs(ctx, &pb.GetBlobsRequest{
		Repository:    s.repo(repoPath),
		RevisionPaths: req,
		Limit:         -1,
	})
	if err != nil {
		return fmt.Errorf("GetBlobs: %w", err)
	}

	// Answers come in request order. Only the first message of an answer has
	// an oid, or no oid and no data when the path is missing. A later chunk has
	// data and no oid. Gitaly does not promise the path is only on the first
	// message, so we do not use it to find a new answer.
	next := 0
	var cur []byte
	open := false
	flush := func() error {
		if !open {
			return nil
		}
		open = false
		return fn(paths[next-1], cur)
	}
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("GetBlobs recv: %w", err)
		}
		if msg.GetOid() == "" && len(msg.GetData()) > 0 {
			if !open {
				return fmt.Errorf("GetBlobs: data before any path")
			}
			cur = append(cur, msg.GetData()...)
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		if next >= len(want) || string(msg.GetPath()) != want[next] {
			return fmt.Errorf("GetBlobs: got %q, want the answer for request %d", msg.GetPath(), next)
		}
		next++
		// An empty oid is a missing path. A directory or a submodule is not a file.
		if msg.GetOid() == "" || msg.GetIsSubmodule() || msg.GetType() != pb.ObjectType_BLOB {
			return fmt.Errorf("%s: %w", want[next-1], ErrTreeNotFound)
		}
		cur = append([]byte(nil), msg.GetData()...)
		open = true
	}
	if err := flush(); err != nil {
		return err
	}
	// Gitaly sends nothing for an entry it cannot classify. Never skip a path
	// in silence.
	if next < len(want) {
		return fmt.Errorf("%s: %w", want[next], ErrTreeNotFound)
	}
	return nil
}

// ListFilesUnder returns the blob paths under dir at ref, as paths from the
// repository root. A dir that is not in the tree is ErrTreeNotFound.
func (s *TreeService) ListFilesUnder(ctx context.Context, repoPath, ref, dir string) ([]string, error) {
	clean, ok := filePathOf(dir)
	if !ok {
		return nil, ErrTreeNotFound
	}
	stream, err := s.commitClient.GetTreeEntries(ctx, &pb.GetTreeEntriesRequest{
		Repository: s.repo(repoPath),
		Revision:   revisionOrHead(ref),
		Path:       []byte(clean),
		Recursive:  true,
	})
	if err != nil {
		return nil, fmt.Errorf("GetTreeEntries: %w", err)
	}
	var out []string
	seen := false
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("GetTreeEntries recv: %w", err)
		}
		for _, e := range resp.GetEntries() {
			seen = true
			if e.GetType() == pb.TreeEntry_BLOB {
				out = append(out, string(e.GetPath()))
			}
		}
	}
	// Git stores no empty directory, so no entries means dir is not there.
	if !seen {
		return nil, ErrTreeNotFound
	}
	return out, nil
}

// filePathOf returns the path to ask Gitaly for, using gogit's rules so both
// backends agree. A "." or ".." part, or a trailing "/", is not a file path.
// Empty parts are dropped, so "a//b" is "a/b". Gitaly matches the path
// exactly, so it gets the joined form.
func filePathOf(p string) (string, bool) {
	if strings.HasSuffix(p, "/") {
		return "", false
	}
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
	if len(parts) == 0 {
		return "", false
	}
	for _, part := range parts {
		if part == "." || part == ".." {
			return "", false
		}
	}
	return strings.Join(parts, "/"), true
}

func (s *TreeService) repo(repoPath string) *pb.Repository {
	return &pb.Repository{
		StorageName:  s.defaultStorageName,
		RelativePath: repoPath,
		GlRepository: repoPath,
	}
}

// GetTreeEntries returns the depth-1 contents of dir at ref.
// An empty ref reads the repository HEAD.
func (s *TreeService) GetTreeEntries(ctx context.Context, repoPath, ref, dir string) ([]*registryv1.FileEntry, error) {
	repo := &pb.Repository{
		StorageName:  s.defaultStorageName,
		RelativePath: repoPath,
		GlRepository: repoPath,
	}

	if dir == "" || dir == "/" {
		dir = "."
	}
	dir = path.Clean(dir)

	stream, err := s.commitClient.GetTreeEntries(ctx, &pb.GetTreeEntriesRequest{
		Repository: repo,
		Revision:   revisionOrHead(ref),
		Path:       []byte(dir),
		Recursive:  false,
	})
	if err != nil {
		return nil, err
	}

	var entries []*registryv1.FileEntry
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		for _, e := range resp.Entries {
			entry := &registryv1.FileEntry{
				Oid:  e.Oid,
				Mode: e.Mode,
				Path: string(e.Path),
			}
			entry.Name = path.Base(entry.Path)
			switch e.Type {
			case pb.TreeEntry_TREE:
				entry.Type = registryv1.FileEntryType_FILE_ENTRY_TYPE_DIR
			default:
				entry.Type = registryv1.FileEntryType_FILE_ENTRY_TYPE_FILE
			}
			entries = append(entries, entry)
		}
	}

	// Git cannot store an empty directory, so no entries under a named path
	// means the path is not in the tree. Reporting that as an empty listing
	// would make a typo look like an empty package.
	if len(entries) == 0 && dir != "." {
		return nil, ErrTreeNotFound
	}

	return entries, nil
}
