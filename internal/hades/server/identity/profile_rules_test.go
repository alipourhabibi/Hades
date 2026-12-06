package identity_test

import (
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/proto"

	authv1 "github.com/alipourhabibi/Hades/api/gen/api/auth/v1"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
)

// A user or org description and url are sent to buf as an owner. buf allows a
// description of at most 350 characters and a url that is an absolute URI, so
// the request rules refuse anything else. An empty url clears the value.
func TestProfileRequestRulesMatchBufOwnerRules(t *testing.T) {
	long := strings.Repeat("é", 351)
	fits := strings.Repeat("é", 350)

	type profile struct{ description, url string }
	build := map[string]func(p profile) proto.Message{
		"UpdateUser": func(p profile) proto.Message {
			return &identityv1.UpdateUserRequest{Description: p.description, Url: p.url}
		},
		"CreateOrg": func(p profile) proto.Message {
			return &identityv1.CreateOrgRequest{Name: "acme", Description: p.description, Url: p.url}
		},
		"UpdateOrg": func(p profile) proto.Message {
			return &identityv1.UpdateOrgRequest{OrgName: "acme", Description: p.description, Url: p.url}
		},
	}
	for name, b := range build {
		assert.NoError(t, protovalidate.Validate(b(profile{fits, "https://example.com/a"})), name)
		assert.NoError(t, protovalidate.Validate(b(profile{"", ""})), name+": empty clears")
		assert.Error(t, protovalidate.Validate(b(profile{long, ""})), name+": 351 characters")
		assert.Error(t, protovalidate.Validate(b(profile{"", "not a url"})), name+": not a url")
		assert.Error(t, protovalidate.Validate(b(profile{"", "/relative"})), name+": relative url")
	}

	register := &authv1.RegisterRequest{Username: "alice", Password: "Corr3ctHorse!", Email: "a@example.com", Description: fits}
	assert.NoError(t, protovalidate.Validate(register))
	register.Description = long
	assert.Error(t, protovalidate.Validate(register))

	signin := &authv1.SigninRequest{Username: "alice", Password: "Corr3ctHorse!", Email: "a@example.com", Description: long}
	assert.Error(t, protovalidate.Validate(signin))
}
