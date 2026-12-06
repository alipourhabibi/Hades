package dto_test

import (
	"testing"

	v1alpha1 "buf.build/gen/go/bufbuild/buf/protocolbuffers/go/buf/alpha/registry/v1alpha1"
	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commitdep"
)

// The second commit of the envelope tests, with its own ids and module.
const (
	commitID2 = "5f1d7c1a-2b3c-4d5e-8f90-a1b2c3d4e5f6"
	moduleID2 = "6a2e8d2b-3c4d-4e5f-9a01-b2c3d4e5f6a7"
)

// twoCommits returns two commits in a known order. The second one carries a
// module name, so a ref by owner/name can find it.
func twoCommits() []*registryv1.Commit {
	a := fixtureCommit()
	b := fixtureCommit()
	b.Id = commitID2
	b.ModuleId = moduleID2
	b.Module = fixtureModule()
	b.Module.Name = "fx-other"
	return []*registryv1.Commit{a, b}
}

func fixtureUser() *identityv1.User {
	return &identityv1.User{
		Id:          ownerID,
		CreateTime:  timestamppb.Now(),
		UpdateTime:  timestamppb.Now(),
		Username:    ownerName,
		Email:       "",
		Password:    "",
		Type:        identityv1.UserType_USER_TYPE_USER,
		State:       identityv1.UserState_USER_STATE_ACTIVE,
		Description: "a person",
		Url:         "https://example.com/alice",
	}
}

func badCommit() *registryv1.Commit {
	c := fixtureCommit()
	c.Id = "not a uuid"
	return c
}

func content(c *registryv1.Commit) *registryv1.DownloadResponseContent {
	return &registryv1.DownloadResponseContent{Commit: c, Files: nil}
}

func byCommit(id string) dto.CommitRef {
	return dto.CommitRef{CommitID: id, ModuleID: "", ModuleName: ""}
}
func byModule(id string) dto.CommitRef {
	return dto.CommitRef{CommitID: "", ModuleID: id, ModuleName: ""}
}
func byName(n string) dto.CommitRef { return dto.CommitRef{CommitID: "", ModuleID: "", ModuleName: n} }

func TestEnvelopesSatisfyTheBufContractAndKeepOrder(t *testing.T) {
	commits := twoCommits()

	up, err := dto.ToUploadResponsePB(commits)
	require.NoError(t, err)
	require.NoError(t, protovalidate.Validate(up))
	require.Len(t, up.GetCommits(), 2)
	assert.Equal(t, "5f1d7c1a2b3c4d5e8f90a1b2c3d4e5f6", up.GetCommits()[1].GetId())

	mods := []*registryv1.Module{fixtureModule(), fixtureModule()}
	mods[1].Id = moduleID2
	gm, err := dto.ToGetModulesResponsePB(mods)
	require.NoError(t, err)
	require.NoError(t, protovalidate.Validate(gm))
	require.Len(t, gm.GetModules(), 2)
	assert.Equal(t, "6a2e8d2b3c4d4e5f9a01b2c3d4e5f6a7", gm.GetModules()[1].GetId())

	dl, err := dto.ToDownloadResponsePB([]*registryv1.DownloadResponseContent{
		content(commits[0]), content(commits[1]),
	})
	require.NoError(t, err)
	require.NoError(t, protovalidate.Validate(dl))
	require.Len(t, dl.GetContents(), 2)
	assert.Equal(t, "5f1d7c1a2b3c4d5e8f90a1b2c3d4e5f6", dl.GetContents()[1].GetCommit().GetId())

	gg, err := dto.ToGetGraphResponsePB(&dto.Graph{
		Commits: commits,
		Edges:   []commitdep.Edge{{CommitID: commitID, DepCommitID: commitID2}},
	})
	require.NoError(t, err)
	require.NoError(t, protovalidate.Validate(gg))
	assert.Len(t, gg.GetGraph().GetCommits(), 2)
	assert.Len(t, gg.GetGraph().GetEdges(), 1)

	org := fixtureUser()
	org.Id = moduleID2
	org.Type = identityv1.UserType_USER_TYPE_ORGANIZATION
	ow, err := dto.ToGetOwnersResponsePB([]*identityv1.User{fixtureUser(), org})
	require.NoError(t, err)
	require.NoError(t, protovalidate.Validate(ow))
	require.Len(t, ow.GetOwners(), 2)
	assert.NotNil(t, ow.GetOwners()[0].GetUser())
	assert.NotNil(t, ow.GetOwners()[1].GetOrganization())
}

// A child that fails to convert fails the whole reply with the child's error.
func TestEnvelopesReturnTheChildError(t *testing.T) {
	want := connect.CodeInternal

	_, err := dto.ToUploadResponsePB([]*registryv1.Commit{fixtureCommit(), badCommit()})
	assert.Equal(t, want, connect.CodeOf(err), "upload")

	mod := fixtureModule()
	mod.Id = "not a uuid"
	_, err = dto.ToGetModulesResponsePB([]*registryv1.Module{mod})
	assert.Error(t, err, "modules")

	_, err = dto.ToDownloadResponsePB([]*registryv1.DownloadResponseContent{content(badCommit())})
	assert.Equal(t, want, connect.CodeOf(err), "download")

	_, err = dto.ToGetGraphResponsePB(&dto.Graph{Commits: []*registryv1.Commit{badCommit()}, Edges: nil})
	assert.Equal(t, want, connect.CodeOf(err), "graph")

	u := fixtureUser()
	u.Id = "not a uuid"
	_, err = dto.ToGetOwnersResponsePB([]*identityv1.User{u})
	assert.Equal(t, want, connect.CodeOf(err), "owners")

	_, err = dto.ToGetCommitsResponsePB([]dto.CommitRef{byCommit("not a uuid")}, []*registryv1.Commit{badCommit()})
	assert.Equal(t, want, connect.CodeOf(err), "commits")
}

// buf reads GetCommits by position, so mixed ref kinds must come back in the
// order they were asked for, whatever order storage found them in.
func TestToGetCommitsResponsePBKeepsRequestOrder(t *testing.T) {
	commits := twoCommits()
	refs := []dto.CommitRef{
		byName(ownerName + "/fx-other"),              // commits[1]
		byCommit("28008101e08e475abb36b9c158318ac0"), // commits[0], dashless
		byModule(moduleID2),                          // commits[1], hyphenated
		byCommit(commitID),                           // commits[0], hyphenated
	}

	got, err := dto.ToGetCommitsResponsePB(refs, commits)
	require.NoError(t, err)
	require.NoError(t, protovalidate.Validate(got))

	var ids []string
	for _, c := range got.GetCommits() {
		ids = append(ids, c.GetId())
	}
	assert.Equal(t, []string{
		"5f1d7c1a2b3c4d5e8f90a1b2c3d4e5f6",
		"28008101e08e475abb36b9c158318ac0",
		"5f1d7c1a2b3c4d5e8f90a1b2c3d4e5f6",
		"28008101e08e475abb36b9c158318ac0",
	}, ids)
}

func TestToGetCommitsResponsePBNamesTheMissingRef(t *testing.T) {
	refs := []dto.CommitRef{byCommit(commitID), byName("alice/nope")}
	_, err := dto.ToGetCommitsResponsePB(refs, twoCommits())
	require.Error(t, err)
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
	assert.Contains(t, err.Error(), "resource_refs[1]")
}

func TestToAuthnGetCurrentUserResponsePBSetsEveryField(t *testing.T) {
	in := fixtureUser()
	got := dto.ToAuthnGetCurrentUserResponsePB(in).GetUser()

	want := v1alpha1.User_builder{
		Id:                 ownerID, // hyphenated on purpose, see the function
		CreateTime:         in.GetCreateTime(),
		UpdateTime:         in.GetUpdateTime(),
		Username:           ownerName,
		Deactivated:        false,
		Description:        "a person",
		Url:                "https://example.com/alice",
		VerificationStatus: v1alpha1.VerificationStatus_VERIFICATION_STATUS_UNSPECIFIED,
		UserType:           v1alpha1.UserType_USER_TYPE_PERSONAL,
	}.Build()
	assert.True(t, proto.Equal(want, got), "got %v", got)

	in.State = identityv1.UserState_USER_STATE_DEACTIVATED
	assert.True(t, dto.ToAuthnGetCurrentUserResponsePB(in).GetUser().GetDeactivated())
}

// whoami and GetOwners must describe a user the same way.
func TestToGetCurrentUserResponsePBMatchesTheOwnerUser(t *testing.T) {
	in := fixtureUser()

	got, err := dto.ToGetCurrentUserResponsePB(in)
	require.NoError(t, err)
	require.NoError(t, protovalidate.Validate(got))
	assert.Equal(t, "e802afb4435855c0fe9eadb4813df619", got.GetUser().GetId())

	owner, err := dto.ToBufOwnerPB(in)
	require.NoError(t, err)
	assert.True(t, proto.Equal(owner.GetUser(), got.GetUser()))

	in.Id = "not a uuid"
	_, err = dto.ToGetCurrentUserResponsePB(in)
	assert.Equal(t, connect.CodeInternal, connect.CodeOf(err))
}
