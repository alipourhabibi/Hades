package bufcommits

import (
	"context"
	"errors"
	"testing"

	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	"connectrpc.com/connect"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/server/buf/bufref"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/resource"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCommitsProvider implements commitsProvider for tests.
type fakeCommitsProvider struct {
	commits []*registryv1.Commit
	err     error
}

func (f *fakeCommitsProvider) GetCommits(_ context.Context, _ []string, _ []*registryv1.ModuleRef) ([]*registryv1.Commit, error) {
	return f.commits, f.err
}

type fakeResourceResolver struct {
	rt  resource.ResourceType
	err error
	// byID answers per id, for a request that mixes commit ids and module ids.
	byID map[string]resource.ResourceType
}

func (f *fakeResourceResolver) ResolveType(_ context.Context, id string) (resource.ResourceType, error) {
	if f.byID != nil {
		if rt, ok := f.byID[id]; ok {
			return rt, nil
		}
	}
	return f.rt, f.err
}

func newServer(h commitsProvider) *Server {
	return newServerWithResolver(h, &fakeResourceResolver{rt: resource.ResourceTypeCommit})
}

// newServerWithResolver needs no storage for name refs without a ref; those
// cases are covered in the bufref package.
func newServerWithResolver(h commitsProvider, r bufref.TypeResolver) *Server {
	return &Server{handler: h, refs: bufref.New(r, nil, nil, nil)}
}

// nameRef builds a ResourceRef with owner/module and no label/ref (valid for GetCommits).
func nameRef(owner, module string) *modulev1.ResourceRef {
	return &modulev1.ResourceRef{
		Value: &modulev1.ResourceRef_Name_{
			Name: &modulev1.ResourceRef_Name{
				Owner:  owner,
				Module: module,
			},
		},
	}
}

// labelRef builds a ResourceRef with a label name.
func labelRef(owner, module, label string) *modulev1.ResourceRef {
	return &modulev1.ResourceRef{
		Value: &modulev1.ResourceRef_Name_{
			Name: &modulev1.ResourceRef_Name{
				Owner:  owner,
				Module: module,
				Child:  &modulev1.ResourceRef_Name_LabelName{LabelName: label},
			},
		},
	}
}

func idRef(id string) *modulev1.ResourceRef {
	return &modulev1.ResourceRef{
		Value: &modulev1.ResourceRef_Id{Id: id},
	}
}

// The default label means the head, so it is matched back by module name.
func TestGetCommits_DefaultLabelRefGivesTheHead(t *testing.T) {
	head := commitFor("c-m", "m-m", "alice", "m")
	mod := &registryv1.Module{Id: uuidFor("m-m"), Name: "m", OwnerName: "alice", DefaultLabelName: "main"}
	s := &Server{
		handler: &fakeCommitsProvider{commits: []*registryv1.Commit{head}},
		refs:    bufref.New(nil, nil, fakeModules{mod}, allowAll{}),
	}
	req := connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{labelRef("alice", "m", "main")},
	})
	resp, err := s.GetCommits(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, resp.Msg.Commits, 1)
	assert.Equal(t, trimmed("c-m"), resp.Msg.Commits[0].GetId())
	requireValidResponse(t, resp.Msg)
}

type allowAll struct{}

func (allowAll) CheckReadAccess(context.Context, *identityv1.User, []*registryv1.Module) error {
	return nil
}

type fakeModules []*registryv1.Module

func (f fakeModules) GetModulesByRefs(context.Context, ...*registryv1.ModuleRef) ([]*registryv1.Module, error) {
	return f, nil
}

func TestGetCommits_HandlerError(t *testing.T) {
	handlerErr := errors.New("not found")
	s := newServer(&fakeCommitsProvider{err: handlerErr})
	req := connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{nameRef("alice", "m")},
	})
	_, err := s.GetCommits(context.Background(), req)
	assert.ErrorIs(t, err, handlerErr)
}

func TestGetCommits_ConvertsResult(t *testing.T) {
	// The commit has to belong to the module the ref names. The response is
	// matched to the request now, so a fixture that answers a different module
	// is a fixture that could not happen.
	commits := []*registryv1.Commit{commitFor("c-m", "m-m", "alice", "m")}
	s := newServer(&fakeCommitsProvider{commits: commits})
	req := connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{nameRef("alice", "m")},
	})
	resp, err := s.GetCommits(context.Background(), req)
	require.NoError(t, err)
	assert.Len(t, resp.Msg.Commits, 1)
	requireValidResponse(t, resp.Msg)
}

func TestGetCommits_EmptyRequest(t *testing.T) {
	s := newServer(&fakeCommitsProvider{commits: nil})
	req := connect.NewRequest(&modulev1.GetCommitsRequest{})
	resp, err := s.GetCommits(context.Background(), req)
	require.NoError(t, err)
	assert.Empty(t, resp.Msg.Commits)
}

func TestGetCommits_CommitIDRef(t *testing.T) {
	// The returned commit must be the one the id asked for.
	commits := []*registryv1.Commit{commitFor("c-m", "m-m", "alice", "m")}
	s := newServerWithResolver(
		&fakeCommitsProvider{commits: commits},
		&fakeResourceResolver{rt: resource.ResourceTypeCommit},
	)
	req := connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{idRef(uuidFor("c-m"))},
	})
	resp, err := s.GetCommits(context.Background(), req)
	require.NoError(t, err)
	assert.Len(t, resp.Msg.Commits, 1)
}

func TestGetCommits_IDRefLabelType(t *testing.T) {
	s := newServerWithResolver(
		&fakeCommitsProvider{},
		&fakeResourceResolver{rt: resource.ResourceTypeLabel},
	)
	req := connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{idRef("some-label-uuid")},
	})
	_, err := s.GetCommits(context.Background(), req)
	var ce *connect.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, connect.CodeUnimplemented, ce.Code())
}

// --- request order ---------------------------------------------------------

// buf checks that it got as many commits as it asked for and then reads them by
// position, so the response has to line up with the request. The adapter used
// to bucket id refs before name refs, which silently paired a commit with the
// wrong ref whenever a request mixed the two.
func TestGetCommits_KeepsRequestOrderAcrossRefKinds(t *testing.T) {
	// alpha and gamma are named; beta is asked for by commit id.
	alpha := commitFor("c-alpha", "m-alpha", "alice", "alpha")
	beta := commitFor("c-beta", "m-beta", "alice", "beta")
	gamma := commitFor("c-gamma", "m-gamma", "alice", "gamma")

	s := newServerWithResolver(
		// Returned in an order that is deliberately not the request order.
		&fakeCommitsProvider{commits: []*registryv1.Commit{beta, alpha, gamma}},
		&fakeResourceResolver{byID: map[string]resource.ResourceType{
			uuidFor("c-beta"): resource.ResourceTypeCommit,
		}},
	)

	resp, err := s.GetCommits(context.Background(), connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{
			nameRef("alice", "alpha"),
			idRef(uuidFor("c-beta")),
			nameRef("alice", "gamma"),
		},
	}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.GetCommits(), 3, "one commit per ref")

	got := []string{
		resp.Msg.GetCommits()[0].GetId(),
		resp.Msg.GetCommits()[1].GetId(),
		resp.Msg.GetCommits()[2].GetId(),
	}
	assert.Equal(t, []string{trimmed("c-alpha"), trimmed("c-beta"), trimmed("c-gamma")}, got,
		"the response must be in request order, not bucketed by ref kind")
}

// A short response is worse than an error: buf reads by position, so a missing
// commit shifts every later ref onto the wrong module.
func TestGetCommits_UnresolvableRefIsAnErrorNotAShortList(t *testing.T) {
	alpha := commitFor("c-alpha", "m-alpha", "alice", "alpha")
	s := newServer(&fakeCommitsProvider{commits: []*registryv1.Commit{alpha}})

	_, err := s.GetCommits(context.Background(), connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{
			nameRef("alice", "alpha"),
			nameRef("alice", "missing"),
		},
	}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}

func TestGetCommits_DuplicateRefsEachGetACommit(t *testing.T) {
	alpha := commitFor("c-alpha", "m-alpha", "alice", "alpha")
	s := newServer(&fakeCommitsProvider{commits: []*registryv1.Commit{alpha}})

	resp, err := s.GetCommits(context.Background(), connect.NewRequest(&modulev1.GetCommitsRequest{
		ResourceRefs: []*modulev1.ResourceRef{
			nameRef("alice", "alpha"),
			nameRef("alice", "alpha"),
		},
	}))
	require.NoError(t, err)
	assert.Len(t, resp.Msg.GetCommits(), 2, "a ref asked for twice is answered twice")
}
