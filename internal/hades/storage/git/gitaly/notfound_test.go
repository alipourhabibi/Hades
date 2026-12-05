package gitaly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	pb "gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
)

func TestIsTreeNotFound(t *testing.T) {
	// Gitaly answers a missing path with InvalidArgument. gogit says not found.
	assert.True(t, isTreeNotFound(status.Error(codes.InvalidArgument, "invalid revision or path")))
	assert.True(t, isTreeNotFound(fmt.Errorf("GetFileContent: %w", status.Error(codes.InvalidArgument, "x"))))
	assert.True(t, isTreeNotFound(fmt.Errorf("wrapped: %w", status.Error(codes.NotFound, "x"))))
	assert.True(t, isTreeNotFound(ErrTreeNotFound))

	assert.False(t, isTreeNotFound(status.Error(codes.Unavailable, "gitaly is down")))
	assert.False(t, isTreeNotFound(status.Error(codes.Internal, "boom")))
	assert.False(t, isTreeNotFound(nil))

	// Other calls keep the narrow check.
	assert.False(t, isNotFound(status.Error(codes.InvalidArgument, "x")))
}

// fakeCommits answers FindCommits with a fixed list or error.
type fakeCommits struct {
	pb.CommitServiceClient
	ids   []string
	err   error
	calls int
}

func (f *fakeCommits) FindCommits(context.Context, *pb.FindCommitsRequest, ...grpc.CallOption) (pb.CommitService_FindCommitsClient, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	var cs []*pb.GitCommit
	for _, id := range f.ids {
		cs = append(cs, &pb.GitCommit{Id: id})
	}
	return &fakeStream{msgs: []*pb.FindCommitsResponse{{Commits: cs}}}, nil
}

type fakeStream struct {
	grpc.ClientStream
	msgs []*pb.FindCommitsResponse
}

func (s *fakeStream) Recv() (*pb.FindCommitsResponse, error) {
	if len(s.msgs) == 0 {
		return nil, io.EOF
	}
	m := s.msgs[0]
	s.msgs = s.msgs[1:]
	return m, nil
}

func TestListBlobsError(t *testing.T) {
	internal := status.Error(codes.Internal, "invalid object name")
	ctx := context.Background()

	tests := []struct {
		name      string
		err       error
		commits   *fakeCommits
		want      error
		wantCalls int
	}{
		{"NotFound needs no lookup", status.Error(codes.NotFound, "x"), &fakeCommits{}, git.ErrNotFound, 0},
		{"revision with no commits", internal, &fakeCommits{}, git.ErrNotFound, 1},
		{"revision lookup says not found", internal, &fakeCommits{err: status.Error(codes.NotFound, "x")}, git.ErrNotFound, 1},
		{"revision exists, real error", internal, &fakeCommits{ids: []string{"abc"}}, internal, 1},
		{"lookup fails, keep the first error", internal, &fakeCommits{err: status.Error(codes.Unavailable, "down")}, internal, 1},
		{"wrapped stream error", fmt.Errorf("error receiving blob: %w", internal), &fakeCommits{}, git.ErrNotFound, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &GitalyStorage{commitSvc: &CommitService{client: tt.commits}}
			got := g.listBlobsError(ctx, "o/m", "abc", tt.err)
			assert.True(t, errors.Is(got, tt.want), "got %v, want %v", got, tt.want)
			assert.Equal(t, tt.wantCalls, tt.commits.calls)
			// Gitaly's own message stays in the error, for the logs.
			assert.Contains(t, got.Error(), tt.err.Error())
		})
	}

	t.Run("cancelled request does no lookup", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		f := &fakeCommits{}
		g := &GitalyStorage{commitSvc: &CommitService{client: f}}
		got := g.listBlobsError(cctx, "o/m", "abc", internal)
		assert.Equal(t, internal, got)
		assert.Equal(t, 0, f.calls)
	})
}

// fakeTree answers GetTreeEntries with fixed entries and records the repo.
type fakeTree struct {
	pb.CommitServiceClient
	entries []*pb.TreeEntry
	repo    string
}

func (f *fakeTree) GetTreeEntries(_ context.Context, in *pb.GetTreeEntriesRequest, _ ...grpc.CallOption) (pb.CommitService_GetTreeEntriesClient, error) {
	f.repo = in.GetRepository().GetRelativePath()
	return &fakeTreeStream{msgs: []*pb.GetTreeEntriesResponse{{Entries: f.entries}}}, nil
}

type fakeTreeStream struct {
	grpc.ClientStream
	msgs []*pb.GetTreeEntriesResponse
}

func (s *fakeTreeStream) Recv() (*pb.GetTreeEntriesResponse, error) {
	if len(s.msgs) == 0 {
		return nil, io.EOF
	}
	m := s.msgs[0]
	s.msgs = s.msgs[1:]
	return m, nil
}

// fakeBlob returns data for one oid.
type fakeBlob struct {
	pb.BlobServiceClient
	oid  string
	data []byte
	sent bool
}

func (f *fakeBlob) GetBlob(_ context.Context, in *pb.GetBlobRequest, _ ...grpc.CallOption) (pb.BlobService_GetBlobClient, error) {
	if in.GetOid() != f.oid {
		return nil, status.Error(codes.NotFound, "no such blob")
	}
	return f, nil
}

func (f *fakeBlob) Recv() (*pb.GetBlobResponse, error) {
	if f.sent {
		return nil, io.EOF
	}
	f.sent = true
	return &pb.GetBlobResponse{Data: f.data, Size: int64(len(f.data))}, nil
}

func (f *fakeBlob) Header() (metadata.MD, error) { return nil, nil }
func (f *fakeBlob) Trailer() metadata.MD         { return nil }
func (f *fakeBlob) CloseSend() error             { return nil }
func (f *fakeBlob) Context() context.Context     { return context.Background() }
func (f *fakeBlob) SendMsg(any) error            { return nil }
func (f *fakeBlob) RecvMsg(any) error            { return nil }

func TestGetFileContent(t *testing.T) {
	ctx := context.Background()

	t.Run("one-part repo path is used as it is", func(t *testing.T) {
		tree := &fakeTree{entries: []*pb.TreeEntry{{Path: []byte("a/go.mod"), Type: pb.TreeEntry_BLOB, Oid: "b1"}}}
		s := &TreeService{commitClient: tree, blobClient: &fakeBlob{oid: "b1", data: []byte("module x")}}
		got, _, err := s.GetFileContent(ctx, "sdk-artifacts", "main", "a/go.mod")
		assert.NoError(t, err)
		assert.Equal(t, "module x", string(got))
		assert.Equal(t, "sdk-artifacts", tree.repo)
	})

	t.Run("only a directory is not found", func(t *testing.T) {
		tree := &fakeTree{entries: []*pb.TreeEntry{{Path: []byte("a/v1"), Type: pb.TreeEntry_TREE, Oid: "t1"}}}
		s := &TreeService{commitClient: tree, blobClient: &fakeBlob{}}
		_, _, err := s.GetFileContent(ctx, "o/m", "main", "a/v1")
		assert.ErrorIs(t, err, ErrTreeNotFound)
	})
}

// fakeTreeErr fails every tree call with err.
type fakeTreeErr struct {
	pb.CommitServiceClient
	err error
}

func (f *fakeTreeErr) GetTreeEntries(context.Context, *pb.GetTreeEntriesRequest, ...grpc.CallOption) (pb.CommitService_GetTreeEntriesClient, error) {
	return nil, f.err
}

// GetFile and GetTreeEntries must use the tree mapping. A missing path came
// back as Internal on gitaly.
func TestTreeCallsMapInvalidArgument(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"missing path", status.Error(codes.InvalidArgument, "invalid revision or path"), true},
		{"gitaly down", status.Error(codes.Unavailable, "down"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := &GitalyStorage{treeSvc: &TreeService{commitClient: &fakeTreeErr{err: tt.err}}}
			_, _, err := g.GetFile(ctx, "o/m", "main", "a/b.proto")
			assert.Equal(t, tt.want, errors.Is(err, git.ErrNotFound), "GetFile: %v", err)
			_, err = g.GetTreeEntries(ctx, "o/m", "main", "a")
			assert.Equal(t, tt.want, errors.Is(err, git.ErrNotFound), "GetTreeEntries: %v", err)
		})
	}
}
