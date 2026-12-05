package bufupload

import (
	"context"
	"errors"
	"testing"

	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	"connectrpc.com/connect"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeUploadProvider struct {
	commits []*registryv1.Commit
	err     error
	// gotReq records what the adapter passed through, so a test can assert the
	// dependency ids were carried and not dropped.
	gotReq *registryv1.UploadRequest
}

func (f *fakeUploadProvider) Upload(_ context.Context, req *registryv1.UploadRequest) ([]*registryv1.Commit, error) {
	f.gotReq = req
	return f.commits, f.err
}

func newServer(h uploadProvider) *Server {
	return &Server{handler: h}
}

func uploadContent(owner, module string) *modulev1.UploadRequest_Content {
	return &modulev1.UploadRequest_Content{
		ModuleRef: &modulev1.ModuleRef{
			Value: &modulev1.ModuleRef_Name_{
				Name: &modulev1.ModuleRef_Name{
					Owner:  owner,
					Module: module,
				},
			},
		},
	}
}

func TestUpload_HandlerError(t *testing.T) {
	handlerErr := errors.New("permission denied")
	s := newServer(&fakeUploadProvider{err: handlerErr})
	req := connect.NewRequest(&modulev1.UploadRequest{
		Contents: []*modulev1.UploadRequest_Content{uploadContent("alice", "m")},
	})
	_, err := s.Upload(context.Background(), req)
	assert.ErrorIs(t, err, handlerErr)
}

func TestUpload_ConvertsResult(t *testing.T) {
	commits := []*registryv1.Commit{testCommit()}
	s := newServer(&fakeUploadProvider{commits: commits})
	req := connect.NewRequest(&modulev1.UploadRequest{
		Contents: []*modulev1.UploadRequest_Content{uploadContent("alice", "m")},
	})
	resp, err := s.Upload(context.Background(), req)
	require.NoError(t, err)
	assert.Len(t, resp.Msg.Commits, 1)
	requireValidResponse(t, resp.Msg)
}

func TestUpload_EmptyRequest(t *testing.T) {
	s := newServer(&fakeUploadProvider{commits: nil})
	req := connect.NewRequest(&modulev1.UploadRequest{})
	resp, err := s.Upload(context.Background(), req)
	require.NoError(t, err)
	assert.Empty(t, resp.Msg.Commits)
}

func TestUpload_PropagatesAnyError(t *testing.T) {
	handlerErr := errors.New("gitaly unavailable")
	s := newServer(&fakeUploadProvider{err: handlerErr})
	req := connect.NewRequest(&modulev1.UploadRequest{
		Contents: []*modulev1.UploadRequest_Content{uploadContent("alice", "m")},
	})
	_, err := s.Upload(context.Background(), req)
	assert.ErrorIs(t, err, handlerErr)
}

// dep_commit_ids is the whole reason a dependency graph exists. It used to be
// dropped between the buf request and the handler, so no edge was ever written.
func TestUpload_CarriesDepCommitIDs(t *testing.T) {
	f := &fakeUploadProvider{commits: []*registryv1.Commit{testCommit()}}
	s := newServer(f)
	req := connect.NewRequest(&modulev1.UploadRequest{
		Contents:     []*modulev1.UploadRequest_Content{uploadContent("alice", "repo")},
		DepCommitIds: []string{"28008101e08e475abb36b9c158318ac0"},
	})
	if _, err := s.Upload(context.Background(), req); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if f.gotReq == nil {
		t.Fatal("the handler was never called")
	}
	got := f.gotReq.GetDepCommitIds()
	if len(got) != 1 || got[0] != "28008101e08e475abb36b9c158318ac0" {
		t.Fatalf("dep_commit_ids = %v, want the one the client sent", got)
	}
}
