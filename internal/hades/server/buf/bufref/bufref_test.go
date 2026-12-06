package bufref

import (
	"context"
	"errors"
	"strings"
	"testing"

	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	"connectrpc.com/connect"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commit"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/resource"
	"github.com/alipourhabibi/Hades/utils/connerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	modID      = "694cf3ec-0b86-438c-aa93-ffe619831e31"
	otherModID = "11111111-0b86-438c-aa93-ffe619831e31"
	commitV1   = "28008101-e08e-475a-bb36-b9c158318ac0"
	commitElse = "38008101-e08e-475a-bb36-b9c158318ac0"
)

type fakeTypes map[string]resource.ResourceType

func (f fakeTypes) ResolveType(_ context.Context, id string) (resource.ResourceType, error) {
	if rt, ok := f[id]; ok {
		return rt, nil
	}
	return "", resource.ErrNotFound
}

// fakeCommits answers by id in either form, like both storage backends do.
type fakeCommits struct {
	byID  map[string]*registryv1.Commit
	err   error
	calls int
}

func (f *fakeCommits) GetCommitById(_ context.Context, id string) (*registryv1.Commit, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	for k, c := range f.byID {
		if strings.ReplaceAll(k, "-", "") == strings.ReplaceAll(id, "-", "") {
			return c, nil
		}
	}
	return nil, commit.ErrNotFound
}

type fakeModules struct {
	mods []*registryv1.Module
	err  error
}

func (f fakeModules) GetModulesByRefs(context.Context, ...*registryv1.ModuleRef) ([]*registryv1.Module, error) {
	return f.mods, f.err
}

type fakeAuthz struct{ err error }

func (f fakeAuthz) CheckReadAccess(context.Context, *identityv1.User, []*registryv1.Module) error {
	return f.err
}

func name(child string, isLabel bool) *modulev1.ResourceRef {
	n := &modulev1.ResourceRef_Name{Owner: "alice", Module: "m"}
	switch {
	case child == "":
	case isLabel:
		n.Child = &modulev1.ResourceRef_Name_LabelName{LabelName: child}
	default:
		n.Child = &modulev1.ResourceRef_Name_Ref{Ref: child}
	}
	return &modulev1.ResourceRef{Value: &modulev1.ResourceRef_Name_{Name: n}}
}

func TestResolve(t *testing.T) {
	mod := &registryv1.Module{Id: modID, Name: "m", OwnerName: "alice", DefaultLabelName: "main", DefaultBranch: "main"}
	head := &registryv1.ModuleRef{Owner: "alice", Module: "m"}
	commits := map[string]*registryv1.Commit{
		commitV1:   {Id: commitV1, ModuleId: modID},
		commitElse: {Id: commitElse, ModuleId: otherModID},
	}
	dashless := strings.ReplaceAll(commitV1, "-", "")

	tests := []struct {
		name     string
		ref      *modulev1.ResourceRef
		mods     []*registryv1.Module
		authzErr error
		want     Target
		code     connect.Code
	}{
		{name: "no child is the head", ref: name("", false), want: Target{Module: head}},
		{name: "dashed commit id", ref: name(commitV1, false), want: Target{CommitID: commitV1}},
		{name: "dashless commit id", ref: name(dashless, false), want: Target{CommitID: commitV1}},
		{name: "default label as ref", ref: name("main", false), want: Target{Module: head}},
		{name: "default label as label_name", ref: name("main", true), want: Target{Module: head}},
		{name: "unknown label", ref: name("v1", false), code: connect.CodeNotFound},
		{name: "commit of another module", ref: name(commitElse, false), code: connect.CodeNotFound},
		{name: "unknown commit id", ref: name("99999999-e08e-475a-bb36-b9c158318ac0", false), code: connect.CodeNotFound},
		{name: "label_name is never a commit", ref: name(commitV1, true), code: connect.CodeNotFound},
		{name: "uuid with braces is a label", ref: name("{"+commitV1+"}", false), code: connect.CodeNotFound},
		{
			name: "empty default_label_name falls back to the branch",
			ref:  name("trunk", false),
			mods: []*registryv1.Module{{Id: modID, Name: "m", OwnerName: "alice", DefaultBranch: "trunk"}},
			want: Target{Module: head},
		},
		{
			name: "a label that looks like an id but is no commit",
			ref:  name("99999999e08e475abb36b9c158318ac0", false),
			mods: []*registryv1.Module{{Id: modID, DefaultLabelName: "99999999e08e475abb36b9c158318ac0"}},
			want: Target{Module: head},
		},
		{
			name: "an id-shaped label that is a commit of another module",
			ref:  name(commitElse, false),
			mods: []*registryv1.Module{{Id: modID, DefaultLabelName: commitElse}},
			want: Target{Module: head},
		},
		{name: "no read access", ref: name(commitV1, false), authzErr: connerr.NotFound("not found"), code: connect.CodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mods := tt.mods
			if mods == nil {
				mods = []*registryv1.Module{mod}
			}
			r := New(nil, &fakeCommits{byID: commits}, fakeModules{mods: mods}, fakeAuthz{err: tt.authzErr})
			got, err := r.Resolve(context.Background(), tt.ref)
			if tt.code != 0 {
				require.Error(t, err)
				assert.Equal(t, tt.code, connect.CodeOf(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want.CommitID, got.CommitID)
			assert.Equal(t, tt.want.Module.GetOwner(), got.Module.GetOwner())
			assert.Equal(t, tt.want.Module.GetModule(), got.Module.GetModule())
		})
	}
}

// A caller who may not read the module learns nothing about its commits:
// no commit lookup runs, and the error is the one the head gives.
func TestResolveChecksAccessBeforeTheCommitLookup(t *testing.T) {
	commits := &fakeCommits{byID: map[string]*registryv1.Commit{commitV1: {Id: commitV1, ModuleId: modID}}}
	denied := connerr.NotFound("not found")
	r := New(nil, commits, fakeModules{mods: []*registryv1.Module{{Id: modID}}}, fakeAuthz{err: denied})

	_, errReal := r.Resolve(context.Background(), name(commitV1, false))
	_, errFake := r.Resolve(context.Background(), name("99999999-e08e-475a-bb36-b9c158318ac0", false))
	assert.Equal(t, 0, commits.calls)
	assert.Equal(t, errReal.Error(), errFake.Error())
}

// The same message for a missing commit and a missing label.
func TestResolveNotFoundTextIsTheSame(t *testing.T) {
	mod := &registryv1.Module{Id: modID, DefaultLabelName: "main"}
	commits := &fakeCommits{byID: map[string]*registryv1.Commit{commitElse: {Id: commitElse, ModuleId: otherModID}}}
	r := New(nil, commits, fakeModules{mods: []*registryv1.Module{mod}}, fakeAuthz{})

	_, errOther := r.Resolve(context.Background(), name(commitElse, false))
	_, errMissing := r.Resolve(context.Background(), name("99999999-e08e-475a-bb36-b9c158318ac0", false))
	assert.Contains(t, errOther.Error(), "no commit or label")
	assert.Contains(t, errMissing.Error(), "no commit or label")
}

func TestResolveStorageErrors(t *testing.T) {
	mod := &registryv1.Module{Id: modID, DefaultLabelName: "main"}

	r := New(nil, &fakeCommits{err: errors.New("db down")}, fakeModules{mods: []*registryv1.Module{mod}}, fakeAuthz{})
	_, err := r.Resolve(context.Background(), name(commitV1, false))
	assert.Equal(t, connect.CodeInternal, connect.CodeOf(err))

	r = New(nil, nil, fakeModules{err: connerr.NotFound("module not found")}, fakeAuthz{})
	_, err = r.Resolve(context.Background(), name("main", false))
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}

// Without a read check a ref would leak a private module's commits, so a
// resolver built without one refuses instead.
func TestResolveWithoutAuthzFailsClosed(t *testing.T) {
	commits := &fakeCommits{byID: map[string]*registryv1.Commit{commitV1: {Id: commitV1, ModuleId: modID}}}
	r := New(nil, commits, fakeModules{mods: []*registryv1.Module{{Id: modID}}}, nil)
	_, err := r.Resolve(context.Background(), name(commitV1, false))
	assert.Equal(t, connect.CodeInternal, connect.CodeOf(err))
	assert.Equal(t, 0, commits.calls)
}

func TestResolveID(t *testing.T) {
	r := New(fakeTypes{commitV1: resource.ResourceTypeCommit, modID: resource.ResourceTypeModule, "l": resource.ResourceTypeLabel}, nil, nil, nil)

	got, err := r.Resolve(context.Background(), &modulev1.ResourceRef{Value: &modulev1.ResourceRef_Id{Id: commitV1}})
	require.NoError(t, err)
	assert.Equal(t, commitV1, got.CommitID)

	got, err = r.Resolve(context.Background(), &modulev1.ResourceRef{Value: &modulev1.ResourceRef_Id{Id: modID}})
	require.NoError(t, err)
	assert.Equal(t, modID, got.Module.GetId())

	_, err = r.Resolve(context.Background(), &modulev1.ResourceRef{Value: &modulev1.ResourceRef_Id{Id: "l"}})
	assert.Equal(t, connect.CodeUnimplemented, connect.CodeOf(err))

	_, err = r.Resolve(context.Background(), &modulev1.ResourceRef{Value: &modulev1.ResourceRef_Id{Id: "nope"}})
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}
