package module

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registrypbv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db"
	commitdb "github.com/alipourhabibi/Hades/internal/hades/storage/db/commit"
	"github.com/alipourhabibi/Hades/internal/hades/storage/git/gogit"
	"github.com/alipourhabibi/Hades/utils/log"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// --- fakes ---

type fakeModuleStorage struct {
	modules []*registrypbv1.Module
	err     error
	// created is the module the last Create call was given.
	created *registrypbv1.Module
	// lastQuery is the query ListVisibleModules last got.
	lastQuery string
}

func (f *fakeModuleStorage) GetModulesByRefs(_ context.Context, _ ...*registrypbv1.ModuleRef) ([]*registrypbv1.Module, error) {
	return f.modules, f.err
}

func (f *fakeModuleStorage) ListVisibleModules(_ context.Context, _, query, _, _ string, _, _ int) ([]*registrypbv1.Module, error) {
	f.lastQuery = query
	return f.modules, f.err
}

func (f *fakeModuleStorage) GetModuleByOwnerAndName(_ context.Context, _, _ string) (*registrypbv1.Module, error) {
	if len(f.modules) == 0 {
		return nil, f.err
	}
	return f.modules[0], f.err
}

func (f *fakeModuleStorage) Create(_ context.Context, name, _ string, _ registrypbv1.ModuleVisibility, _ registrypbv1.ModuleState, _, _, _, _ string, lintPreset registrypbv1.LintPreset, breakingEnabled bool) (*registrypbv1.Module, error) {
	f.created = &registrypbv1.Module{Id: "mod-1", Name: name, LintPreset: lintPreset, BreakingEnabled: breakingEnabled}
	return f.created, nil
}

// fakeCommitDB accepts the seed commit. Other methods panic, since the
// create path does not call them.
type fakeCommitDB struct{ commitdb.Storage }

func (fakeCommitDB) Create(context.Context, uuid.UUID, string, string, string, registrypbv1.DigestType, string, string, string) error {
	return nil
}

// fakeUoW runs the function with no transaction.
type fakeUoW struct{}

func (fakeUoW) Do(ctx context.Context, fn db.TransactionFN, _ time.Duration) (interface{}, error) {
	return fn(ctx)
}

func (f *fakeModuleStorage) Update(_ context.Context, _ *registrypbv1.UpdateModuleRequest) (*registrypbv1.Module, error) {
	return nil, f.err
}

type fakeAuth struct{ err error }

func (f *fakeAuth) CheckReadAccess(_ context.Context, _ *identityv1.User, _ []*registrypbv1.Module) error {
	return f.err
}

func (f *fakeAuth) Can(_ context.Context, _ *constants.Policy) (*constants.CanResponse, error) {
	return &constants.CanResponse{Allowed: true}, nil
}

func (f *fakeAuth) ReloadPolicy() error { return nil }

// --- helpers ---

func newGetModulesServer(ms moduleStorage, auth authService) *Server {
	return &Server{moduleDBStorage: ms, authorization: auth, logger: log.DefaultLogger()}
}

func ctxWithUser(user *identityv1.User) context.Context {
	return context.WithValue(context.Background(), constants.ContextKeyUser, user)
}

var testUser = &identityv1.User{Id: "uid-1", Username: "alice"}

// --- tests ---

func TestGetModules_AnonymousAccess(t *testing.T) {
	s := newGetModulesServer(&fakeModuleStorage{}, &fakeAuth{})
	got, err := s.GetModules(context.Background(), nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestGetModules_StorageError(t *testing.T) {
	dbErr := errors.New("not found")
	s := newGetModulesServer(&fakeModuleStorage{err: dbErr}, &fakeAuth{})
	_, err := s.GetModules(ctxWithUser(testUser), []*registrypbv1.ModuleRef{{Owner: "alice", Module: "m"}})
	assert.ErrorIs(t, err, dbErr)
}

func TestGetModules_AccessDenied(t *testing.T) {
	authErr := errors.New("denied")
	s := newGetModulesServer(
		&fakeModuleStorage{modules: []*registrypbv1.Module{{Id: "m1"}}},
		&fakeAuth{err: authErr},
	)
	_, err := s.GetModules(ctxWithUser(testUser), []*registrypbv1.ModuleRef{{Owner: "alice", Module: "m"}})
	assert.ErrorIs(t, err, authErr)
}

func TestGetModules_Success(t *testing.T) {
	want := []*registrypbv1.Module{{Id: "m1", Name: "alice/repo"}}
	s := newGetModulesServer(&fakeModuleStorage{modules: want}, &fakeAuth{})
	got, err := s.GetModules(ctxWithUser(testUser), []*registrypbv1.ModuleRef{{Owner: "alice", Module: "repo"}})
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// Names are stored lowercase, so the query must reach storage lowercase and
// trimmed, or "Proto" would find nothing.
func TestListModules_QueryIsLowercased(t *testing.T) {
	ms := &fakeModuleStorage{}
	s := newGetModulesServer(ms, &fakeAuth{})
	_, err := s.ListModules(context.Background(), connect.NewRequest(&registrypbv1.ListModulesRequest{Query: "  Bufbuild/Proto "}))
	require.NoError(t, err)
	assert.Equal(t, "bufbuild/proto", ms.lastQuery)
}

// breaking_enabled was a plain bool, so a client that left it out
// made a module with the breaking check off.
func TestCreateModuleByName_BreakingEnabledDefault(t *testing.T) {
	cases := []struct {
		name string
		in   *bool
		want bool
	}{
		{"unset means on", nil, true},
		{"explicit true", proto.Bool(true), true},
		{"explicit false", proto.Bool(false), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms := &fakeModuleStorage{}
			gitStore := gogit.New(t.TempDir())
			s := &Server{
				logger:          log.DefaultLogger(),
				moduleDBStorage: ms,
				commitDBStorage: fakeCommitDB{},
				gitStorage:      gitStore,
				authorization:   &fakeAuth{},
				uow:             fakeUoW{},
			}

			resp, err := s.CreateModuleByName(ctxWithUser(testUser), connect.NewRequest(&registrypbv1.CreateModuleByNameRequest{
				Name:            "petapis",
				BreakingEnabled: tc.in,
			}))
			require.NoError(t, err)
			assert.Equal(t, tc.want, resp.Msg.Module.BreakingEnabled)
			require.NotNil(t, ms.created)
			assert.Equal(t, tc.want, ms.created.BreakingEnabled, "value stored")

			bufYAML, _, err := gitStore.GetFile(context.Background(), "alice/petapis", "main", "buf.yaml", 0)
			require.NoError(t, err)
			assert.Equal(t, tc.want, strings.Contains(string(bufYAML), "breaking:"), "buf.yaml:\n%s", bufYAML)
		})
	}
}
