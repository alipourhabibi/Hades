package dto

import (
	ownerv1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/owner/v1"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	"github.com/alipourhabibi/Hades/internal/buf/bufid"
	"github.com/alipourhabibi/Hades/utils/connerr"
)

// ToBufOwnerPB maps a Hades account to buf's Owner oneof.
//
// An organisation is a user row with type ORGANIZATION, so the branch is on the
// type and not on which table the row came from. See the comment on
// identity.v1.User: organisations are modelled as user records "so that module
// ownership and RBAC can use a single identity namespace".
//
// The two UserType enums are unrelated and must never be cast across. buf's is
// STANDARD, BOT, SYSTEM. Ours is ORGANIZATION, USER. A Hades organisation is
// not a buf User with a different type, it is a buf Organization, which is the
// other arm of the oneof.
func ToBufOwnerPB(in *identityv1.User) (*ownerv1.Owner, error) {
	if in.GetType() == identityv1.UserType_USER_TYPE_ORGANIZATION {
		id, err := bufid.TrimRequired(in.GetId())
		if err != nil {
			return nil, connerr.InternalCause("owner id is not a uuid: "+in.GetId(), err)
		}
		return &ownerv1.Owner{
			Value: &ownerv1.Owner_Organization{
				Organization: &ownerv1.Organization{
					Id:          id,
					CreateTime:  in.GetCreateTime(),
					UpdateTime:  in.GetUpdateTime(),
					Name:        in.GetUsername(),
					Description: in.GetDescription(),
					Url:         in.GetUrl(),
					// Required and defined_only, so it cannot be left at zero.
					// Hades has no verification concept, so every organisation
					// is unverified rather than falsely official.
					VerificationStatus: ownerv1.OrganizationVerificationStatus_ORGANIZATION_VERIFICATION_STATUS_UNVERIFIED,
					// Hades has no organisation-level visibility. The zero value
					// is a defined member of this enum and the field is not
					// required, so leaving it unspecified is honest.
					Visibility: ownerv1.OrganizationVisibility_ORGANIZATION_VISIBILITY_UNSPECIFIED,
				},
			},
		}, nil
	}

	user, err := toBufUserPB(in)
	if err != nil {
		return nil, err
	}
	return &ownerv1.Owner{Value: &ownerv1.Owner_User{User: user}}, nil
}

// ToGetOwnersResponsePB builds the GetOwners reply, in the order given.
// buf reads the owners by position.
func ToGetOwnersResponsePB(in []*identityv1.User) (*ownerv1.GetOwnersResponse, error) {
	owners := make([]*ownerv1.Owner, 0, len(in))
	for _, u := range in {
		o, err := ToBufOwnerPB(u)
		if err != nil {
			return nil, err
		}
		owners = append(owners, o)
	}
	return &ownerv1.GetOwnersResponse{Owners: owners}, nil
}

// ToGetCurrentUserResponsePB builds the UserService.GetCurrentUser reply,
// which `buf registry whoami` reads. It uses the same mapping as GetOwners,
// so the two never disagree about a user.
func ToGetCurrentUserResponsePB(in *identityv1.User) (*ownerv1.GetCurrentUserResponse, error) {
	user, err := toBufUserPB(in)
	if err != nil {
		return nil, err
	}
	return &ownerv1.GetCurrentUserResponse{User: user}, nil
}

// toBufUserPB maps a Hades account to buf's User.
func toBufUserPB(in *identityv1.User) (*ownerv1.User, error) {
	id, err := bufid.TrimRequired(in.GetId())
	if err != nil {
		return nil, connerr.InternalCause("owner id is not a uuid: "+in.GetId(), err)
	}
	return &ownerv1.User{
		Id:          id,
		CreateTime:  in.GetCreateTime(),
		UpdateTime:  in.GetUpdateTime(),
		Name:        in.GetUsername(),
		Description: in.GetDescription(),
		Url:         in.GetUrl(),
		// Every human account here is a person. Hades has no bot or
		// system accounts, so there is nothing to map onto the other
		// two members.
		Type:               ownerv1.UserType_USER_TYPE_STANDARD,
		State:              toBufUserState(in.GetState()),
		VerificationStatus: ownerv1.UserVerificationStatus_USER_VERIFICATION_STATUS_UNVERIFIED,
		// Instance admins are opa.superAdmins in the config, which this
		// mapping cannot see. MEMBER would call an admin a regular
		// member. The field is not required, so unspecified is honest.
		UserInstanceRole: ownerv1.UserInstanceRole_USER_INSTANCE_ROLE_UNSPECIFIED,
	}, nil
}

// toBufUserState maps our lifecycle state onto buf's.
//
// Mapped by meaning, not by number. The two enums happen to agree on ACTIVE and
// on the zero value, and disagree on the third member: ours is DEACTIVATED and
// buf's is INACTIVE. A numeric cast works today and breaks the first time
// either side adds a member.
func toBufUserState(in identityv1.UserState) ownerv1.UserState {
	switch in {
	case identityv1.UserState_USER_STATE_ACTIVE:
		return ownerv1.UserState_USER_STATE_ACTIVE
	case identityv1.UserState_USER_STATE_DEACTIVATED:
		return ownerv1.UserState_USER_STATE_INACTIVE
	default:
		// buf marks the field required and defined_only, so an unspecified
		// state cannot go on the wire. An account we hold with no state is
		// one nobody has deactivated.
		return ownerv1.UserState_USER_STATE_ACTIVE
	}
}
