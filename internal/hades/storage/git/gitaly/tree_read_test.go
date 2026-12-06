package gitaly

import (
	"context"
	"errors"
	"io"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
)

// fakeEntry answers TreeEntry with fixed messages and counts the calls.
type fakeEntry struct {
	pb.CommitServiceClient
	msgs    []*pb.TreeEntryResponse
	repo    string
	path    string
	maxSize int64
	err     error
	calls   int
}

func (f *fakeEntry) TreeEntry(_ context.Context, in *pb.TreeEntryRequest, _ ...grpc.CallOption) (pb.CommitService_TreeEntryClient, error) {
	f.calls++
	f.repo = in.GetRepository().GetRelativePath()
	f.path = string(in.GetPath())
	f.maxSize = in.GetMaxSize()
	if f.err != nil {
		return nil, f.err
	}
	return &msgStream[pb.TreeEntryResponse]{msgs: f.msgs}, nil
}

// fakeBlobs answers GetBlobs with fixed messages and counts the calls.
type fakeBlobs struct {
	pb.BlobServiceClient
	answer func(paths []string) []*pb.GetBlobsResponse
	calls  int
	sizes  []int
}

func (f *fakeBlobs) GetBlobs(ctx context.Context, in *pb.GetBlobsRequest, _ ...grpc.CallOption) (pb.BlobService_GetBlobsClient, error) {
	f.calls++
	f.sizes = append(f.sizes, len(in.GetRevisionPaths()))
	var paths []string
	for _, rp := range in.GetRevisionPaths() {
		paths = append(paths, string(rp.GetPath()))
	}
	return &msgStream[pb.GetBlobsResponse]{msgs: f.answer(paths), ctx: ctx}, nil
}

// msgStream is a client stream that returns msgs, then EOF.
type msgStream[T any] struct {
	grpc.ClientStream
	msgs []*T
	ctx  context.Context
}

func (s *msgStream[T]) Recv() (*T, error) {
	if s.ctx != nil && s.ctx.Err() != nil {
		return nil, s.ctx.Err()
	}
	if len(s.msgs) == 0 {
		return nil, io.EOF
	}
	m := s.msgs[0]
	s.msgs = s.msgs[1:]
	return m, nil
}

func blob(p string, chunks ...string) []*pb.GetBlobsResponse {
	first := &pb.GetBlobsResponse{Path: []byte(p), Oid: "oid-" + p, Type: pb.ObjectType_BLOB}
	if len(chunks) > 0 {
		first.Data = []byte(chunks[0])
		chunks = chunks[1:]
	}
	out := []*pb.GetBlobsResponse{first}
	for _, c := range chunks {
		out = append(out, &pb.GetBlobsResponse{Data: []byte(c)})
	}
	return out
}

func TestGetFileContentTreeEntry(t *testing.T) {
	ctx := context.Background()

	t.Run("one call, whole blob, one-part repo path", func(t *testing.T) {
		f := &fakeEntry{msgs: []*pb.TreeEntryResponse{
			{Type: pb.TreeEntryResponse_BLOB, Size: 8, Data: []byte("modu")},
			{Data: []byte("le x")},
		}}
		s := &TreeService{commitClient: f}
		got, size, err := s.GetFileContent(ctx, "sdk-artifacts", "main", "a/go.mod", 0)
		require.NoError(t, err)
		assert.Equal(t, "module x", string(got))
		assert.Equal(t, int64(8), size)
		assert.Equal(t, 1, f.calls)
		assert.Equal(t, "sdk-artifacts", f.repo)
	})

	t.Run("empty file", func(t *testing.T) {
		f := &fakeEntry{msgs: []*pb.TreeEntryResponse{{Type: pb.TreeEntryResponse_BLOB}}}
		got, size, err := (&TreeService{commitClient: f}).GetFileContent(ctx, "o/m", "", "a", 0)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Zero(t, size)
	})

	for _, typ := range []pb.TreeEntryResponse_ObjectType{pb.TreeEntryResponse_TREE, pb.TreeEntryResponse_COMMIT, pb.TreeEntryResponse_TAG} {
		t.Run("not a file: "+typ.String(), func(t *testing.T) {
			f := &fakeEntry{msgs: []*pb.TreeEntryResponse{{Type: typ}}}
			_, _, err := (&TreeService{commitClient: f}).GetFileContent(ctx, "o/m", "main", "a/v1", 0)
			assert.ErrorIs(t, err, ErrTreeNotFound)
		})
	}

	for _, p := range []string{"go.mod/", "go.mod/.", "a/b/..", ".", "", "./a", "a/../b"} {
		t.Run("directory form is not found, as on gogit: "+p, func(t *testing.T) {
			f := &fakeEntry{msgs: []*pb.TreeEntryResponse{{Type: pb.TreeEntryResponse_BLOB}}}
			_, _, err := (&TreeService{commitClient: f}).GetFileContent(ctx, "o/m", "main", p, 0)
			assert.ErrorIs(t, err, ErrTreeNotFound)
			assert.Zero(t, f.calls)
			err = (&TreeService{blobClient: &fakeBlobs{}}).ReadFiles(ctx, "o/m", "main", []string{p}, func(string, []byte) error { return nil })
			assert.ErrorIs(t, err, ErrTreeNotFound)
		})
	}

	t.Run("no answer is not found", func(t *testing.T) {
		_, _, err := (&TreeService{commitClient: &fakeEntry{}}).GetFileContent(ctx, "o/m", "main", "a", 0)
		assert.ErrorIs(t, err, ErrTreeNotFound)
	})

	for in, want := range map[string]string{"a//b.proto": "a/b.proto", "/a/b.proto": "a/b.proto"} {
		t.Run("path is cleaned: "+in, func(t *testing.T) {
			f := &fakeEntry{msgs: []*pb.TreeEntryResponse{{Type: pb.TreeEntryResponse_BLOB}}}
			_, _, err := (&TreeService{commitClient: f}).GetFileContent(ctx, "o/m", "main", in, 0)
			require.NoError(t, err)
			assert.Equal(t, want, f.path)
		})
	}
}

func TestReadFiles(t *testing.T) {
	ctx := context.Background()
	collect := func(s *TreeService, paths []string) (map[string]string, []string, error) {
		got := map[string]string{}
		var order []string
		err := s.ReadFiles(ctx, "o/m", "abc", paths, func(p string, c []byte) error {
			got[p] = string(c)
			order = append(order, p)
			return nil
		})
		return got, order, err
	}

	t.Run("one call, in order, chunked and empty blobs", func(t *testing.T) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse {
			var m []*pb.GetBlobsResponse
			m = append(m, blob("a", "he", "llo")...)
			m = append(m, blob("b")...)
			m = append(m, blob("c/d", "x")...)
			return m
		}}
		got, order, err := collect(&TreeService{blobClient: f}, []string{"a", "b", "c//d"})
		require.NoError(t, err)
		assert.Equal(t, 1, f.calls)
		assert.Equal(t, []string{"a", "b", "c//d"}, order, "fn gets the path the caller asked for")
		assert.Equal(t, map[string]string{"a": "hello", "b": "", "c//d": "x"}, got)
	})

	t.Run("missing path in the middle", func(t *testing.T) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse {
			m := blob("a", "1")
			m = append(m, &pb.GetBlobsResponse{Path: []byte("b")})
			return append(m, blob("c", "3")...)
		}}
		got, _, err := collect(&TreeService{blobClient: f}, []string{"a", "b", "c"})
		assert.ErrorIs(t, err, ErrTreeNotFound)
		assert.Equal(t, map[string]string{"a": "1"}, got)
	})

	t.Run("submodule and directory are not found", func(t *testing.T) {
		for _, m := range []*pb.GetBlobsResponse{
			{Path: []byte("a"), Oid: "x", IsSubmodule: true, Type: pb.ObjectType_COMMIT},
			{Path: []byte("a"), Oid: "x", Type: pb.ObjectType_TREE},
		} {
			f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse { return []*pb.GetBlobsResponse{m} }}
			_, _, err := collect(&TreeService{blobClient: f}, []string{"a"})
			assert.ErrorIs(t, err, ErrTreeNotFound)
		}
	})

	t.Run("a path with no answer is not skipped", func(t *testing.T) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse { return blob("a", "1") }}
		_, _, err := collect(&TreeService{blobClient: f}, []string{"a", "b"})
		assert.ErrorIs(t, err, ErrTreeNotFound)
	})

	t.Run("an answer for the wrong path is an error", func(t *testing.T) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse { return blob("b", "1") }}
		_, _, err := collect(&TreeService{blobClient: f}, []string{"a"})
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrTreeNotFound)
	})

	t.Run("fn error stops the read", func(t *testing.T) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse {
			return append(blob("a", "1"), blob("b", "2")...)
		}}
		stop := errors.New("client went away")
		calls := 0
		err := (&TreeService{blobClient: f}).ReadFiles(ctx, "o/m", "abc", []string{"a", "b"}, func(string, []byte) error {
			calls++
			return stop
		})
		assert.ErrorIs(t, err, stop)
		assert.Equal(t, 1, calls)
	})

	t.Run("1200 paths are three requests", func(t *testing.T) {
		f := &fakeBlobs{answer: func(paths []string) []*pb.GetBlobsResponse {
			var m []*pb.GetBlobsResponse
			for _, p := range paths {
				m = append(m, blob(p, "x")...)
			}
			return m
		}}
		paths := make([]string, 1200)
		for i := range paths {
			paths[i] = "f/" + strconv.Itoa(i)
		}
		got, _, err := collect(&TreeService{blobClient: f}, paths)
		require.NoError(t, err)
		assert.Len(t, got, 1200)
		assert.Equal(t, []int{500, 500, 200}, f.sizes)
	})

	t.Run("an fn error is not read as not found", func(t *testing.T) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse { return blob("a", "1") }}
		g := &GitalyStorage{treeSvc: &TreeService{blobClient: f}}
		mine := status.Error(codes.InvalidArgument, "the caller's own")
		err := g.ReadFiles(ctx, "o/m", "abc", []string{"a"}, func(string, []byte) error { return mine })
		assert.ErrorIs(t, err, mine)
		assert.NotErrorIs(t, err, git.ErrNotFound)
	})

	t.Run("GitalyStorage maps not found", func(t *testing.T) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse {
			return []*pb.GetBlobsResponse{{Path: []byte("a")}}
		}}
		g := &GitalyStorage{treeSvc: &TreeService{blobClient: f}}
		err := g.ReadFiles(ctx, "o/m", "abc", []string{"a"}, func(string, []byte) error { return nil })
		assert.ErrorIs(t, err, git.ErrNotFound)
	})
}

// fakeRecursive answers GetTreeEntries with fixed entries and records the request.
type fakeRecursive struct {
	pb.CommitServiceClient
	entries []*pb.TreeEntry
	req     *pb.GetTreeEntriesRequest
}

func (f *fakeRecursive) GetTreeEntries(_ context.Context, in *pb.GetTreeEntriesRequest, _ ...grpc.CallOption) (pb.CommitService_GetTreeEntriesClient, error) {
	f.req = in
	return &msgStream[pb.GetTreeEntriesResponse]{msgs: []*pb.GetTreeEntriesResponse{{Entries: f.entries}}}, nil
}

func TestListFilesUnder(t *testing.T) {
	ctx := context.Background()
	f := &fakeRecursive{entries: []*pb.TreeEntry{
		{Path: []byte("p/go/sub"), Type: pb.TreeEntry_TREE},
		{Path: []byte("p/go/a.go"), Type: pb.TreeEntry_BLOB},
		{Path: []byte("p/go/sub/b.go"), Type: pb.TreeEntry_BLOB},
		{Path: []byte("p/go/mod"), Type: pb.TreeEntry_COMMIT},
	}}
	_, err := (&TreeService{commitClient: f}).ListFilesUnder(ctx, "sdk-artifacts", "abc", "p//go/")
	assert.ErrorIs(t, err, ErrTreeNotFound, "a trailing slash is not a path")
	got, err := (&TreeService{commitClient: f}).ListFilesUnder(ctx, "sdk-artifacts", "abc", "p//go")
	require.NoError(t, err)
	assert.Equal(t, []string{"p/go/a.go", "p/go/sub/b.go"}, got, "blobs only")
	assert.True(t, f.req.GetRecursive())
	assert.Equal(t, "p/go", string(f.req.GetPath()))

	_, err = (&TreeService{commitClient: &fakeRecursive{}}).ListFilesUnder(ctx, "o/m", "abc", "none")
	assert.ErrorIs(t, err, ErrTreeNotFound)
}

func TestGetFileMaxSize(t *testing.T) {
	ctx := context.Background()
	f := &fakeEntry{err: status.Error(codes.FailedPrecondition, "object size exceeds max_size")}
	g := &GitalyStorage{treeSvc: &TreeService{commitClient: f}}
	_, _, err := g.GetFile(ctx, "o/m", "main", "big", 16)
	assert.ErrorIs(t, err, git.ErrTooLarge)
	assert.Equal(t, int64(16), f.maxSize, "the limit is sent to Gitaly")

	// Without a limit, FailedPrecondition is not "too large".
	_, _, err = g.GetFile(ctx, "o/m", "main", "big", 0)
	assert.NotErrorIs(t, err, git.ErrTooLarge)
}
