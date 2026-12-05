// Tests for runProtoChecks. They need the buf CLI on PATH, like the tests in
// internal/proto/breaking.
package content

import (
	"context"
	"errors"
	"testing"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/config"
	commitdb "github.com/alipourhabibi/Hades/internal/hades/storage/db/commit"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/commitdep"
	"github.com/alipourhabibi/Hades/internal/proto/breaking"
	"github.com/alipourhabibi/Hades/internal/proto/lint"
	"github.com/alipourhabibi/Hades/utils/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
)

const checksProtoV1 = `syntax = "proto3";

package acme.v1;

// Widget is a test message.
message Widget {
  // id is the widget id.
  string id = 1;
  // name is the widget name.
  string name = 2;
}
`

// checksProtoV2 removes a field, which the FILE rules reject.
const checksProtoV2 = `syntax = "proto3";

package acme.v1;

// Widget is a test message.
message Widget {
  // id is the widget id.
  string id = 1;
}
`

func newChecksHandler() *Handler {
	return &Handler{
		protoLinter:     lint.New(""),
		breakingChecker: breaking.New(""),
		sdkConfig:       config.SDKConfig{LintEnabled: true, BreakingEnabled: true},
	}
}

// deps returns a prevDeps callback that gives files.
func deps(files ...*registryv1.File) func() []*registryv1.File {
	return func() []*registryv1.File { return files }
}

func protoFile(content string) *registryv1.File {
	return &registryv1.File{Path: "acme/v1/widget.proto", Content: []byte(content)}
}

func TestRunProtoChecks_Breaking(t *testing.T) {
	_, span := noop.NewTracerProvider().Tracer("test").Start(context.Background(), "test")
	readme := &registryv1.File{Path: "README.md", Content: []byte("")}

	t.Run("first push after the seed commit is not checked", func(t *testing.T) {
		// The seed commit has only README.md. buf fails on a module with no
		// .proto files, so this used to reject the first push to every module.
		res, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV1)}, []*registryv1.File{readme}, nil, deps(), "STANDARD", true)
		require.NoError(t, err)
		assert.True(t, res.ran)
		assert.False(t, res.breakingRan)
	})

	t.Run("compatible push runs the check and passes", func(t *testing.T) {
		res, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV1)}, []*registryv1.File{readme, protoFile(checksProtoV1)}, nil, deps(), "STANDARD", true)
		require.NoError(t, err)
		assert.True(t, res.breakingRan)
	})

	t.Run("breaking push is rejected", func(t *testing.T) {
		_, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV2)}, []*registryv1.File{protoFile(checksProtoV1)}, nil, deps(), "STANDARD", true)
		require.Error(t, err)
		// The real violation, not only the prefix. A compile error on either
		// side has the same prefix.
		assert.Contains(t, err.Error(), `Previously present field "2" with name "name"`)
	})

	t.Run("second push to a module with a dependency", func(t *testing.T) {
		// buf compiles the previous side as well, so it needs the deps too.
		// Without them the import does not resolve and a compatible push is
		// reported as breaking.
		dep := &registryv1.File{Path: "dep/v1/base.proto", Content: []byte(`syntax = "proto3";

package dep.v1;

// Base is a message from another module.
message Base {
  // id is the base id.
  string id = 1;
}
`)}
		user := func(extra string) *registryv1.File {
			return &registryv1.File{Path: "acme/v1/user.proto", Content: []byte(`syntax = "proto3";

package acme.v1;

import "dep/v1/base.proto";

// User is a test message.
message User {
  // base is from the dependency.
  dep.v1.Base base = 1;` + extra + `
}
`)}
		}
		res, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{user("\n  // name is new.\n  string name = 2;")},
			[]*registryv1.File{user("")},
			[]*registryv1.File{dep}, deps(dep), "STANDARD", true)
		require.NoError(t, err)
		assert.True(t, res.breakingRan)
	})

	t.Run("push that drops a dependency", func(t *testing.T) {
		// The previous version imported a dep this push no longer has. The
		// previous side must compile against its own deps, or the missing
		// import is reported as a breaking change.
		dep := &registryv1.File{Path: "dep/v1/note.proto", Content: []byte(`syntax = "proto3";

package dep.v1;

// Note is a message from another module.
message Note {
  // text is the note text.
  string text = 1;
}
`)}
		prev := &registryv1.File{Path: "acme/v1/widget.proto", Content: []byte(`syntax = "proto3";

package acme.v1;

import "dep/v1/note.proto";

// Widget is a test message.
message Widget {
  // id is the widget id.
  string id = 1;
}
`)}
		res, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV1)}, []*registryv1.File{prev},
			nil, deps(dep), "STANDARD", true)
		require.NoError(t, err)
		assert.True(t, res.breakingRan)
	})

	t.Run("a dep that changed is not this module's break", func(t *testing.T) {
		// A dep moved to a version that dropped a field. That is the dep's
		// change, and buf must not report it against this module.
		oldDep := &registryv1.File{Path: "dep/v1/note.proto", Content: []byte("syntax = \"proto3\";\n\npackage dep.v1;\n\n// Note is a note.\nmessage Note {\n  // text is the text.\n  string text = 1;\n}\n")}
		newDep := &registryv1.File{Path: "dep/v1/note.proto", Content: []byte("syntax = \"proto3\";\n\npackage dep.v1;\n\n// Note is a note.\nmessage Note {}\n")}
		res, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV1)}, []*registryv1.File{protoFile(checksProtoV1)},
			[]*registryv1.File{newDep}, deps(oldDep), "STANDARD", true)
		require.NoError(t, err)
		assert.True(t, res.breakingRan)
	})

	t.Run("own breaking change is caught when deps are present", func(t *testing.T) {
		dep := &registryv1.File{Path: "dep/v1/note.proto", Content: []byte("syntax = \"proto3\";\n\npackage dep.v1;\n\n// Note is a note.\nmessage Note {}\n")}
		_, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV2)}, []*registryv1.File{protoFile(checksProtoV1)},
			[]*registryv1.File{dep}, deps(dep), "STANDARD", true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `Previously present field "2" with name "name"`)
	})

	t.Run("a dep's buf.yaml does not change how the check reads the files", func(t *testing.T) {
		// Every module repo holds a buf.yaml. One with another module layout
		// made the previous side fail to compile, which reads as breaking.
		depYAML := &registryv1.File{Path: "buf.yaml", Content: []byte("version: v2\nmodules:\n  - path: elsewhere\n")}
		res, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV1)}, []*registryv1.File{protoFile(checksProtoV1)},
			[]*registryv1.File{depYAML}, deps(depYAML), "STANDARD", true)
		require.NoError(t, err)
		assert.True(t, res.breakingRan)
	})

	t.Run("module with the check off is not checked", func(t *testing.T) {
		res, err := newChecksHandler().runProtoChecks(context.Background(), span,
			[]*registryv1.File{protoFile(checksProtoV2)}, []*registryv1.File{protoFile(checksProtoV1)}, nil, deps(), "STANDARD", false)
		require.NoError(t, err)
		assert.False(t, res.breakingRan)
	})
}

func TestSameCommitIDs(t *testing.T) {
	dashed := "0428bcb7-056c-f72f-066d-b58196000c6b"
	dashless := "0428bcb7056cf72f066db58196000c6b"
	other := "11111111-2222-3333-4444-555555555555"
	assert.True(t, sameCommitIDs(nil, nil))
	assert.True(t, sameCommitIDs([]string{dashed}, []string{dashless}), "spelling does not matter")
	assert.True(t, sameCommitIDs([]string{dashed, other}, []string{other, dashless, dashless}), "order and repeats do not matter")
	assert.False(t, sameCommitIDs([]string{dashed}, []string{other}))
	assert.False(t, sameCommitIDs([]string{dashed}, nil))
}

func TestDepOnlyPaths(t *testing.T) {
	f := func(p string) *registryv1.File { return &registryv1.File{Path: p} }
	fs := func(ps ...string) []*registryv1.File {
		out := make([]*registryv1.File, 0, len(ps))
		for _, p := range ps {
			out = append(out, f(p))
		}
		return out
	}

	t.Run("a dep tree collapses to its top directory", func(t *testing.T) {
		got := depOnlyPaths(
			fs("google/api/http.proto", "google/api/annotations.proto", "google/type/date.proto", "google/buf.yaml"),
			fs("google/rpc/status.proto"),
			fs("acme/v1/widget.proto"), nil)
		assert.Equal(t, []string{"google"}, got)
	})

	t.Run("own files are never covered", func(t *testing.T) {
		got := depOnlyPaths(
			// acme/v1/dep.proto shares a directory with an own file, and
			// shared.proto is an own file on the previous side.
			fs("acme/v1/dep.proto", "acme/other/x.proto", "shared.proto", "top.proto"),
			nil,
			fs("acme/v1/widget.proto"),
			fs("shared.proto"))
		assert.Equal(t, []string{"acme/other", "acme/v1/dep.proto", "top.proto"}, got)
	})
}

// fakeCommitDep returns fixed edges as the closure.
type fakeCommitDep struct {
	commitdep.Storage
	edges []commitdep.Edge
	err   error
}

func (f fakeCommitDep) Closure(context.Context, []string) ([]string, []commitdep.Edge, error) {
	var ids []string
	for _, e := range f.edges {
		ids = append(ids, e.DepCommitID)
	}
	return ids, f.edges, f.err
}

// fakeCommitLookup fails every lookup.
type fakeCommitLookup struct{ commitdb.Storage }

func (fakeCommitLookup) GetCommitById(context.Context, string) (*registryv1.Commit, error) {
	return nil, commitdb.ErrNotFound
}

func TestPrevDepFiles(t *testing.T) {
	id := "0428bcb7-056c-f72f-066d-b58196000c6b"
	other := "11111111-2222-3333-4444-555555555555"
	prev := "99999999-8888-7777-6666-555555555555"
	current := []*registryv1.File{{Path: "dep/v1/a.proto"}}

	t.Run("same deps reuse this push's files", func(t *testing.T) {
		// The dep's own edge to another version is in the closure. It is not
		// one of the previous commit's deps, so it must not count.
		h := &Handler{commitDepDB: fakeCommitDep{edges: []commitdep.Edge{
			{CommitID: prev, DepCommitID: id},
			{CommitID: id, DepCommitID: other},
		}}, logger: log.DefaultLogger()}
		got := h.prevDepFiles(context.Background(), "99999999888877776666555555555555", []string{"0428bcb7056cf72f066db58196000c6b"}, current)
		assert.Equal(t, current, got)
	})

	t.Run("no previous commit uses this push's files", func(t *testing.T) {
		h := &Handler{commitDepDB: fakeCommitDep{err: errors.New("must not be called")}, logger: log.DefaultLogger()}
		assert.Equal(t, current, h.prevDepFiles(context.Background(), "", nil, current))
	})

	t.Run("previous deps gone falls back to this push's files", func(t *testing.T) {
		h := &Handler{
			commitDepDB: fakeCommitDep{edges: []commitdep.Edge{{CommitID: prev, DepCommitID: id}}},
			commitDB:    fakeCommitLookup{},
			logger:      log.DefaultLogger(),
		}
		assert.Equal(t, current, h.prevDepFiles(context.Background(), prev, nil, current))
	})

	t.Run("previous commit had no deps", func(t *testing.T) {
		h := &Handler{commitDepDB: fakeCommitDep{}, logger: log.DefaultLogger()}
		assert.Empty(t, h.prevDepFiles(context.Background(), prev, []string{id}, current))
	})
}
