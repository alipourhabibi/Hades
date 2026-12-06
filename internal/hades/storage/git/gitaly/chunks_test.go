package gitaly

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
)

// repeatPath is blob() with the path on every chunk, the way Gitaly's
// ListBlobs sends it.
func repeatPath(p string, chunks ...string) []*pb.GetBlobsResponse {
	m := blob(p, chunks...)
	for _, r := range m[1:] {
		r.Path = []byte(p)
	}
	return m
}

func TestReadFilesIgnoresRepeatedPaths(t *testing.T) {
	ctx := context.Background()
	read := func(answer []*pb.GetBlobsResponse, paths []string) ([]string, [][]byte, error) {
		f := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse { return answer }}
		var got []string
		var data [][]byte
		err := (&TreeService{blobClient: f}).ReadFiles(ctx, "o/m", "abc", paths, func(p string, c []byte) error {
			got = append(got, p)
			data = append(data, c)
			return nil
		})
		return got, data, err
	}

	t.Run("path on every chunk", func(t *testing.T) {
		var m []*pb.GetBlobsResponse
		m = append(m, repeatPath("a", "he", "ll", "o")...)
		m = append(m, blob("e")...)
		m = append(m, repeatPath("b", "wor", "ld")...)
		got, data, err := read(m, []string{"a", "e", "b"})
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "e", "b"}, got)
		assert.Equal(t, []string{"hello", "", "world"}, []string{string(data[0]), string(data[1]), string(data[2])})
	})

	t.Run("same path twice in a row", func(t *testing.T) {
		var m []*pb.GetBlobsResponse
		m = append(m, repeatPath("a", "x", "y")...)
		m = append(m, repeatPath("a", "x", "y")...)
		got, data, err := read(m, []string{"a", "a"})
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "a"}, got)
		assert.Equal(t, "xy", string(data[0]))
		assert.Equal(t, "xy", string(data[1]))
	})

	t.Run("each file gets its own slice", func(t *testing.T) {
		var m []*pb.GetBlobsResponse
		m = append(m, blob("a", "11", "22")...)
		m = append(m, blob("b", "33", "44")...)
		_, data, err := read(m, []string{"a", "b"})
		require.NoError(t, err)
		assert.Equal(t, "1122", string(data[0]), "reading b must not change a")
		assert.Equal(t, "3344", string(data[1]))
	})

	t.Run("missing path right after an open blob", func(t *testing.T) {
		var m []*pb.GetBlobsResponse
		m = append(m, repeatPath("a", "x", "y")...)
		m = append(m, &pb.GetBlobsResponse{Path: []byte("gone")})
		got, _, err := read(m, []string{"a", "gone"})
		assert.ErrorIs(t, err, ErrTreeNotFound)
		assert.Equal(t, []string{"a"}, got)
	})
}

// fakeCommitList answers ListFiles and FindCommits.
type fakeCommitList struct {
	pb.CommitServiceClient
	paths   []string
	listErr error
	commits []string
	calls   int
}

func (f *fakeCommitList) ListFiles(context.Context, *pb.ListFilesRequest, ...grpc.CallOption) (pb.CommitService_ListFilesClient, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var ps [][]byte
	for _, p := range f.paths {
		ps = append(ps, []byte(p))
	}
	return &msgStream[pb.ListFilesResponse]{msgs: []*pb.ListFilesResponse{{Paths: ps}}}, nil
}

func (f *fakeCommitList) FindCommits(context.Context, *pb.FindCommitsRequest, ...grpc.CallOption) (pb.CommitService_FindCommitsClient, error) {
	f.calls++
	var cs []*pb.GitCommit
	for _, id := range f.commits {
		cs = append(cs, &pb.GitCommit{Id: id})
	}
	return &msgStream[pb.FindCommitsResponse]{msgs: []*pb.FindCommitsResponse{{Commits: cs}}}, nil
}

func TestCommitPaths(t *testing.T) {
	ctx := context.Background()
	storage := func(f *fakeCommitList, b *fakeBlobs) *GitalyStorage {
		return &GitalyStorage{commitSvc: &CommitService{client: f}, treeSvc: &TreeService{blobClient: b}}
	}
	noBlobs := &fakeBlobs{answer: func([]string) []*pb.GetBlobsResponse { return nil }}

	t.Run("empty tree is an empty list", func(t *testing.T) {
		f := &fakeCommitList{commits: []string{"abc"}}
		got, err := storage(f, noBlobs).ListBlobs(ctx, "o/m", "abc")
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Equal(t, 0, noBlobs.calls)
	})

	t.Run("no paths and no commit is not found", func(t *testing.T) {
		f := &fakeCommitList{}
		_, err := storage(f, noBlobs).ListBlobs(ctx, "o/m", "abc")
		assert.ErrorIs(t, err, git.ErrNotFound)
		err = storage(f, noBlobs).StreamBlobsToDir(ctx, "o/m", "abc", t.TempDir())
		assert.ErrorIs(t, err, git.ErrNotFound)
	})

	t.Run("empty hash is not found with no call", func(t *testing.T) {
		f := &fakeCommitList{listErr: status.Error(codes.Internal, "must not be called")}
		_, err := storage(f, noBlobs).ListBlobs(ctx, "o/m", "")
		assert.ErrorIs(t, err, git.ErrNotFound)
		assert.Equal(t, 0, f.calls)
	})

	t.Run("list error goes through listBlobsError", func(t *testing.T) {
		f := &fakeCommitList{listErr: status.Error(codes.NotFound, "no repo")}
		_, err := storage(f, noBlobs).ListBlobs(ctx, "o/m", "abc")
		assert.ErrorIs(t, err, git.ErrNotFound)
	})

	t.Run("bad path is refused before any read", func(t *testing.T) {
		f := &fakeCommitList{paths: []string{"ok.proto", "../escape"}}
		_, err := storage(f, noBlobs).ListBlobs(ctx, "o/m", "abc")
		require.Error(t, err)
		assert.NotErrorIs(t, err, git.ErrNotFound)
		assert.Equal(t, 0, noBlobs.calls)

		dir := t.TempDir()
		err = storage(f, noBlobs).StreamBlobsToDir(ctx, "o/m", "abc", dir)
		require.Error(t, err)
		assert.Equal(t, 0, noBlobs.calls)
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries, "nothing is written")
	})
}

// fakeDiff answers FindCommit with no parent and CommitDiff with msgs.
type fakeDiff struct {
	pb.CommitServiceClient
	pb.DiffServiceClient
	msgs []*pb.CommitDiffResponse
}

func (f *fakeDiff) FindCommit(context.Context, *pb.FindCommitRequest, ...grpc.CallOption) (*pb.FindCommitResponse, error) {
	return &pb.FindCommitResponse{Commit: &pb.GitCommit{Id: "abc"}}, nil
}

func (f *fakeDiff) CommitDiff(context.Context, *pb.CommitDiffRequest, ...grpc.CallOption) (pb.DiffService_CommitDiffClient, error) {
	return &msgStream[pb.CommitDiffResponse]{msgs: f.msgs}, nil
}

func TestCommitDiffEndsOnlyAtEndOfPatch(t *testing.T) {
	chunk := func(path, data string, end bool) *pb.CommitDiffResponse {
		return &pb.CommitDiffResponse{FromPath: []byte(path), ToPath: []byte(path), OldMode: 0o100644, NewMode: 0o100644,
			RawPatchData: []byte(data), EndOfPatch: end}
	}
	f := &fakeDiff{msgs: []*pb.CommitDiffResponse{
		chunk("a.proto", "+one\n", false),
		chunk("a.proto", "+two\n", false),
		chunk("a.proto", "-three\n", true),
		chunk("b.proto", "+four\n", true),
	}}
	s := &DiffService{diffClient: f, commitClient: f}
	got, err := s.GetCommitDiff(context.Background(), "o/m", "abc")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "a.proto", got[0].ToPath)
	assert.Equal(t, "+one\n+two\n-three\n", got[0].Patch)
	assert.Equal(t, int32(2), got[0].Additions)
	assert.Equal(t, int32(1), got[0].Deletions)
	assert.Equal(t, "b.proto", got[1].ToPath)
	assert.Equal(t, "+four\n", got[1].Patch)
}
