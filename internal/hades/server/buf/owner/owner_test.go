package bufowner

import (
	"context"
	"database/sql"
	"testing"

	ownerv1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/owner/v1"
	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/utils/log"
)

const (
	userID = "e802afb4-4358-55c0-fe9e-adb4813df619"
	orgID  = "694cf3ec-0b86-538c-ea93-ffe619831e31"
)

type fakeUsers struct {
	byID   map[string]*identityv1.User
	byName map[string]*identityv1.User
}

func (f *fakeUsers) GetByID(_ context.Context, id string) (*identityv1.User, error) {
	if u, ok := f.byID[id]; ok {
		return u, nil
	}
	// The real storage returns the driver's no-rows error on both backends and
	// lets connerr.FromDB translate it. The fake has to do the same or the test
	// would not exercise that translation.
	return nil, sql.ErrNoRows
}

func (f *fakeUsers) GetByUsername(_ context.Context, name string) (*identityv1.User, error) {
	if u, ok := f.byName[name]; ok {
		return u, nil
	}
	return nil, sql.ErrNoRows
}

func newServerWith(users ownerLookup) *Server {
	logger, _ := log.NewWithConfig(config.Logger{Level: "error", Output: "stdout"})
	return &Server{users: users, logger: logger}
}

func account(id, name string, t identityv1.UserType) *identityv1.User {
	return &identityv1.User{
		Id:         id,
		Username:   name,
		Type:       t,
		State:      identityv1.UserState_USER_STATE_ACTIVE,
		CreateTime: timestamppb.Now(),
		UpdateTime: timestamppb.Now(),
	}
}

func fixture() *fakeUsers {
	human := account(userID, "alice", identityv1.UserType_USER_TYPE_USER)
	org := account(orgID, "acme", identityv1.UserType_USER_TYPE_ORGANIZATION)
	return &fakeUsers{
		byID:   map[string]*identityv1.User{userID: human, orgID: org},
		byName: map[string]*identityv1.User{"alice": human, "acme": org},
	}
}

func idRef(id string) *ownerv1.OwnerRef {
	return &ownerv1.OwnerRef{Value: &ownerv1.OwnerRef_Id{Id: id}}
}

func TestGetOwners_UserIDResolvesToAUser(t *testing.T) {
	s := newServerWith(fixture())
	resp, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{idRef(userID)},
	}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.GetOwners(), 1)
	require.NotNil(t, resp.Msg.GetOwners()[0].GetUser(), "a human account is the user arm")
	assert.Equal(t, "alice", resp.Msg.GetOwners()[0].GetUser().GetName())
	require.NoError(t, protovalidate.Validate(resp.Msg))
}

// An organisation is a user row with a different type, and it maps to the other
// arm of the oneof. Casting between the two UserType enums would put it in the
// wrong one: buf's is STANDARD/BOT/SYSTEM and ours is ORGANIZATION/USER.
func TestGetOwners_OrganizationIDResolvesToAnOrganization(t *testing.T) {
	s := newServerWith(fixture())
	resp, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{idRef(orgID)},
	}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.GetOwners(), 1)
	require.NotNil(t, resp.Msg.GetOwners()[0].GetOrganization(), "an org account is the organization arm")
	assert.Nil(t, resp.Msg.GetOwners()[0].GetUser())
	assert.Equal(t, "acme", resp.Msg.GetOwners()[0].GetOrganization().GetName())
	require.NoError(t, protovalidate.Validate(resp.Msg))
}

func TestGetOwners_NameRefResolves(t *testing.T) {
	s := newServerWith(fixture())
	resp, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{{Value: &ownerv1.OwnerRef_Name{Name: "acme"}}},
	}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.GetOwners(), 1)
	assert.Equal(t, "acme", resp.Msg.GetOwners()[0].GetOrganization().GetName())
}

// buf checks that it got as many owners as it asked for and then reads them by
// position, so order is part of the contract and not a detail.
func TestGetOwners_KeepsRequestOrder(t *testing.T) {
	s := newServerWith(fixture())
	resp, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{idRef(orgID), idRef(userID)},
	}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.GetOwners(), 2)
	assert.Equal(t, "acme", resp.Msg.GetOwners()[0].GetOrganization().GetName())
	assert.Equal(t, "alice", resp.Msg.GetOwners()[1].GetUser().GetName())
}

func TestGetOwners_UnknownOwnerIsNotFound(t *testing.T) {
	s := newServerWith(fixture())
	_, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{idRef("00000000-0000-0000-0000-000000000000")},
	}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}

// buf sends ids trimmed. Storage normalises, so the adapter passes them
// through, but the response has to come back trimmed as well.
func TestGetOwners_ReturnsTrimmedIDs(t *testing.T) {
	f := fixture()
	trimmed := "e802afb4435855c0fe9eadb4813df619"
	f.byID[trimmed] = f.byID[userID]

	s := newServerWith(f)
	resp, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{idRef(trimmed)},
	}))
	require.NoError(t, err)
	assert.Equal(t, trimmed, resp.Msg.GetOwners()[0].GetUser().GetId())
	require.NoError(t, protovalidate.Validate(resp.Msg))
}

// The three required enum fields cannot be left at zero. Leaving
// verification_status unset is the easy mistake, and buf rejects it.
func TestGetOwners_RequiredEnumsAreNeverUnspecified(t *testing.T) {
	s := newServerWith(fixture())
	resp, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{idRef(userID), idRef(orgID)},
	}))
	require.NoError(t, err)

	u := resp.Msg.GetOwners()[0].GetUser()
	assert.NotEqual(t, ownerv1.UserType_USER_TYPE_UNSPECIFIED, u.GetType())
	assert.NotEqual(t, ownerv1.UserState_USER_STATE_UNSPECIFIED, u.GetState())
	assert.NotEqual(t, ownerv1.UserVerificationStatus_USER_VERIFICATION_STATUS_UNSPECIFIED, u.GetVerificationStatus())

	o := resp.Msg.GetOwners()[1].GetOrganization()
	assert.NotEqual(t,
		ownerv1.OrganizationVerificationStatus_ORGANIZATION_VERIFICATION_STATUS_UNSPECIFIED,
		o.GetVerificationStatus())
}

func TestGetOwners_EmptyRefIsInvalidArgument(t *testing.T) {
	s := newServerWith(fixture())
	_, err := s.GetOwners(context.Background(), connect.NewRequest(&ownerv1.GetOwnersRequest{
		OwnerRefs: []*ownerv1.OwnerRef{{}},
	}))
	require.Error(t, err)
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}
