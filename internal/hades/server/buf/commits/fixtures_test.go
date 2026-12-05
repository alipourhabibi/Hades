package bufcommits

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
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
	testCommitID = "28008101-e08e-475a-bb36-b9c158318ac0"
	testModuleID = "694cf3ec-0b86-538c-ea93-ffe619831e31"
	testOwnerID  = "e802afb4-4358-55c0-fe9e-adb4813df619"
)

// testDigest is a b5 digest: 64 raw bytes, which is the shape
// registryv1.Digest.Value carries once storage has decoded the column.
func testDigest() *registryv1.Digest {
	return &registryv1.Digest{
		Type:  registryv1.DigestType_DIGEST_TYPE_B5,
		Value: []byte(strings.Repeat("a", 64)),
	}
}

func testCommit() *registryv1.Commit {
	return &registryv1.Commit{
		Id:              testCommitID,
		CommitHash:      "abc123",
		CreateTime:      timestamppb.Now(),
		OwnerId:         testOwnerID,
		ModuleId:        testModuleID,
		CreatedByUserId: testOwnerID,
		Digest:          testDigest(),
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

// commitFor builds a commit belonging to a named module, for the ordering
// tests. The ids are short labels expanded to real uuids so they stay readable
// in a failure message.
func commitFor(commitID, moduleID, owner, module string) *registryv1.Commit {
	c := testCommit()
	c.Id = uuidFor(commitID)
	c.ModuleId = uuidFor(moduleID)
	c.Module = &registryv1.Module{Name: module, OwnerName: owner}
	return c
}

// uuidFor turns a label into a stable uuid, so a test can say "c-alpha".
func uuidFor(label string) string {
	sum := sha256.Sum256([]byte(label))
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func trimmed(label string) string {
	return strings.ReplaceAll(uuidFor(label), "-", "")
}
