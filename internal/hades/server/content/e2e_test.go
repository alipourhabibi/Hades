package content_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"buf.build/go/protovalidate"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/buf/dto"
	authorizationengine "github.com/alipourhabibi/Hades/internal/hades/authorization"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	authorizationsvc "github.com/alipourhabibi/Hades/internal/hades/server/authorization"
	"github.com/alipourhabibi/Hades/internal/hades/server/content"
	"github.com/alipourhabibi/Hades/internal/hades/server/module"
	notificationdb "github.com/alipourhabibi/Hades/internal/hades/storage/db/notification"
	gitstorage "github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/alipourhabibi/Hades/internal/hades/testsupport"
	"github.com/alipourhabibi/Hades/internal/proto/breaking"
	"github.com/alipourhabibi/Hades/internal/proto/lint"
)

// End-to-end tests for the push path: a real database, a real git repository,
// a real OPA engine deciding permissions, and the production handlers wired
// together the way the server wires them.
//
// Nothing is stubbed. The permission answers come from the policy the server
// ships, the commits are real git commits, and the rows are read back through
// the same storage the API reads.

type stack struct {
	env    *testsupport.Env
	upload *content.Handler
	module *module.Server
	authz  *authorizationsvc.Server
}

// newStack wires the production handlers over real infrastructure.
//
// lintEnabled is off in most tests: the linter shells out to buf, and a suite
// that needs a binary installed is a suite that does not run. The one test that
// exercises lint skips itself when buf is absent.
func newStack(t *testing.T, lintEnabled bool) *stack {
	t.Helper()
	return newStackWithBreaking(t, lintEnabled, false)
}

// newStackWithBreaking also wires the breaking checker when breakingEnabled is
// set. It shells out to buf, like the linter.
func newStackWithBreaking(t *testing.T, lintEnabled, breakingEnabled bool) *stack {
	t.Helper()

	env := testsupport.NewEnv(t)
	ctx := context.Background()

	engine, err := authorizationengine.New(ctx, env.DB.OPABinding(), cache.NewMemoryCache(), time.Minute)
	require.NoError(t, err)

	authz := authorizationsvc.NewServer(env.Logger, env.DB.User(), env.DB.Session(), engine)

	deps := &server.Dependencies{
		Logger:         env.Logger,
		ModuleDB:       env.DB.Module(),
		CommitDB:       env.DB.Commit(),
		OrgDB:          env.DB.Org(),
		UserDB:         env.DB.User(),
		SDKJobDB:       env.DB.SDKJob(),
		CIRunDB:        env.DB.CIRun(),
		NotificationDB: env.DB.Notification(),
		GitStorage:     env.Git,
		Authorization:  authz,
		UoW:            env.DB,
		OPAEngine:      engine,
		SDKConfig: config.SDKConfig{
			Enabled:         true,
			LintEnabled:     lintEnabled,
			BreakingEnabled: breakingEnabled,
			BufBin:          "buf",
			Generators: []config.GeneratorConfig{
				{Language: "go", Plugin: "buf.build/protocolbuffers/go"},
			},
		},
	}
	if lintEnabled {
		deps.ProtoLinter = lint.New("buf")
	}
	if breakingEnabled {
		deps.BreakingChk = breaking.New("buf")
	}

	return &stack{
		env:    env,
		upload: content.NewHandler(deps),
		module: module.NewServer(deps),
		authz:  authz,
	}
}

// user creates an account and grants it the namespace-wide owner binding that
// registration normally grants, so it can create and push to its own modules.
func (s *stack) user(t *testing.T, username string) (*identityv1.User, context.Context) {
	t.Helper()
	user := s.env.CreateUser(t, username, username+"@example.com")
	require.NoError(t, s.authz.AddBasicRoles(context.Background(), username))
	return user, context.WithValue(context.Background(), constants.ContextKeyUser, user)
}

func protoFile(pkg string) string {
	return "syntax = \"proto3\";\n\npackage " + pkg + ";\n\n// A is a message.\nmessage A {\n  // id identifies the thing.\n  string id = 1;\n}\n"
}

// TestPushCreatesCommitFilesAndJobs walks the whole push: module creation
// through the real handler, an upload through the real handler, then reads the
// effects back out of git and the database.
func TestPushCreatesCommitFilesAndJobs(t *testing.T) {
	s := newStack(t, false)
	alice, ctx := s.user(t, "alice")

	created, err := s.module.CreateModuleByName(ctx, connect.NewRequest(&registryv1.CreateModuleByNameRequest{
		Name:       "mymod",
		Visibility: registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC,
	}))
	require.NoError(t, err)
	mod := created.Msg.Module
	// Two fields now, and neither needs splitting.
	assert.Equal(t, "mymod", mod.Name)
	assert.Equal(t, "alice", mod.OwnerName)

	commits, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"},
		Files:     []*registryv1.File{{Path: "foo/v1/a.proto", Content: []byte(protoFile("foo.v1"))}},
	}}))
	require.NoError(t, err)
	require.Len(t, commits, 1)

	// The file is really in the repository, at the path it was pushed to.
	content, size, err := s.env.Git.GetFile(ctx, "alice/mymod", commits[0].CommitHash, "foo/v1/a.proto", 0)
	require.NoError(t, err)
	assert.Equal(t, protoFile("foo.v1"), string(content))
	assert.Equal(t, int64(len(protoFile("foo.v1"))), size)

	// The commit row is readable through the API's own storage, joined up.
	stored, err := s.env.DB.Commit().GetByHash(ctx, commits[0].CommitHash)
	require.NoError(t, err)
	assert.Equal(t, "mymod", stored.Module.Name)
	assert.Equal(t, "alice", stored.Module.OwnerName)
	assert.Equal(t, alice.Id, stored.CreatedByUserId)

	// One SDK job per configured generator, enqueued in the same transaction.
	jobs, err := s.env.DB.SDKJob().ListByModule(ctx, mod.Id)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, "go", jobs[0].Language)
	assert.Equal(t, "pending", jobs[0].Status)
	assert.Equal(t, stored.Id, jobs[0].CommitID)
}

// TestPushIsDeduplicatedByContentDigest covers the digest short-circuit: the
// same files pushed twice must not create a second commit.
func TestPushIsDeduplicatedByContentDigest(t *testing.T) {
	s := newStack(t, false)
	_, ctx := s.user(t, "alice")
	mod := s.mustCreateModule(t, ctx, "mymod")

	files := []*registryv1.File{{Path: "foo/v1/a.proto", Content: []byte(protoFile("foo.v1"))}}
	first, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"}, Files: files,
	}}))
	require.NoError(t, err)

	second, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"}, Files: files,
	}}))
	require.NoError(t, err)

	assert.Equal(t, first[0].Id, second[0].Id, "identical content resolves to the commit already stored")

	all, err := s.env.DB.Commit().ListByModule(ctx, mod.Id, 50, 0)
	require.NoError(t, err)
	assert.Len(t, all, 2, "the initial commit from module creation, plus one push")
}

// TestPushReplacesModuleContents covers the upload contract: the files in a
// push are the module, so a file the push omits is gone from the new commit.
//
// This replaced a test asserting the opposite, that a push merges into the
// previous commit's file set. The merge was the reason a proto file could never
// be removed from a module: deleted or renamed away, it stayed published and
// stayed readable by direct path, and there was no way to withdraw a schema
// short of deleting the module. It also made the stored digest describe
// something the client never sent, so a client verifying what it downloaded got
// a mismatch.
//
// buf push sends the complete module content, so full replacement is what the
// protocol means. The cost is real and worth stating: a caller that pushes a
// subset now truncates the module rather than adding to it.
func TestPushReplacesModuleContents(t *testing.T) {
	s := newStack(t, false)
	_, ctx := s.user(t, "alice")
	s.mustCreateModule(t, ctx, "mymod")

	_, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"},
		Files:     []*registryv1.File{{Path: "foo/v1/a.proto", Content: []byte(protoFile("foo.v1"))}},
	}}))
	require.NoError(t, err)

	second, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"},
		Files:     []*registryv1.File{{Path: "foo/v1/b.proto", Content: []byte(protoFile("foo.v1"))}},
	}}))
	require.NoError(t, err)

	_, _, err = s.env.Git.GetFile(ctx, "alice/mymod", second[0].CommitHash, "foo/v1/b.proto", 0)
	assert.NoError(t, err, "the pushed file must be present")

	_, _, err = s.env.Git.GetFile(ctx, "alice/mymod", second[0].CommitHash, "foo/v1/a.proto", 0)
	assert.ErrorIs(t, err, gitstorage.ErrNotFound,
		"a file the push omitted must be absent from the new commit")
}

// TestPushToAnotherUsersModuleIsDenied is the authorisation boundary, decided
// by the real policy engine rather than a stub.
func TestPushToAnotherUsersModuleIsDenied(t *testing.T) {
	s := newStack(t, false)
	_, aliceCtx := s.user(t, "alice")
	s.mustCreateModule(t, aliceCtx, "mymod")

	_, bobCtx := s.user(t, "bob")

	_, err := s.upload.Upload(bobCtx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"},
		Files:     []*registryv1.File{{Path: "foo/v1/a.proto", Content: []byte(protoFile("foo.v1"))}},
	}}))

	assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

// TestPushNotifiesTheOrgMembers covers the notification producer added in 3.4,
// including the rule that an organisation's members are notified rather than
// the organisation row, and never the person who pushed.
func TestPushNotifiesTheOrgMembers(t *testing.T) {
	s := newStack(t, false)
	alice, aliceCtx := s.user(t, "alice")
	bob, _ := s.user(t, "bob")

	org := s.env.CreateOrg(t, "acme", alice)
	// CreateOrg here is a storage call; the OrgService handler pairs it with
	// these two bindings, so the test grants what the handler would.
	require.NoError(t, s.authz.AddOrgOwner(context.Background(), "alice", "acme"))
	require.NoError(t, s.env.DB.Org().AddMember(context.Background(), org.Id, bob.Id, "member"))
	require.NoError(t, s.authz.AddOrgMemberBinding(context.Background(), "bob", constants.RoleContributor, "acme"))

	created, err := s.module.CreateModuleByName(aliceCtx, connect.NewRequest(&registryv1.CreateModuleByNameRequest{
		Name: "shared", Owner: "acme", Visibility: registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC,
	}))
	require.NoError(t, err)
	assert.Equal(t, "shared", created.Msg.Module.Name)
	assert.Equal(t, "acme", created.Msg.Module.OwnerName)

	_, err = s.upload.Upload(aliceCtx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "acme", Module: "shared"},
		Files:     []*registryv1.File{{Path: "foo/v1/a.proto", Content: []byte(protoFile("foo.v1"))}},
	}}))
	require.NoError(t, err)

	bobNotifications, err := s.env.DB.Notification().ListForUser(context.Background(), bob.Id, 50, 0)
	require.NoError(t, err)
	require.Len(t, bobNotifications, 1, "a member of the owning org hears about the push")
	assert.Equal(t, notificationdb.TypeCommitPushed, bobNotifications[0].Type)
	assert.Contains(t, bobNotifications[0].Body, "alice pushed")

	aliceNotifications, err := s.env.DB.Notification().ListForUser(context.Background(), alice.Id, 50, 0)
	require.NoError(t, err)
	assert.Empty(t, aliceNotifications, "the person who pushed is not told about their own push")
}

// TestPushRejectsUnsafePaths covers the path validation that guards the
// temporary directory the lint and breaking checks write into.
func TestPushRejectsUnsafePaths(t *testing.T) {
	s := newStack(t, false)
	_, ctx := s.user(t, "alice")
	s.mustCreateModule(t, ctx, "mymod")

	for _, path := range []string{"../escape.proto", "/absolute.proto", "a/../../b.proto"} {
		t.Run(path, func(t *testing.T) {
			_, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
				ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"},
				Files:     []*registryv1.File{{Path: path, Content: []byte(protoFile("foo.v1"))}},
			}}))
			assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		})
	}
}

func TestPushEnforcesTheFileCountLimit(t *testing.T) {
	s := newStack(t, false)
	_, ctx := s.user(t, "alice")
	s.mustCreateModule(t, ctx, "mymod")

	files := make([]*registryv1.File, 0, 3)
	for _, name := range []string{"a", "b", "c"} {
		files = append(files, &registryv1.File{Path: "foo/v1/" + name + ".proto", Content: []byte(protoFile("foo.v1"))})
	}
	s.upload = withUploadLimits(t, s, 2, 0)

	_, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"}, Files: files,
	}}))

	assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
}

// TestPushRunsLintAndRecordsTheResult is the one test that needs the buf
// binary, because the linter shells out to it. It covers both directions:
// a clean push records a CI run, and a lint violation rejects the push.
func TestPushRunsLintAndRecordsTheResult(t *testing.T) {
	if _, err := exec.LookPath("buf"); err != nil {
		t.Skip("buf binary not installed; lint and breaking checks cannot run")
	}

	s := newStack(t, true)
	_, ctx := s.user(t, "alice")
	mod := s.mustCreateModule(t, ctx, "mymod")

	commits, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"},
		Files:     []*registryv1.File{{Path: "foo/v1/a.proto", Content: []byte(protoFile("foo.v1"))}},
	}}))
	require.NoError(t, err, "a file that satisfies the default preset must push cleanly")

	run, err := s.env.DB.CIRun().GetByModuleAndCommit(ctx, mod.Id, commits[0].CommitHash)
	require.NoError(t, err, "a push that ran the checks records the result")
	assert.True(t, run.LintPassed)
	assert.True(t, run.LintRan)
	// The server config here leaves breaking off, and the predecessor is the
	// seed commit with no .proto file. No comparison ran, so the record must
	// not claim one passed.
	assert.False(t, run.BreakingRan)
	assert.False(t, run.BreakingPassed, "breaking_passed is a claim about a comparison that happened")

	// A file whose package does not match its directory violates the default
	// preset, so the push is refused.
	before, err := s.env.DB.Commit().ListByModule(ctx, mod.Id, 50, 0)
	require.NoError(t, err)

	_, err = s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "mymod"},
		Files:     []*registryv1.File{{Path: "wrong/place/b.proto", Content: []byte(protoFile("totally.unrelated"))}},
	}}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	after, err := s.env.DB.Commit().ListByModule(ctx, mod.Id, 50, 0)
	require.NoError(t, err)
	assert.Len(t, after, len(before), "a rejected push leaves no commit behind")
}

// A module with the NONE preset holds files it does not control, like an
// upstream copy. The same layout the default preset refuses must push. No CI
// row may claim that lint ran, but the breaking result is still recorded.
func TestPushWithTheNonePresetRunsNoLint(t *testing.T) {
	if _, err := exec.LookPath("buf"); err != nil {
		t.Skip("buf binary not installed; lint and breaking checks cannot run")
	}

	s := newStackWithBreaking(t, true, true)
	_, ctx := s.user(t, "alice")
	created, err := s.module.CreateModuleByName(ctx, connect.NewRequest(&registryv1.CreateModuleByNameRequest{
		Name:       "upstream",
		Visibility: registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC,
		LintPreset: registryv1.LintPreset_LINT_PRESET_NONE,
	}))
	require.NoError(t, err)
	mod := created.Msg.Module
	assert.Equal(t, registryv1.LintPreset_LINT_PRESET_NONE, mod.LintPreset)

	seed, _, err := s.env.Git.GetFile(ctx, "alice/upstream", "main", "buf.yaml", 0)
	require.NoError(t, err)
	assert.NotContains(t, string(seed), "lint:", "the seed buf.yaml has no lint block")

	commits, err := s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "upstream"},
		Files:     []*registryv1.File{{Path: "wrong/place/b.proto", Content: []byte(protoFile("totally.unrelated"))}},
	}}))
	require.NoError(t, err, "a layout the default preset refuses pushes with NONE")

	// The predecessor is the seed with no .proto file, so neither check ran
	// and there is nothing to record.
	_, err = s.env.DB.CIRun().GetByModuleAndCommit(ctx, mod.Id, commits[0].CommitHash)
	assert.Error(t, err, "no CI row, because no check ran")

	// The second push has a predecessor, so breaking runs and its row goes in.
	commits, err = s.upload.Upload(ctx, uploadReq([]*registryv1.UploadRequestContent{{
		ModuleRef: &registryv1.ModuleRef{Owner: "alice", Module: "upstream"},
		Files: []*registryv1.File{
			{Path: "wrong/place/b.proto", Content: []byte(protoFile("totally.unrelated"))},
			{Path: "wrong/place/c.proto", Content: []byte(protoFile("also.unrelated"))},
		},
	}}))
	require.NoError(t, err)
	run, err := s.env.DB.CIRun().GetByModuleAndCommit(ctx, mod.Id, commits[0].CommitHash)
	require.NoError(t, err, "breaking ran, so the row is written")
	assert.False(t, run.LintRan)
	assert.False(t, run.LintPassed, "lint_passed is a claim about a lint that ran")
	assert.True(t, run.BreakingRan)
	assert.True(t, run.BreakingPassed)
}

// --- helpers ---------------------------------------------------------------

func (s *stack) mustCreateModule(t *testing.T, ctx context.Context, name string) *registryv1.Module {
	t.Helper()
	created, err := s.module.CreateModuleByName(ctx, connect.NewRequest(&registryv1.CreateModuleByNameRequest{
		Name:       name,
		Visibility: registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC,
	}))
	require.NoError(t, err)
	return created.Msg.Module
}

// withUploadLimits rebuilds the upload handler with tighter caps.
func withUploadLimits(t *testing.T, s *stack, maxFiles int, maxBytes int64) *content.Handler {
	t.Helper()
	return content.NewHandler(&server.Dependencies{
		Logger:         s.env.Logger,
		ModuleDB:       s.env.DB.Module(),
		CommitDB:       s.env.DB.Commit(),
		OrgDB:          s.env.DB.Org(),
		SDKJobDB:       s.env.DB.SDKJob(),
		CIRunDB:        s.env.DB.CIRun(),
		NotificationDB: s.env.DB.Notification(),
		GitStorage:     s.env.Git,
		Authorization:  s.authz,
		UoW:            s.env.DB,
		SDKConfig: config.SDKConfig{
			MaxUploadFiles: maxFiles,
			MaxUploadBytes: maxBytes,
		},
	})
}

// uploadReq wraps the contents a test pushes.
//
// Upload takes the whole request because dep_commit_ids belongs to the push,
// not to a content entry. No test here declares a dependency, so this keeps the
// call sites reading as they did.
func uploadReq(contents []*registryv1.UploadRequestContent) *registryv1.UploadRequest {
	return &registryv1.UploadRequest{Contents: contents}
}

// A push names its dependencies by commit id. A commit of a private module the
// pusher cannot read must look exactly like a commit that does not exist, and
// its files must not be read. Before the check, the push compiled against them.
func TestPushCannotDependOnAnUnreadablePrivateCommit(t *testing.T) {
	s := newStack(t, false)
	_, aliceCtx := s.user(t, "alice")
	_, err := s.module.CreateModuleByName(aliceCtx, connect.NewRequest(&registryv1.CreateModuleByNameRequest{
		Name:       "secret",
		Visibility: registryv1.ModuleVisibility_MODULE_VISIBILITY_PRIVATE,
	}))
	require.NoError(t, err)
	s.mustCreateModule(t, aliceCtx, "open")
	push := func(ctx context.Context, owner, mod, pkg string, deps ...string) ([]*registryv1.Commit, error) {
		req := uploadReq([]*registryv1.UploadRequestContent{{
			ModuleRef: &registryv1.ModuleRef{Owner: owner, Module: mod},
			Files:     []*registryv1.File{{Path: pkg + "/a.proto", Content: []byte(protoFile(pkg))}},
		}})
		req.DepCommitIds = deps
		return s.upload.Upload(ctx, req)
	}
	secret, err := push(aliceCtx, "alice", "secret", "secret.v1")
	require.NoError(t, err)
	open, err := push(aliceCtx, "alice", "open", "open.v1")
	require.NoError(t, err)

	_, bobCtx := s.user(t, "bob")
	s.mustCreateModule(t, bobCtx, "mine")

	_, hiddenErr := push(bobCtx, "bob", "mine", "mine.v1", secret[0].Id)
	require.Error(t, hiddenErr)
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(hiddenErr))
	assert.Contains(t, hiddenErr.Error(), "dependency commit not found")

	missing := "0123456789abcdef0123456789abcdef"
	_, missingErr := push(bobCtx, "bob", "mine", "mine.v1", missing)
	assert.Equal(t, connect.CodeOf(missingErr), connect.CodeOf(hiddenErr),
		"a hidden commit and a missing one give the same code")
	assert.Equal(t,
		strings.Replace(missingErr.Error(), missing, "ID", 1),
		strings.Replace(hiddenErr.Error(), secret[0].Id, "ID", 1),
		"and the same text")

	// A public dependency needs no read scope. A token that may only push
	// still uses one.
	pushOnly := context.WithValue(bobCtx, constants.ContextKeyTokenScopes,
		authorizationsvc.Scopes{Values: []string{"module:push"}})
	_, err = push(pushOnly, "bob", "mine", "mine.v1", open[0].Id)
	require.NoError(t, err, "a public dependency works without a read scope")

	// The owner may depend on their own private module.
	s.mustCreateModule(t, aliceCtx, "consumer")
	_, err = push(aliceCtx, "alice", "consumer", "consumer.v1", secret[0].Id)
	require.NoError(t, err)
}

// A module that has been created and never pushed to is readable over the buf
// protocol.
//
// buf marks Commit.digest required and rejects an empty value with "expected 64
// bytes, got 0". The seeded commit carried no digest, so GetCommits, GetGraph
// and Download on such a module all failed and it could not be depended on.
//
// The digest covers the same file set a push would: paths.GetPath keeps the
// README and drops buf.yaml, matching buf's own matcher.
func TestFreshModuleHasAUsableDigest(t *testing.T) {
	s := newStack(t, false)
	_, ctx := s.user(t, "alice")

	_, err := s.module.CreateModuleByName(ctx, connect.NewRequest(&registryv1.CreateModuleByNameRequest{
		Name:       "untouched",
		Visibility: registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC,
	}))
	require.NoError(t, err)

	commits, err := s.env.DB.Commit().GetCommitByOwnerModule(ctx,
		[]*registryv1.ModuleRef{{Owner: "alice", Module: "untouched"}})
	require.NoError(t, err)
	require.Len(t, commits, 1, "creating a module seeds one commit")

	// 64 raw bytes once storage has decoded the hex column, which is what buf
	// requires of a b5 digest.
	require.Len(t, commits[0].GetDigest().GetValue(), 64,
		"the seeded commit must carry a real b5 digest")

	// And it converts to a buf Commit that satisfies buf's own rules.
	got, err := dto.ToCommitPB(commits[0])
	require.NoError(t, err, "a freshly created module must be readable over the buf protocol")
	require.NoError(t, protovalidate.Validate(got))
}
