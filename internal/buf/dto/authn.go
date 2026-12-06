package dto

import (
	v1alpha1 "buf.build/gen/go/bufbuild/buf/protocolbuffers/go/buf/alpha/registry/v1alpha1"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
)

// ToAuthnGetCurrentUserResponsePB builds the buf.alpha AuthnService reply,
// which `buf registry login` reads.
//
// The id stays hyphenated. buf.alpha sets no format on it, and buf reads only
// the username from this reply. So trimming it would change the wire for no
// client. Nothing here can fail, so there is no error.
func ToAuthnGetCurrentUserResponsePB(in *identityv1.User) *v1alpha1.GetCurrentUserResponse {
	user := v1alpha1.User_builder{
		Id:          in.GetId(),
		CreateTime:  in.GetCreateTime(),
		UpdateTime:  in.GetUpdateTime(),
		Username:    in.GetUsername(),
		Deactivated: in.GetState() == identityv1.UserState_USER_STATE_DEACTIVATED,
		Description: in.GetDescription(),
		Url:         in.GetUrl(),
		// buf.alpha has no "unverified" member, and OFFICIAL would be false.
		VerificationStatus: v1alpha1.VerificationStatus_VERIFICATION_STATUS_UNSPECIFIED,
		// Hades has no machine or system accounts.
		UserType: v1alpha1.UserType_USER_TYPE_PERSONAL,
	}.Build()
	return v1alpha1.GetCurrentUserResponse_builder{User: user}.Build()
}
