// Package bufref turns a buf ResourceRef into what the Hades handlers take:
// a commit id, or a module whose head is wanted.
//
// GetCommits, Download and GetGraph all use it, so a ref means the same thing
// on each of them.
package bufref

import (
	"context"
	"errors"
	"fmt"

	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	identityv1 "github.com/alipourhabibi/Hades/api/gen/api/identity/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/constants"
	"github.com/alipourhabibi/Hades/internal/hades/server"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/resource"
	"github.com/alipourhabibi/Hades/utils/connerr"
	"github.com/google/uuid"
)

// TypeResolver says what kind of resource an id is.
type TypeResolver interface {
	ResolveType(ctx context.Context, id string) (resource.ResourceType, error)
}

// CommitGetter reads one commit by id.
type CommitGetter interface {
	GetCommitById(ctx context.Context, id string) (*registryv1.Commit, error)
}

// ModuleGetter reads modules by id or by owner and name.
type ModuleGetter interface {
	GetModulesByRefs(ctx context.Context, refs ...*registryv1.ModuleRef) ([]*registryv1.Module, error)
}

// ReadChecker says if the caller may read the modules.
type ReadChecker interface {
	CheckReadAccess(ctx context.Context, user *identityv1.User, modules []*registryv1.Module) error
}

// Target is one resolved ref. Exactly one field is set.
type Target struct {
	// CommitID is set when the ref names one commit.
	CommitID string
	// Module is set when the ref wants the head of a module.
	Module *registryv1.ModuleRef
}

// Resolver resolves buf refs. The zero value is not usable; use New.
type Resolver struct {
	types   TypeResolver
	commits CommitGetter
	modules ModuleGetter
	authz   ReadChecker
}

// New builds a Resolver. Tests pass fakes; a nil getter is fine as long as
// no ref needs it. A nil authz makes every name ref with a commit or label
// fail.
func New(types TypeResolver, commits CommitGetter, modules ModuleGetter, authz ReadChecker) *Resolver {
	return &Resolver{types: types, commits: commits, modules: modules, authz: authz}
}

// NewFromDeps builds a Resolver on the shared dependencies.
func NewFromDeps(deps *server.Dependencies) *Resolver {
	r := &Resolver{types: deps.ResourceDB, commits: deps.CommitDB, modules: deps.ModuleDB}
	// A nil *Server in an interface is not a nil interface, so only set it
	// when there is one.
	if deps.Authorization != nil {
		r.authz = deps.Authorization
	}
	return r
}

// Resolve turns one ResourceRef into a Target.
//
// A name ref follows the buf proto: an empty ref or label_name means the
// default label. ref is a commit id first, then a label name. Hades keeps
// one label per module, the default one, and it points at the head.
func (r *Resolver) Resolve(ctx context.Context, ref *modulev1.ResourceRef) (Target, error) {
	if id := ref.GetId(); id != "" {
		return r.resolveID(ctx, id)
	}

	name := ref.GetName()
	moduleRef := &registryv1.ModuleRef{Owner: name.GetOwner(), Module: name.GetModule()}
	label := name.GetLabelName()
	commitOrLabel := name.GetRef()
	if label == "" && commitOrLabel == "" {
		return Target{Module: moduleRef}, nil
	}

	// Read access first. A caller who may not read the module gets the same
	// NotFound as for the head, and no commit or label lookup runs.
	modules, err := r.modules.GetModulesByRefs(ctx, moduleRef)
	if err != nil {
		return Target{}, connerr.FromDB(err)
	}
	if len(modules) == 0 {
		return Target{}, connerr.NotFound("module not found")
	}
	if r.authz == nil {
		// Fail closed: without the check a ref would tell a stranger which
		// commits a private module has.
		return Target{}, connerr.Internal("ref resolver has no read access check")
	}
	user, _ := ctx.Value(constants.ContextKeyUser).(*identityv1.User)
	if err := r.authz.CheckReadAccess(ctx, user, modules); err != nil {
		return Target{}, err
	}
	module := modules[0]

	if commitOrLabel != "" {
		label = commitOrLabel
		if isCommitID(commitOrLabel) {
			cmt, err := r.commits.GetCommitById(ctx, commitOrLabel)
			switch {
			case err == nil && cmt.GetModuleId() == module.GetId():
				return Target{CommitID: cmt.GetId()}, nil
			case err == nil, errors.Is(err, connerr.ErrNotFound):
				// Not a commit of this module. A label may look like an id,
				// so try that.
			default:
				return Target{}, connerr.FromDB(err)
			}
		}
	}

	if label == defaultLabel(module) {
		return Target{Module: moduleRef}, nil
	}
	return Target{}, notFound(label, name)
}

func (r *Resolver) resolveID(ctx context.Context, id string) (Target, error) {
	rt, err := r.types.ResolveType(ctx, id)
	if err != nil {
		return Target{}, connerr.FromDB(err)
	}
	switch rt {
	case resource.ResourceTypeCommit:
		return Target{CommitID: id}, nil
	case resource.ResourceTypeModule:
		return Target{Module: &registryv1.ModuleRef{Id: id}}, nil
	default:
		return Target{}, connerr.Unimplemented("unknown resource type for id: " + id)
	}
}

// defaultLabel is the one label a module has. Rows made before the create
// path set default_label_name hold "", and their label is the branch.
func defaultLabel(m *registryv1.Module) string {
	if m.GetDefaultLabelName() != "" {
		return m.GetDefaultLabelName()
	}
	return m.GetDefaultBranch()
}

// isCommitID reports if s is a uuid in the dashed or the dashless form.
// uuid.Parse also takes braces and "urn:uuid:", which buf never sends.
func isCommitID(s string) bool {
	if len(s) != 32 && len(s) != 36 {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}

// notFound is one message for a missing commit and a missing label, so the
// reply does not say which one was tried.
func notFound(ref string, name *modulev1.ResourceRef_Name) error {
	return connerr.NotFound(fmt.Sprintf("no commit or label %q in %s/%s", ref, name.GetOwner(), name.GetModule()))
}
