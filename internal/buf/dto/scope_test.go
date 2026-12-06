package dto_test

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// bufMessagePrefix is where the buf message packages live. The connectrpc
// packages under it hold service stubs, not messages, so they are skipped.
const bufMessagePrefix = "buf.build/gen/go/bufbuild/"

// TestBufMessagesAreBuiltOnlyInDTO fails when code outside this package builds
// a buf message. exhaustruct only checks this package, so a message built
// anywhere else misses a field without anyone noticing.
//
// It finds a composite literal, new(), make() of values, a var of a value
// type, or a local type name, for a type from a buf message package. Test
// files are skipped: they build requests and fixtures.
//
// shortcut: generics (new(T) with T a buf type) and proto.Clone get past it.
// None exist outside dto today; switch to go/types if one appears.
func TestBufMessagesAreBuiltOnlyInDTO(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	skip := map[string]bool{
		filepath.Join(root, "internal", "buf", "dto"): true,
		filepath.Join(root, "api", "gen"):             true,
		filepath.Join(root, "frontend"):               true,
	}

	names := map[string]string{} // import path to package name
	var found []string

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skip[path] || (path != root && strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		found = append(found, bufLiterals(t, root, path, names)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(found) > 0 {
		t.Errorf("build these buf messages in internal/buf/dto instead:\n%s",
			strings.Join(found, "\n"))
	}
}

// bufLiterals returns file:line for each buf message the file builds.
func bufLiterals(t *testing.T, root, path string, names map[string]string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}

	bufPkgs := map[string]bool{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if !strings.HasPrefix(p, bufMessagePrefix) || strings.Contains(p, "/connectrpc/") {
			continue
		}
		name := ""
		if imp.Name != nil {
			name = imp.Name.Name
		} else {
			name = packageName(t, root, p, names)
		}
		if name == "." {
			rel, _ := filepath.Rel(root, path)
			return []string{rel + ": dot import of " + p}
		}
		bufPkgs[name] = true
	}
	if len(bufPkgs) == 0 {
		return nil
	}

	isBuf := func(e ast.Expr) bool {
		for {
			switch x := e.(type) {
			case *ast.StarExpr:
				e = x.X
			case *ast.ArrayType:
				e = x.Elt
			case *ast.MapType:
				e = x.Value
			case *ast.SelectorExpr:
				id, ok := x.X.(*ast.Ident)
				return ok && bufPkgs[id.Name]
			default:
				return false
			}
		}
	}

	// isBufValue is a buf type used by value, not through a pointer.
	isBufValue := func(e ast.Expr) bool {
		_, ok := e.(*ast.SelectorExpr)
		return ok && isBuf(e)
	}

	var out []string
	report := func(n ast.Node) {
		rel, _ := filepath.Rel(root, path)
		out = append(out, rel+":"+strconv.Itoa(fset.Position(n.Pos()).Line))
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if x.Type == nil || !isBuf(x.Type) {
				return true
			}
			// An empty slice or map of buf messages builds no message.
			switch x.Type.(type) {
			case *ast.ArrayType, *ast.MapType:
				if len(x.Elts) == 0 {
					return true
				}
			}
			report(x)
		case *ast.CallExpr:
			id, ok := x.Fun.(*ast.Ident)
			if !ok || len(x.Args) == 0 {
				return true
			}
			if id.Name == "new" && isBuf(x.Args[0]) {
				report(x)
			}
			// make([]T, n) builds n messages. make([]*T, n) builds none.
			if a, ok := x.Args[0].(*ast.ArrayType); ok && id.Name == "make" && isBufValue(a.Elt) {
				report(x)
			}
		case *ast.ValueSpec:
			// var m T is a message, ready to fill in. var m *T is not.
			if x.Type != nil && isBufValue(x.Type) {
				report(x)
			}
		case *ast.TypeSpec:
			// A local name for a buf type would hide the literals above.
			if isBuf(x.Type) {
				report(x)
			}
		}
		return true
	})
	return out
}

// packageName finds the declared name of an import that has no alias. buf
// names its packages after the last two path parts, like modulev1, so the
// path alone does not say.
func packageName(t *testing.T, root, path string, names map[string]string) string {
	t.Helper()
	if n, ok := names[path]; ok {
		return n
	}
	pkg, err := build.Import(path, root, 0)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	names[path] = pkg.Name
	return pkg.Name
}
