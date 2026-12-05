package dto_test

import (
	"strings"
	"testing"

	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
)

// Hyphenated on the way in, because that is what storage returns.
const (
	commitID   = "28008101-e08e-475a-bb36-b9c158318ac0"
	moduleID   = "694cf3ec-0b86-538c-ea93-ffe619831e31"
	ownerID    = "e802afb4-4358-55c0-fe9e-adb4813df619"
	authorID   = "d4aafec2-0a61-74d1-5518-835e7d7f6b22"
	moduleName = "fx-base"
	ownerName  = "alice"
)

// b5Digest is 64 raw bytes, which is what registryv1.Digest.Value holds by the
// time it reaches a DTO: the column is hex text and every storage scanner
// decodes it. A shorter value is rejected with "expected 64 bytes".
var b5Digest = []byte(strings.Repeat("a", 64))

func fixtureCommit() *registryv1.Commit {
	return &registryv1.Commit{
		Id:               commitID,
		OwnerId:          ownerID,
		ModuleId:         moduleID,
		CreatedByUserId:  authorID,
		CreateTime:       timestamppb.Now(),
		UpdateTime:       timestamppb.Now(),
		CommitHash:       "abc123",
		SourceControlUrl: "",
		// Not carried on the buf wire. They are join results the native API
		// fills in, and buf's Commit has no field for either.
		Owner:  nil,
		Module: nil,
		Digest: &registryv1.Digest{
			Type:  registryv1.DigestType_DIGEST_TYPE_B5,
			Value: b5Digest,
		},
	}
}

func fixtureModule() *registryv1.Module {
	return &registryv1.Module{
		Id:               moduleID,
		OwnerId:          ownerID,
		Name:             moduleName,
		OwnerName:        ownerName,
		CreateTime:       timestamppb.Now(),
		UpdateTime:       timestamppb.Now(),
		Visibility:       registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC,
		State:            registryv1.ModuleState_MODULE_STATE_ACTIVE,
		DefaultLabelName: "main",
		Description:      "a fixture",
		DefaultBranch:    "main",
		Url:              "",
		LintPreset:       registryv1.LintPreset_LINT_PRESET_DEFAULT,
		BreakingEnabled:  true,
	}
}

// The contract is buf's own, so buf's own validator is the oracle throughout
// this file. A hand-written per-field expectation can be incomplete in the same
// way the conversion was; protovalidate.Validate cannot.
func TestToCommitPBSatisfiesTheBufContract(t *testing.T) {
	got, err := dto.ToCommitPB(fixtureCommit())
	if err != nil {
		t.Fatalf("ToCommitPB: %v", err)
	}
	if err := protovalidate.Validate(got); err != nil {
		t.Fatalf("response does not satisfy buf's own rules: %v", err)
	}
}

// Named individually as well as covered by the validator, because this is the
// exact set that E2E-036 got wrong: Id was converted and the other three were
// not.
func TestToCommitPBTrimsEveryID(t *testing.T) {
	got, err := dto.ToCommitPB(fixtureCommit())
	if err != nil {
		t.Fatalf("ToCommitPB: %v", err)
	}
	for _, f := range []struct{ name, value string }{
		{"id", got.GetId()},
		{"owner_id", got.GetOwnerId()},
		{"module_id", got.GetModuleId()},
		{"created_by_user_id", got.GetCreatedByUserId()},
	} {
		if strings.Contains(f.value, "-") {
			t.Errorf("%s is hyphenated: %q", f.name, f.value)
		}
		if len(f.value) != 32 {
			t.Errorf("%s is %d characters, want 32: %q", f.name, len(f.value), f.value)
		}
	}
}

func TestToCommitPBAllowsAnAbsentAuthor(t *testing.T) {
	in := fixtureCommit()
	in.CreatedByUserId = ""
	got, err := dto.ToCommitPB(in)
	if err != nil {
		t.Fatalf("ToCommitPB: %v", err)
	}
	if got.GetCreatedByUserId() != "" {
		t.Fatalf("created_by_user_id = %q, want empty", got.GetCreatedByUserId())
	}
	if err := protovalidate.Validate(got); err != nil {
		t.Fatalf("an absent author should still validate: %v", err)
	}
}

// The old code did uuid.Parse and dropped the error, so this produced a commit
// whose id was 32 zeroes. That is a valid trimmed UUID, so nothing downstream
// noticed.
func TestToCommitPBRejectsAnUnparseableID(t *testing.T) {
	in := fixtureCommit()
	in.Id = "not a uuid"
	got, err := dto.ToCommitPB(in)
	if err == nil {
		t.Fatalf("want an error, got commit with id %q", got.GetId())
	}
}

// A commit with no digest cannot be represented: buf marks Commit.digest
// required and rejects an empty value with "expected 64 bytes, got 0". The
// initial commit CreateModuleByName seeds is exactly this.
// NotFound specifically, not Internal. buf turns that code into a clean "not
// found" through maybeNewNotFoundError; Internal surfaces as a server fault for
// a module that simply has nothing pushed to it.
func TestToCommitPBRejectsACommitWithNoDigest(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*registryv1.Commit)
	}{
		{"no digest at all", func(c *registryv1.Commit) { c.Digest = nil }},
		{"empty digest value", func(c *registryv1.Commit) { c.Digest.Value = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fixtureCommit()
			tc.mut(in)
			_, err := dto.ToCommitPB(in)
			if err == nil {
				t.Fatal("want an error for a commit with no digest")
			}
			if connect.CodeOf(err) != connect.CodeNotFound {
				t.Fatalf("code = %v, want NotFound", connect.CodeOf(err))
			}
		})
	}
}

func TestToBufModulePBSatisfiesTheBufContract(t *testing.T) {
	got, err := dto.ToBufModulePB(fixtureModule())
	if err != nil {
		t.Fatalf("ToBufModulePB: %v", err)
	}
	if err := protovalidate.Validate(got); err != nil {
		t.Fatalf("response does not satisfy buf's own rules: %v", err)
	}
	if got.GetName() != "fx-base" {
		t.Errorf("name = %q, want the module alone", got.GetName())
	}
	if strings.Contains(got.GetId(), "-") || strings.Contains(got.GetOwnerId(), "-") {
		t.Errorf("ids are hyphenated: id=%q owner_id=%q", got.GetId(), got.GetOwnerId())
	}
}

// The whole defect in one test: take the id out of a response and put it back
// into a request. Before the fix the server rejected its own output.
func TestAModuleIDSurvivesItsOwnRoundTrip(t *testing.T) {
	got, err := dto.ToBufModulePB(fixtureModule())
	if err != nil {
		t.Fatalf("ToBufModulePB: %v", err)
	}
	req := &modulev1.GetModulesRequest{
		ModuleRefs: []*modulev1.ModuleRef{
			{Value: &modulev1.ModuleRef_Id{Id: got.GetId()}},
		},
	}
	if err := protovalidate.Validate(req); err != nil {
		t.Fatalf("the id from a response is not accepted in a request: %v", err)
	}
}

func TestToContentPBSatisfiesTheBufContract(t *testing.T) {
	got, err := dto.ToContentPB(&registryv1.DownloadResponseContent{
		Commit: fixtureCommit(),
		Files: []*registryv1.File{
			{Path: "fxbase/v1/widget.proto", Content: []byte("syntax = \"proto3\";\n")},
		},
	})
	if err != nil {
		t.Fatalf("ToContentPB: %v", err)
	}
	if err := protovalidate.Validate(got); err != nil {
		t.Fatalf("response does not satisfy buf's own rules: %v", err)
	}
}

func TestFromUploadContentPBCarriesTheSourceControlURL(t *testing.T) {
	got := dto.FromUploadContentPB(&modulev1.UploadRequest_Content{
		ModuleRef: &modulev1.ModuleRef{
			Value: &modulev1.ModuleRef_Name_{
				Name: &modulev1.ModuleRef_Name{Owner: "alice", Module: "fx-base"},
			},
		},
		SourceControlUrl: "https://example.com/alice/fx-base/commit/abc",
		Files:            nil,
		ScopedLabelRefs:  nil,
	})
	if got.GetSourceControlUrl() == "" {
		t.Fatal("source_control_url was dropped")
	}
	if got.GetModuleRef().GetOwner() != "alice" || got.GetModuleRef().GetModule() != "fx-base" {
		t.Fatalf("module ref = %+v", got.GetModuleRef())
	}
}
