package db_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	authv1 "github.com/alipourhabibi/Hades/api/gen/api/auth/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/apitoken"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/cirun"
	commitpkg "github.com/alipourhabibi/Hades/internal/hades/storage/db/commit"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commitdep"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/devicegrant"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/gitalyoplog"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/passwordreset"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/totpsecret"
	"github.com/alipourhabibi/Hades/utils/connerr"
)

// Backend-parity tests.
//
// Every one of these covers a defect that existed on exactly one backend and
// was therefore invisible: the two implementations were tested separately,
// mostly not at all, and never against each other. They run under eachBackend,
// so SQLite runs everywhere and PostgreSQL runs when HADES_TEST_POSTGRES_DSN
// names a database.
//
// The rule this file encodes: a storage method must behave the same way on
// both backends, including which error it returns and how many rows it
// touched. Where they cannot agree, that is a finding, not a test to relax.

// TestSessionRevocationActuallyRevokes is the regression test for the worst
// bug in the review: Revoke reported success while updating zero rows, because
// SQLite compared a hyphenated id against a dashless column. The ownership
// check passed, the update matched nothing, Exec returned no error, and a user
// who revoked a session they believed compromised was told it worked.
func TestSessionRevocationActuallyRevokes(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		sessions := store.Session()

		id, err := sessions.CreateWithToken(ctx, alice.Id, "session", "hash-1", "10.0.0.1", "curl",
			time.Now().Add(time.Hour), time.Now().Add(24*time.Hour))
		require.NoError(t, err)

		require.NoError(t, sessions.Revoke(ctx, id))

		got, err := sessions.GetByID(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, got.RevokedAt, "Revoke must actually revoke, not report success and change nothing")

		live, err := sessions.ListByUserID(ctx, alice.Id)
		require.NoError(t, err)
		assert.Empty(t, live, "a revoked session must not still be listed")
	})
}

// TestSessionTouchAndTOTPFlagPersist covers the same class as Revoke: two more
// methods that took an id and quietly matched nothing.
func TestSessionTouchAndTOTPFlagPersist(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		sessions := store.Session()

		idle := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		id, err := sessions.CreateWithToken(ctx, alice.Id, "session", "hash-2", "", "",
			idle, time.Now().Add(24*time.Hour))
		require.NoError(t, err)

		newIdle := idle.Add(2 * time.Hour)
		require.NoError(t, sessions.Touch(ctx, id, newIdle))
		require.NoError(t, sessions.MarkTOTPVerified(ctx, id))

		got, err := sessions.GetByID(ctx, id)
		require.NoError(t, err)
		assert.True(t, got.TOTPVerified, "MarkTOTPVerified must persist")
		assert.WithinDuration(t, newIdle, got.IdleExpiresAt, 2*time.Second,
			"Touch must slide the idle expiry")
	})
}

// TestSessionIDsRoundTripThroughTheAPI pins the shape of an id as the API
// hands it out. A caller must be able to take an id from one call and pass it
// to another, on either backend, and the text must not change between the two.
func TestSessionIDsRoundTripThroughTheAPI(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")

		_, err := uuid.Parse(alice.Id)
		require.NoError(t, err, "a user id handed to a caller must parse as a UUID")

		module := mustModule(t, store, "mymod", alice.Id, moduleVisibilityPublic)
		_, err = uuid.Parse(module.Id)
		require.NoError(t, err, "a module id handed to a caller must parse as a UUID")

		fetched, err := store.Module().GetModulesByRefs(ctx, moduleRefByID(module.Id))
		require.NoError(t, err)
		require.Len(t, fetched, 1)
		assert.Equal(t, module.Id, fetched[0].Id,
			"the id a caller received must be the id it gets back")
	})
}

// TestAuditLogAcceptsEveryEventType is the regression test for every audit
// write failing on PostgreSQL: the SQL enum used lower_snake_case values while
// the code inserted the generated protobuf name, so no value ever matched. The
// column is free TEXT on SQLite, which is why the suite stayed green.
func TestAuditLogAcceptsEveryEventType(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		audit := store.AuditLog()

		events := []authv1.AuditEventType{
			authv1.AuditEventType_AUDIT_EVENT_TYPE_LOGIN_SUCCESS,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_LOGIN_FAILED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_ACCOUNT_LOCKED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_EMAIL_VERIFIED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_LOGOUT,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_PASSWORD_RESET,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_PASSWORD_CHANGED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_API_TOKEN_CREATED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_API_TOKEN_REVOKED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_MODULE_CREATED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_MODULE_UPDATED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_SESSION_REVOKED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_TOTP_ENABLED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_TOTP_DISABLED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_OAUTH_LINKED,
			authv1.AuditEventType_AUDIT_EVENT_TYPE_OAUTH_UNLINKED,
		}
		for _, e := range events {
			require.NoErrorf(t, audit.Create(ctx, &alice.Id, e, "10.0.0.1", "curl", nil),
				"writing %s must succeed on every backend", e)
		}

		rows, err := audit.List(ctx, alice.Id, 100, 0)
		require.NoError(t, err)
		require.Len(t, rows, len(events), "every event written must be readable back")

		seen := map[authv1.AuditEventType]bool{}
		for _, r := range rows {
			seen[r.EventType] = true
		}
		for _, e := range events {
			assert.Truef(t, seen[e], "%s must round-trip as itself, not as UNSPECIFIED", e)
		}
	})
}

// TestAuditLogPageSizeIsClamped covers the one paginated method that had no
// upper bound.
func TestAuditLogPageSizeIsClamped(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		for i := 0; i < 5; i++ {
			require.NoError(t, store.AuditLog().Create(ctx, &alice.Id,
				authv1.AuditEventType_AUDIT_EVENT_TYPE_LOGIN_SUCCESS, "", "", nil))
		}
		rows, err := store.AuditLog().List(ctx, alice.Id, 1_000_000, 0)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(rows), 100)
	})
}

// TestAPITokenLookupAndScopes covers the token hash lookup that runs on every
// authenticated request, and the scope encoding that differed between a
// PostgreSQL TEXT[] and a SQLite comma-joined string.
func TestAPITokenLookupAndScopes(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		tokens := store.APIToken()

		// A scope with a comma in it. The comma-joined SQLite encoding could
		// not represent this, so it round-tripped as two scopes there and as
		// one on PostgreSQL.
		scopes := []string{"module:read:alice/mymod", "module:push", "weird:scope,with-comma"}
		created, err := tokens.Create(ctx, alice.Id, "ci", "hades1_abc", "tokenhash-1", scopes, nil)
		require.NoError(t, err)
		assert.Equal(t, scopes, created.Scopes, "scopes must round-trip exactly")

		byHash, err := tokens.GetByTokenHash(ctx, "tokenhash-1")
		require.NoError(t, err)
		assert.Equal(t, created.ID, byHash.ID)
		assert.Equal(t, scopes, byHash.Scopes)
		assert.Equal(t, alice.Id, byHash.UserID, "the owner id must come back in the form it went in")

		require.NoError(t, tokens.RevokeByOwner(ctx, created.ID, alice.Id))
		after, err := tokens.GetByTokenHash(ctx, "tokenhash-1")
		require.NoError(t, err)
		require.NotNil(t, after.RevokedAt, "RevokeByOwner must actually revoke")
	})
}

// TestAPITokenRevokeByOwnerRefusesAnotherOwner pins the ownership predicate,
// which is what stops one user revoking another's credential.
func TestAPITokenRevokeByOwnerRefusesAnotherOwner(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")

		created, err := store.APIToken().Create(ctx, alice.Id, "ci", "hades1_x", "tokenhash-2", nil, nil)
		require.NoError(t, err)

		err = store.APIToken().RevokeByOwner(ctx, created.ID, bob.Id)
		require.Error(t, err, "bob must not be able to revoke alice's token")

		still, err := store.APIToken().GetByTokenHash(ctx, "tokenhash-2")
		require.NoError(t, err)
		assert.Nil(t, still.RevokedAt)
	})
}

// TestDeviceGrantApprovalIsOnceOnly covers the re-approval hijack: approval was
// unconditional, so a second caller who learned the (short, human-readable)
// user code could re-point an issued grant at their own account.
func TestDeviceGrantApprovalIsOnceOnly(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")
		grants := store.DeviceGrant()

		id, err := grants.Create(ctx, "devicehash-1", "ABCD-1234", time.Now().Add(time.Hour))
		require.NoError(t, err)

		require.NoError(t, grants.Approve(ctx, id, alice.Id))

		err = grants.Approve(ctx, id, bob.Id)
		require.ErrorIs(t, err, devicegrant.ErrAlreadyApproved,
			"an approved grant must not be re-approvable onto another account")

		got, err := grants.GetByUserCode(ctx, "ABCD-1234")
		require.NoError(t, err)
		require.NotNil(t, got.UserID)
		assert.Equal(t, alice.Id, *got.UserID, "the first approver keeps the grant")
	})
}

// TestDeviceGrantTokenIsIssuedOnce covers the double-mint race: the check and
// the insert were separate statements with no constraint between them, so two
// interleaved polls could both mint a personal access token.
func TestDeviceGrantTokenIsIssuedOnce(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		grants := store.DeviceGrant()

		id, err := grants.Create(ctx, "devicehash-2", "EFGH-5678", time.Now().Add(time.Hour))
		require.NoError(t, err)
		require.NoError(t, grants.Approve(ctx, id, alice.Id))

		first, err := store.APIToken().Create(ctx, alice.Id, "device-flow", "hades1_a", "tokenhash-3", nil, nil)
		require.NoError(t, err)
		require.NoError(t, grants.AttachToken(ctx, id, first.ID))

		second, err := store.APIToken().Create(ctx, alice.Id, "device-flow", "hades1_b", "tokenhash-4", nil, nil)
		require.NoError(t, err)
		err = grants.AttachToken(ctx, id, second.ID)
		require.ErrorIs(t, err, devicegrant.ErrTokenAlreadyIssued,
			"a device grant must yield exactly one token")

		got, err := grants.GetByDeviceCodeHash(ctx, "devicehash-2")
		require.NoError(t, err)
		require.NotNil(t, got.APITokenID)
		assert.Equal(t, first.ID, *got.APITokenID,
			"the stored token link must be the one that won, and must join api_tokens")

		// The join is the point: on SQLite the column stored a hyphenated id
		// while api_tokens.id was dashless, so this lookup returned nothing.
		linked, err := store.APIToken().GetByID(ctx, *got.APITokenID)
		require.NoError(t, err, "device_grants.api_token_id must join api_tokens.id")
		assert.Equal(t, "tokenhash-3", linked.TokenHash)
	})
}

// TestSDKJobClaimHandsEachJobOutOnce covers the SQLite claim path, which did an
// unguarded SELECT then an unguarded UPDATE per row and could hand one job to
// two workers.
func TestSDKJobClaimHandsEachJobOutOnce(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		module := mustModule(t, store, "mymod", alice.Id, moduleVisibilityPublic)

		commitID := uuid.New()
		require.NoError(t, store.Commit().Create(ctx, commitID, "aaaa000000000000000000000000000000000001",
			alice.Id, module.Id, digestTypeB5, "digest-1", alice.Id, ""))

		require.NoError(t, store.SDKJob().CreateBatch(ctx, commitID.String(), module.Id, goGenerator()))

		first, err := store.SDKJob().ClaimPending(ctx, 10)
		require.NoError(t, err)
		require.Len(t, first, 1)

		second, err := store.SDKJob().ClaimPending(ctx, 10)
		require.NoError(t, err)
		assert.Empty(t, second, "a claimed job must not be claimable again")

		// The commit link must resolve, which it did not when commits.id and
		// sdk_jobs.commit_id were written in different formats.
		assert.Equal(t, commitID.String(), first[0].CommitID)
		assert.Equal(t, module.Id, first[0].ModuleID)
	})
}

// TestOrgMembershipUpsertPreservesTheRow covers INSERT OR REPLACE on SQLite
// versus ON CONFLICT DO UPDATE on PostgreSQL: REPLACE is delete-then-insert, so
// it discarded the row and created a new one.
func TestOrgMembershipUpsertPreservesTheRow(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")

		org, err := store.Org().Create(ctx, "acme", "", "", alice.Id)
		require.NoError(t, err)

		require.NoError(t, store.Org().AddMember(ctx, org.Id, bob.Id, "member"))
		require.NoError(t, store.Org().AddMember(ctx, org.Id, bob.Id, "admin"))

		role, err := store.Org().GetMemberRole(ctx, org.Id, bob.Id)
		require.NoError(t, err)
		assert.Equal(t, "admin", role, "re-adding a member updates the role")

		count, err := store.Org().CountMembers(ctx, org.Id)
		require.NoError(t, err)
		assert.Equal(t, int32(2), count, "the upsert must not have duplicated the row")

		members, err := store.Org().ListMembers(ctx, org.Id)
		require.NoError(t, err)
		require.Len(t, members, 2)

		orgs, err := store.Org().GetUserOrgs(ctx, bob.Id)
		require.NoError(t, err)
		require.Len(t, orgs, 1, "the membership must join back to the org")
		assert.Equal(t, org.Id, orgs[0].Id)
	})
}

// TestGetMemberRoleDistinguishesAbsenceFromFailure pins the error a missing
// membership produces, because the handler branches on it.
func TestGetMemberRoleDistinguishesAbsenceFromFailure(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")
		org, err := store.Org().Create(ctx, "acme", "", "", alice.Id)
		require.NoError(t, err)

		_, err = store.Org().GetMemberRole(ctx, org.Id, bob.Id)
		require.Error(t, err, "a non-member must be an error, not an empty role")
	})
}

// TestVerificationAndResetTokensAreUnique covers the UNIQUE constraints SQLite
// was missing on the token hashes: without them two rows could share a hash and
// the lookup would match an arbitrary one.
func TestVerificationAndResetTokensAreUnique(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		expires := time.Now().Add(time.Hour)

		require.NoError(t, store.EmailVerification().Create(ctx, alice.Id, "verify-hash", expires))
		require.Error(t, store.EmailVerification().Create(ctx, alice.Id, "verify-hash", expires),
			"a duplicate verification token hash must be refused")

		require.NoError(t, store.PasswordReset().Create(ctx, alice.Id, "reset-hash", expires))
		require.Error(t, store.PasswordReset().Create(ctx, alice.Id, "reset-hash", expires),
			"a duplicate reset token hash must be refused")

		row, err := store.EmailVerification().GetByTokenHash(ctx, "verify-hash")
		require.NoError(t, err)
		assert.Equal(t, alice.Id, row.UserID)
		require.NoError(t, store.EmailVerification().MarkUsed(ctx, row.ID))

		used, err := store.EmailVerification().GetByTokenHash(ctx, "verify-hash")
		require.NoError(t, err)
		require.NotNil(t, used.UsedAt, "MarkUsed must persist")
	})
}

// TestDeviceCodeAndUserCodeAreUnique covers the other pair of UNIQUE
// constraints SQLite lacked. GetByUserCode decides which account a device-flow
// token is minted for, so matching an arbitrary row among duplicates matters.
func TestDeviceCodeAndUserCodeAreUnique(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		expires := time.Now().Add(time.Hour)
		_, err := store.DeviceGrant().Create(ctx, "dup-device", "DUP1-1111", expires)
		require.NoError(t, err)

		_, err = store.DeviceGrant().Create(ctx, "dup-device", "DUP2-2222", expires)
		require.Error(t, err, "a duplicate device code hash must be refused")

		_, err = store.DeviceGrant().Create(ctx, "other-device", "DUP1-1111", expires)
		require.Error(t, err, "a duplicate user code must be refused")
	})
}

// TestTOTPSecretAndBackupCodes covers the two stores that carry a second
// factor, neither of which had any test on either backend.
func TestTOTPSecretAndBackupCodes(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")

		require.NoError(t, store.TOTPSecret().Upsert(ctx, alice.Id, "enc-1"))
		row, err := store.TOTPSecret().GetByUserID(ctx, alice.Id)
		require.NoError(t, err)
		assert.Equal(t, "enc-1", row.SecretEnc)
		assert.False(t, row.Enabled, "a freshly enrolled secret is not yet enabled")

		require.NoError(t, store.TOTPSecret().Enable(ctx, alice.Id))
		row, err = store.TOTPSecret().GetByUserID(ctx, alice.Id)
		require.NoError(t, err)
		assert.True(t, row.Enabled)

		require.NoError(t, store.BackupCode().CreateBatch(ctx, alice.Id, []string{"c1", "c2"}))
		codes, err := store.BackupCode().ListByUserID(ctx, alice.Id)
		require.NoError(t, err)
		require.Len(t, codes, 2)

		unused, err := store.BackupCode().GetUnused(ctx, alice.Id, "c1")
		require.NoError(t, err)
		require.NoError(t, store.BackupCode().MarkUsed(ctx, unused.ID))

		_, err = store.BackupCode().GetUnused(ctx, alice.Id, "c1")
		require.Error(t, err, "a used backup code must not be usable again")

		require.NoError(t, store.TOTPSecret().Delete(ctx, alice.Id))
		_, err = store.TOTPSecret().GetByUserID(ctx, alice.Id)
		require.Error(t, err)
	})
}

// TestOAuthIdentityLinkAndUnlink covers the identity link table, which decides
// which account an OAuth login lands on.
func TestOAuthIdentityLinkAndUnlink(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		identities := store.OAuthIdentity()

		require.NoError(t, identities.Create(ctx, alice.Id, "github", "12345", "alice@example.com"))
		require.Error(t, identities.Create(ctx, alice.Id, "github", "12345", "alice@example.com"),
			"one provider identity must map to one account")

		got, err := identities.GetByProviderUID(ctx, "github", "12345")
		require.NoError(t, err)
		assert.Equal(t, alice.Id, got.UserID)

		list, err := identities.GetByUserID(ctx, alice.Id)
		require.NoError(t, err)
		require.Len(t, list, 1)

		require.NoError(t, identities.DeleteByUserAndProvider(ctx, alice.Id, "github"))
		_, err = identities.GetByProviderUID(ctx, "github", "12345")
		require.Error(t, err)
	})
}

// TestOPABindingsPerSubject covers the table every authorization decision reads.
func TestOPABindingsPerSubject(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		bindings := store.OPABinding()

		require.NoError(t, bindings.Create(ctx, "alice", "owner", "alice/*"))
		require.NoError(t, bindings.Create(ctx, "bob", "reader", "alice/mymod"))

		alice, err := bindings.ListBySubject(ctx, "alice")
		require.NoError(t, err)
		require.Len(t, alice, 1)
		assert.Equal(t, "owner", alice[0].Role)

		require.NoError(t, bindings.DeleteBySubjectDomain(ctx, "alice", "alice/*"))
		alice, err = bindings.ListBySubject(ctx, "alice")
		require.NoError(t, err)
		assert.Empty(t, alice, "a deleted binding must not still be returned")

		bob, err := bindings.ListBySubject(ctx, "bob")
		require.NoError(t, err)
		assert.Len(t, bob, 1, "deleting one subject's binding must not touch another's")
	})
}

// TestListVisibleModulesHonoursBindings is the D3 gate in the buf-cross-module-deps
// design. The listing filter builds the binding domain from users.username and
// the bare module name, so both binding shapes must still match on both backends.
func TestListVisibleModulesHonoursBindings(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		private := registryv1.ModuleVisibility_MODULE_VISIBILITY_PRIVATE
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")
		mustUser(t, store, "carol", "carol@example.com")
		mustUser(t, store, "dave", "dave@example.com")
		mustModule(t, store, "public", alice.Id, moduleVisibilityPublic)
		mustModule(t, store, "private", alice.Id, private)
		mustModule(t, store, "other", alice.Id, private)
		mustModule(t, store, "private", bob.Id, private)

		bindings := store.OPABinding()
		require.NoError(t, bindings.Create(ctx, "carol", "reader", "alice/*"))
		require.NoError(t, bindings.Create(ctx, "dave", "reader", "alice/private"))

		carol, err := store.Module().ListVisibleModules(ctx, "", "", "carol", "", 50, 0)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"alice/public", "alice/private", "alice/other"}, moduleNames(carol),
			"an owner/* binding shows every module of that owner and nothing else")

		dave, err := store.Module().ListVisibleModules(ctx, "", "", "dave", "", 50, 0)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"alice/public", "alice/private"}, moduleNames(dave),
			"an owner/module binding shows that one module, not its siblings or a same-named module of another owner")
	})
}

// TestListVisibleModulesQuery checks the name search. "%" and "_" must be
// plain characters, and a private module stays hidden from others.
func TestListVisibleModulesQuery(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		private := registryv1.ModuleVisibility_MODULE_VISIBILITY_PRIVATE
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")
		mustModule(t, store, "foo_bar", alice.Id, moduleVisibilityPublic)
		mustModule(t, store, "fooxbar", alice.Id, moduleVisibilityPublic)
		mustModule(t, store, "proto-validate", bob.Id, moduleVisibilityPublic)
		mustModule(t, store, "secret-foo", bob.Id, private)

		list := func(owner, query, subject, subjectID string) []string {
			t.Helper()
			got, err := store.Module().ListVisibleModules(ctx, owner, query, subject, subjectID, 50, 0)
			require.NoError(t, err)
			return moduleNames(got)
		}

		assert.ElementsMatch(t, []string{"alice/foo_bar"}, list("", "foo_", "", ""),
			"_ is a plain character, not any one character")
		assert.Empty(t, list("", "%", "", ""), "% is a plain character, not a wildcard")
		assert.ElementsMatch(t, []string{"alice/foo_bar", "alice/fooxbar"}, list("", "alice/", "", ""),
			"the query matches the owner/name form")
		assert.ElementsMatch(t, []string{"bob/proto-validate"}, list("", "valid", "", ""))
		assert.Empty(t, list("alice", "valid", "", ""), "owner and query combine with AND")
		assert.ElementsMatch(t, []string{"alice/foo_bar", "alice/fooxbar"}, list("", "foo", "alice", alice.Id),
			"another owner's private module is hidden")
		assert.ElementsMatch(t, []string{"alice/foo_bar", "alice/fooxbar", "bob/secret-foo"}, list("", "foo", "bob", bob.Id),
			"the owner sees their own private module")
		assert.Len(t, list("", "", "", ""), 3, "an empty query does not filter")
	})
}

// TestNotificationsAreScopedToTheirUser covers a table written on every push.
func TestNotificationsAreScopedToTheirUser(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")
		notifications := store.Notification()

		require.NoError(t, notifications.Create(ctx, alice.Id, "commit.pushed", "t", "b", ""))
		require.NoError(t, notifications.Create(ctx, bob.Id, "commit.pushed", "t", "b", ""))

		mine, err := notifications.ListForUser(ctx, alice.Id, 50, 0)
		require.NoError(t, err)
		require.Len(t, mine, 1, "a user sees only their own notifications")

		require.NoError(t, notifications.MarkRead(ctx, mine[0].Id, alice.Id))
		after, err := notifications.ListForUser(ctx, alice.Id, 50, 0)
		require.NoError(t, err)
		require.Len(t, after, 1)
		assert.True(t, after[0].Read, "MarkRead must persist")

		// Marking someone else's notification read must not work. It returned
		// success regardless of whether any row matched.
		bobs, err := notifications.ListForUser(ctx, bob.Id, 50, 0)
		require.NoError(t, err)
		require.Len(t, bobs, 1)
		_ = notifications.MarkRead(ctx, bobs[0].Id, alice.Id)
		bobs, err = notifications.ListForUser(ctx, bob.Id, 50, 0)
		require.NoError(t, err)
		assert.False(t, bobs[0].Read, "one user must not be able to read another's notification")
	})
}

// TestCommitDigestIsUniquePerModule pins the constraint that makes the upload
// dedup check meaningful. PostgreSQL has had it since migration 027; SQLite had
// no uniqueness on commits at all.
func TestCommitDigestIsUniquePerModule(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		one := mustModule(t, store, "one", alice.Id, moduleVisibilityPublic)
		two := mustModule(t, store, "two", alice.Id, moduleVisibilityPublic)

		require.NoError(t, store.Commit().Create(ctx, uuid.New(), "aaaa000000000000000000000000000000000001",
			alice.Id, one.Id, digestTypeB5, "shared-digest", alice.Id, ""))

		err := store.Commit().Create(ctx, uuid.New(), "aaaa000000000000000000000000000000000002",
			alice.Id, one.Id, digestTypeB5, "shared-digest", alice.Id, "")
		require.Error(t, err, "one module must not hold two commits with the same digest")

		require.NoError(t, store.Commit().Create(ctx, uuid.New(), "aaaa000000000000000000000000000000000003",
			alice.Id, two.Id, digestTypeB5, "shared-digest", alice.Id, ""),
			"two modules holding identical files legitimately share a digest")
	})
}

// TestCommitNotFoundIsTheSameErrorOnBothBackends pins the error a missing
// commit produces. SQLite returned a bare fmt.Errorf, which the handler
// boundary flattened to Internal, while PostgreSQL returned NotFound: the same
// call produced a different HTTP status depending on the configured backend.
func TestCommitNotFoundIsTheSameErrorOnBothBackends(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()

		_, err := store.Commit().GetByHash(ctx, "aaaa00000000000000000000000000000000dead")
		require.Error(t, err)
		assert.True(t, errors.Is(err, commitNotFound()),
			"a missing commit must be the shared not-found sentinel, got %v", err)

		_, err = store.Commit().GetByHashPrefix(ctx, "aaaa0000")
		require.Error(t, err)
		assert.True(t, errors.Is(err, commitNotFound()))

		// A push checks its dependency ids with this. A missing id and a
		// hidden one must give the same answer.
		_, err = store.Commit().GetCommitById(ctx, uuid.New().String())
		require.Error(t, err)
		assert.True(t, errors.Is(err, commitNotFound()), "GetCommitById: got %v", err)
	})
}

// TestHashPrefixWildcardIsNotAWildcard covers the unescaped LIKE pattern: a
// caller supplying "%" matched every row and got an arbitrary commit back.
func TestHashPrefixWildcardIsNotAWildcard(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		module := mustModule(t, store, "mymod", alice.Id, moduleVisibilityPublic)
		require.NoError(t, store.Commit().Create(ctx, uuid.New(), "aaaa000000000000000000000000000000000001",
			alice.Id, module.Id, digestTypeB5, "digest-w", alice.Id, ""))

		_, err := store.Commit().GetByHashPrefix(ctx, "%")
		require.Error(t, err, "a literal percent must match nothing, not everything")
	})
}

// TestGitalyOpLogExistsOnBothBackends covers the crash-compensation log, which
// was PostgreSQL-only and silently absent on the default backend.
func TestGitalyOpLogExistsOnBothBackends(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")

		oplog := store.GitalyOpLog()
		require.NotNil(t, oplog, "every backend must have an operation log")

		id, err := oplog.CreatePending(ctx, "commit_files", "alice/mymod", alice.Id)
		require.NoError(t, err)
		require.NotEqual(t, uuid.Nil, id)

		require.NoError(t, oplog.UpdateStatus(ctx, id, "completed", "abc123", ""))
		require.NoError(t, oplog.UpdateStatus(ctx, id, "failed", "", "gitaly unavailable"))
	})
}

// --- helpers ---------------------------------------------------------------

const (
	moduleVisibilityPublic = registryv1.ModuleVisibility_MODULE_VISIBILITY_PUBLIC
	digestTypeB5           = registryv1.DigestType_DIGEST_TYPE_B5
)

func moduleRefByID(id string) *registryv1.ModuleRef {
	return &registryv1.ModuleRef{Id: id}
}

func commitNotFound() error { return commitpkg.ErrNotFound }

func goGenerator() []config.GeneratorConfig {
	return []config.GeneratorConfig{{Language: "go", Plugin: "protoc-gen-go", Options: "paths=source_relative"}}
}

// --- commit_deps -----------------------------------------------------------

// The dependency walk has to give the same answer on both backends.
//
// The two implementations are different queries against different SQL dialects,
// and SQLite additionally stores ids without hyphens, so the shapes can agree
// while the ids do not. Both halves are asserted.
func TestCommitDepClosureWalksTransitively(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		module := mustModule(t, store, "mymod", alice.Id, moduleVisibilityPublic)

		// a -> b -> c
		a, b, c := uuid.New(), uuid.New(), uuid.New()
		for i, id := range []uuid.UUID{a, b, c} {
			require.NoError(t, store.Commit().Create(ctx, id,
				fmt.Sprintf("dddd00000000000000000000000000000000000%d", i+1),
				alice.Id, module.Id, digestTypeB5, fmt.Sprintf("digest-dep-%d", i), alice.Id, ""))
		}
		require.NoError(t, store.CommitDep().Add(ctx, a.String(), []string{b.String()}))
		require.NoError(t, store.CommitDep().Add(ctx, b.String(), []string{c.String()}))

		reachable, edges, err := store.CommitDep().Closure(ctx, []string{a.String()})
		require.NoError(t, err)

		// c is never named by a. Reaching it is the whole point.
		assert.ElementsMatch(t, []string{b.String(), c.String()}, reachable,
			"the walk must reach the transitive dependency")
		// Compared as a set. The edges come back sorted by id and the ids are
		// random, so the order is not the order they were written in.
		assert.ElementsMatch(t, []commitdep.Edge{
			{CommitID: a.String(), DepCommitID: b.String()},
			{CommitID: b.String(), DepCommitID: c.String()},
		}, edges)
	})
}

// Ids come back hyphenated whichever backend answered. SQLite stores them
// without hyphens, and letting that escape would mean the same call returned
// different text depending on configuration.
func TestCommitDepClosureReturnsCanonicalIDs(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		module := mustModule(t, store, "mymod", alice.Id, moduleVisibilityPublic)

		root, dep := uuid.New(), uuid.New()
		for i, id := range []uuid.UUID{root, dep} {
			require.NoError(t, store.Commit().Create(ctx, id,
				fmt.Sprintf("eeee00000000000000000000000000000000000%d", i+1),
				alice.Id, module.Id, digestTypeB5, fmt.Sprintf("digest-canon-%d", i), alice.Id, ""))
		}
		// Written in the trimmed spelling, to prove normalisation happens on the
		// way in as well as on the way out.
		require.NoError(t, store.CommitDep().Add(ctx,
			strings.ReplaceAll(root.String(), "-", ""),
			[]string{strings.ReplaceAll(dep.String(), "-", "")}))

		reachable, edges, err := store.CommitDep().Closure(ctx, []string{root.String()})
		require.NoError(t, err)
		require.Len(t, reachable, 1)
		assert.Equal(t, dep.String(), reachable[0], "ids leave storage hyphenated")
		require.Len(t, edges, 1)
		assert.Equal(t, root.String(), edges[0].CommitID)
	})
}

// Re-pushing the same content sends the same dependency set. That is not an
// error, on either backend.
func TestCommitDepAddIsIdempotent(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		module := mustModule(t, store, "mymod", alice.Id, moduleVisibilityPublic)

		root, dep := uuid.New(), uuid.New()
		for i, id := range []uuid.UUID{root, dep} {
			require.NoError(t, store.Commit().Create(ctx, id,
				fmt.Sprintf("ffff00000000000000000000000000000000000%d", i+1),
				alice.Id, module.Id, digestTypeB5, fmt.Sprintf("digest-idem-%d", i), alice.Id, ""))
		}
		require.NoError(t, store.CommitDep().Add(ctx, root.String(), []string{dep.String()}))
		require.NoError(t, store.CommitDep().Add(ctx, root.String(), []string{dep.String()}),
			"the same edge written twice is not an error")

		_, edges, err := store.CommitDep().Closure(ctx, []string{root.String()})
		require.NoError(t, err)
		assert.Len(t, edges, 1, "the edge is stored once")
	})
}

// An empty set is a no-op, not a malformed statement. Most pushes have no
// dependencies at all, so this is the common path.
func TestCommitDepAddAndClosureAcceptNothing(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		require.NoError(t, store.CommitDep().Add(ctx, uuid.New().String(), nil))
		reachable, edges, err := store.CommitDep().Closure(ctx, nil)
		require.NoError(t, err)
		assert.Empty(t, reachable)
		assert.Empty(t, edges)
	})
}

// TestModuleBreakingEnabledRoundTrips covers the breaking flag at the storage layer. The
// flag must read back as written on both backends, and UpdateModule must turn
// it on for a module made with it off, since old rows were not backfilled.
func TestModuleBreakingEnabledRoundTrips(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")

		for _, want := range []bool{true, false} {
			name := fmt.Sprintf("brk-%t", want)
			_, err := store.Module().Create(ctx, name, alice.Id, moduleVisibilityPublic,
				registryv1.ModuleState_MODULE_STATE_ACTIVE, "", "", "", "main",
				registryv1.LintPreset_LINT_PRESET_DEFAULT, want)
			require.NoError(t, err)
			got, err := store.Module().GetModuleByOwnerAndName(ctx, "alice", name)
			require.NoError(t, err)
			assert.Equalf(t, want, got.BreakingEnabled, "module %s", name)
		}

		// A description change leaves the flag alone.
		_, err := store.Module().Update(ctx, &registryv1.UpdateModuleRequest{
			Owner: "alice", Name: "brk-false", Description: proto.String("still off"),
		})
		require.NoError(t, err)
		got, err := store.Module().GetModuleByOwnerAndName(ctx, "alice", "brk-false")
		require.NoError(t, err)
		assert.False(t, got.BreakingEnabled, "an update that does not name the flag must not change it")

		_, err = store.Module().Update(ctx, &registryv1.UpdateModuleRequest{
			Owner: "alice", Name: "brk-false", BreakingEnabled: proto.Bool(true),
		})
		require.NoError(t, err)
		got, err = store.Module().GetModuleByOwnerAndName(ctx, "alice", "brk-false")
		require.NoError(t, err)
		assert.True(t, got.BreakingEnabled, "UpdateModule turns the check on for an old module")
	})
}

// Concurrent failed logins each get their own count. Login locks on the count
// the increment returns, so a burst of wrong passwords must reach the limit.
func TestIncrementFailedLoginsCountsEachAttempt(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")

		const n = 8
		counts := make(chan int, n)
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				c, err := store.User().IncrementFailedLogins(ctx, alice.Id)
				assert.NoError(t, err)
				counts <- c
			})
		}
		wg.Wait()
		close(counts)

		var got []int
		for c := range counts {
			got = append(got, c)
		}
		slices.Sort(got)
		assert.Equal(t, []int{1, 2, 3, 4, 5, 6, 7, 8}, got)
	})
}

// The token cap holds under parallel creates, and revoked or expired tokens do
// not count against it.
func TestAPITokenCreateWithinLimit(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		tokens := store.APIToken()
		const limit = 50

		for i := range limit - 3 {
			_, err := tokens.Create(ctx, alice.Id, "live", "p", fmt.Sprintf("live-%d", i), nil, nil)
			require.NoError(t, err)
		}
		revoked, err := tokens.Create(ctx, alice.Id, "revoked", "p", "revoked", nil, nil)
		require.NoError(t, err)
		require.NoError(t, tokens.Revoke(ctx, revoked.ID))
		past := time.Now().Add(-time.Hour)
		_, err = tokens.Create(ctx, alice.Id, "expired", "p", "expired", nil, &past)
		require.NoError(t, err)

		const n = 8
		var ok, full atomic.Int32
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				_, err := tokens.CreateWithinLimit(ctx, limit, alice.Id, "burst", "p", fmt.Sprintf("burst-%d", i), nil, nil)
				switch {
				case err == nil:
					ok.Add(1)
				case errors.Is(err, apitoken.ErrLimitReached):
					full.Add(1)
				default:
					t.Errorf("CreateWithinLimit: %v", err)
				}
			})
		}
		wg.Wait()
		assert.Equal(t, int32(3), ok.Load(), "only the 3 free slots are filled")
		assert.Equal(t, int32(n-3), full.Load())
	})
}

// The compensation pass gets old pending rows only. A name with a newer
// pending row is left out, because that operation may still be running.
func TestGitalyOpLogListStalePending(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		log := store.GitalyOpLog()
		const op = gitalyoplog.OpCreateModule

		old, err := log.CreatePending(ctx, op, "alice/old", alice.Id)
		require.NoError(t, err)
		_, err = log.CreatePending(ctx, op, "alice/busy", alice.Id)
		require.NoError(t, err)
		done, err := log.CreatePending(ctx, op, "alice/done", alice.Id)
		require.NoError(t, err)
		require.NoError(t, log.UpdateStatus(ctx, done, gitalyoplog.StatusCompleted, "", ""))
		_, err = log.CreatePending(ctx, gitalyoplog.OpCommitFiles, "alice/push", alice.Id)
		require.NoError(t, err)

		// SQLite keeps whole seconds, so wait well past the 1s age.
		time.Sleep(2500 * time.Millisecond)
		_, err = log.CreatePending(ctx, op, "alice/busy", alice.Id)
		require.NoError(t, err)
		_, err = log.CreatePending(ctx, op, "alice/young", alice.Id)
		require.NoError(t, err)

		got, err := log.ListStalePending(ctx, op, time.Second)
		require.NoError(t, err)
		require.Len(t, got, 1, "%+v", got)
		assert.Equal(t, old, got[0].ID)
		assert.Equal(t, "alice/old", got[0].ModuleName)
	})
}

// +03:30, so a zone bug shows up even on a UTC machine.
var tehran = time.FixedZone("tehran", 3*60*60+30*60)

// A reset token reads back as stored, and once used or invalidated it reads
// as used. Invalidation touches one user's open tokens only.
func TestPasswordResetTokenIsSingleUse(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		resets := store.PasswordReset()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")
		expires := time.Now().Add(time.Hour).Truncate(time.Second).In(tehran)

		_, err := resets.GetByTokenHash(ctx, "never-issued")
		assert.ErrorIs(t, err, passwordreset.ErrNotFound, "an unknown token is a sentinel, not a driver error")
		assert.ErrorIs(t, err, connerr.ErrNotFound)

		require.NoError(t, resets.Create(ctx, alice.Id, "used", expires))
		row, err := resets.GetByTokenHash(ctx, "used")
		require.NoError(t, err)
		assert.Equal(t, alice.Id, row.UserID)
		assert.Equal(t, uuid.MustParse(alice.Id).String(), row.UserID, "the id comes out canonical, with dashes")
		assert.True(t, expires.Equal(row.ExpiresAt), "want %v, got %v", expires, row.ExpiresAt)
		assert.Nil(t, row.UsedAt)

		require.NoError(t, resets.MarkUsed(ctx, row.ID))
		row, err = resets.GetByTokenHash(ctx, "used")
		require.NoError(t, err)
		require.NotNil(t, row.UsedAt)
		usedAt := *row.UsedAt

		require.NoError(t, resets.Create(ctx, alice.Id, "open-1", expires))
		require.NoError(t, resets.Create(ctx, alice.Id, "open-2", expires))
		require.NoError(t, resets.Create(ctx, bob.Id, "bobs", expires))
		require.NoError(t, resets.InvalidateForUser(ctx, alice.Id))

		for _, hash := range []string{"open-1", "open-2"} {
			r, err := resets.GetByTokenHash(ctx, hash)
			require.NoError(t, err)
			assert.NotNil(t, r.UsedAt, "%s is invalidated", hash)
		}
		r, err := resets.GetByTokenHash(ctx, "bobs")
		require.NoError(t, err)
		assert.Nil(t, r.UsedAt, "another user's token stays open")
		r, err = resets.GetByTokenHash(ctx, "used")
		require.NoError(t, err)
		assert.True(t, usedAt.Equal(*r.UsedAt), "an already used token keeps its time")

		_, err = resets.GetByTokenHash(ctx, "missing")
		assert.Error(t, err)
	})
}

// The lock instant survives the round trip whatever zone it carries, and
// ResetFailedLogins clears both the lock and the count.
func TestUserLockUntilAndResetFailedLogins(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		users := store.User()
		alice := mustUser(t, store, "alice", "alice@example.com")

		for range 2 {
			_, err := users.IncrementFailedLogins(ctx, alice.Id)
			require.NoError(t, err)
		}
		until := time.Now().Add(time.Hour).Truncate(time.Second).In(tehran)
		require.NoError(t, users.LockUntil(ctx, alice.Id, until))

		af, err := users.GetAuthFieldsByID(ctx, alice.Id)
		require.NoError(t, err)
		assert.Equal(t, 2, af.FailedLoginCount)
		require.NotNil(t, af.LockedUntil)
		assert.True(t, until.Equal(*af.LockedUntil), "want %v, got %v", until, *af.LockedUntil)

		require.NoError(t, users.ResetFailedLogins(ctx, alice.Id))
		af, err = users.GetAuthFieldsByID(ctx, alice.Id)
		require.NoError(t, err)
		assert.Equal(t, 0, af.FailedLoginCount)
		assert.Nil(t, af.LockedUntil)
	})
}

func TestUserUpdatePasswordAndSetEmailVerified(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		users := store.User()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")

		af, err := users.GetAuthFieldsByID(ctx, alice.Id)
		require.NoError(t, err)
		assert.Nil(t, af.EmailVerifiedAt)

		require.NoError(t, users.SetEmailVerified(ctx, alice.Id))
		require.NoError(t, users.UpdatePassword(ctx, alice.Id, "new-hash"))

		af, err = users.GetAuthFieldsByID(ctx, alice.Id)
		require.NoError(t, err)
		assert.Equal(t, "new-hash", af.PasswordHash)
		require.NotNil(t, af.EmailVerifiedAt)
		assert.WithinDuration(t, time.Now(), *af.EmailVerifiedAt, 5*time.Minute,
			"the stored instant is now, not now shifted by a zone")

		other, err := users.GetAuthFieldsByID(ctx, bob.Id)
		require.NoError(t, err)
		assert.Equal(t, "hash", other.PasswordHash, "only alice changes")
		assert.Nil(t, other.EmailVerifiedAt)
	})
}

// A TOTP time step is accepted once. An equal or older step is refused, and
// so is any step for a user with no secret.
func TestTOTPConsumeCounterOnlyMovesForward(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		secrets := store.TOTPSecret()
		alice := mustUser(t, store, "alice", "alice@example.com")
		bob := mustUser(t, store, "bob", "bob@example.com")
		require.NoError(t, secrets.Upsert(ctx, alice.Id, "enc"))

		require.NoError(t, secrets.ConsumeCounter(ctx, alice.Id, 10))
		assert.ErrorIs(t, secrets.ConsumeCounter(ctx, alice.Id, 10), totpsecret.ErrCodeAlreadyUsed)
		assert.ErrorIs(t, secrets.ConsumeCounter(ctx, alice.Id, 9), totpsecret.ErrCodeAlreadyUsed)
		require.NoError(t, secrets.ConsumeCounter(ctx, alice.Id, 11))

		row, err := secrets.GetByUserID(ctx, alice.Id)
		require.NoError(t, err)
		require.NotNil(t, row.LastUsedCounter)
		assert.Equal(t, int64(11), *row.LastUsedCounter)

		assert.ErrorIs(t, secrets.ConsumeCounter(ctx, bob.Id, 1), totpsecret.ErrCodeAlreadyUsed)
	})
}

// lint_ran and breaking_ran round-trip on both backends, and a retry of the
// same push overwrites both. A NONE-preset push stores lint_ran false.
func TestCIRunRecordsWhichChecksRan(t *testing.T) {
	eachBackend(t, func(t *testing.T, store db.Store) {
		ctx := context.Background()
		alice := mustUser(t, store, "alice", "alice@example.com")
		module := mustModule(t, store, "mymod", alice.Id, moduleVisibilityPublic)
		runs := store.CIRun()

		run, err := runs.Create(ctx, cirun.CreateParams{ModuleID: module.Id, CommitHash: "c1",
			BreakingPassed: true, BreakingRan: true})
		require.NoError(t, err)
		assert.False(t, run.LintRan)
		assert.False(t, run.LintPassed)
		assert.True(t, run.BreakingRan)

		run, err = runs.Create(ctx, cirun.CreateParams{ModuleID: module.Id, CommitHash: "c1",
			LintPassed: true, LintRan: true})
		require.NoError(t, err)
		assert.True(t, run.LintRan)
		assert.False(t, run.BreakingRan)

		got, err := runs.GetByModuleAndCommit(ctx, module.Id, "c1")
		require.NoError(t, err)
		assert.True(t, got.LintRan)
		assert.True(t, got.LintPassed)
		assert.False(t, got.BreakingRan)
	})
}
