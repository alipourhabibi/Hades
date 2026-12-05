package bufmodules

import (
	"testing"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"

	"google.golang.org/protobuf/types/known/timestamppb"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
)

// Fixtures that could actually exist.
//
// These used to be Id: "c1" with an empty Digest. Nothing rejected that,
// because nothing checked the adapter's output against buf's schema, and a
// commit with a two-character id and no digest is not a commit buf will accept.
// Tests built on impossible data cannot catch a wire-format defect, which is
// why E2E-036 survived a green suite.
const (
	testModuleID = "694cf3ec-0b86-538c-ea93-ffe619831e31"
	testOwnerID  = "e802afb4-4358-55c0-fe9e-adb4813df619"
)

func testModule() *registryv1.Module {
	return &registryv1.Module{
		Id:               testModuleID,
		OwnerId:          testOwnerID,
		CreateTime:       timestamppb.Now(),
		UpdateTime:       timestamppb.Now(),
		Name:             "alice/repo",
		Visibility:       registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC,
		State:            registryv1.ModuleState_MODULE_STATE_ACTIVE,
		DefaultLabelName: "main",
	}
}

// requireValidResponse checks the handler's own output against buf's schema.
//
// The request interceptor validates what a client sends. Nothing validated what
// the server sends back, so the adapters emitted ids the same server rejected.
// This is the assertion that would have caught E2E-036 on day one.
func requireValidResponse(t *testing.T, msg proto.Message) {
	t.Helper()
	if err := protovalidate.Validate(msg); err != nil {
		t.Fatalf("response does not satisfy buf's own rules: %v", err)
	}
}
