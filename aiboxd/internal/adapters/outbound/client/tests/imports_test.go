package tests

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestClientImportsOnlyTheStandardLibrary is the architectural guard for the
// client slice, and it is STRICTER than every sibling guard in this tree: the
// client may import the standard library and NOTHING else.
//
// # Why so strict
//
// The client's whole value is being an INDEPENDENT reading of the wire. It
// duplicates the daemon's DTOs on purpose (see the package comment in
// client/client.go): a client that imported internal/adapters/inbound/daemon could not notice the
// daemon changing, because the two would have changed together. The same rule
// rules out every other aiboxd package — a client that reached into
// internal/domain/sandbox or internal/shared/kernel would compile through a change to the
// contract those packages already express.
//
// So the list is not "allowed aiboxd slices"; it is the empty set. Anything with
// a dot in its first path element is a third-party module and is refused for the
// same reason. TestClientDependsOnNoAiboxdPackage below checks the same property
// through the build graph, which is the half this source-level scan cannot see
// (a transitive dependency it never names).
func TestClientImportsOnlyTheStandardLibrary(t *testing.T) {
	dir := filepath.Join("..")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}

	fset := token.NewFileSet()
	seen := map[string][]string{}
	files := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		path := filepath.Join(dir, name)
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range f.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", name, imp.Path.Value, err)
			}
			seen[importPath] = append(seen[importPath], name)
		}
	}
	// A walk that found nothing would pass vacuously, so it is fatal: the files
	// moved to internal/adapters/outbound/client during P5, and if this directory is the wrong one
	// the guard must say so rather than report a clean tree.
	if files == 0 {
		t.Fatal("no non-test Go files found in internal/client; the guard would pass on nothing")
	}

	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	for _, path := range paths {
		if isStdlib(path) {
			continue
		}
		t.Errorf("internal/client imports %q (in %v); the client may import the standard "+
			"library only — it duplicates the wire types instead of sharing them",
			path, seen[path])
	}

	// The mirror of the rule: the client must not have grown back an import of
	// the server it talks to. Named separately so the failure says which
	// direction was violated.
	for _, path := range paths {
		if path == "aiboxd/internal/adapters/inbound/daemon" || strings.HasPrefix(path, "aiboxd/internal/adapters/inbound/daemon/") {
			t.Errorf("internal/client imports %q; the client must not share the daemon's "+
				"types — that is what makes a wire change visible", path)
		}
	}
}

// isStdlib reports whether an import path is a standard-library package.
//
// The test is the one the Go toolchain itself uses: a standard library path has
// no dot in its FIRST element ("net/http" and "encoding/json" qualify,
// "example.com/x" and "aiboxd/internal/adapters/outbound/client" do not). It is written out here
// rather than imported from internal/adapters/inbound/daemon's okImport because the client may
// not import the daemon.
func isStdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// TestClientDependsOnNoAiboxdPackage is the half the source scan cannot see.
//
// `go list -deps` follows the whole graph, so a package that is only reachable
// through a dependency is caught here too. It is the machine-checked form of
// the DoD line "go list -deps ./internal/adapters/outbound/client contains no aiboxd/ package",
// which would otherwise be an operator remembering to run it.
//
// The daemon package itself is the one aiboxd path that would ever appear
// (aiboxd/internal/adapters/outbound/client), and it is excluded because it IS the package under
// test; every other aiboxd path is a failure.
func TestClientDependsOnNoAiboxdPackage(t *testing.T) {
	// The package under test is the PARENT directory: this test lives in
	// internal/adapters/outbound/client/tests, so "." would ask about the tests' own package.
	cmd := exec.Command("go", "list", "-deps", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps ..: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list -deps returned nothing; the guard would pass on nothing")
	}

	const self = "aiboxd/internal/adapters/outbound/client"
	for _, dep := range deps {
		if dep == self || dep == "aiboxd" {
			continue
		}
		if strings.HasPrefix(dep, "aiboxd/") || dep == "aiboxd" {
			t.Errorf("internal/client depends on %q; the client's only dependency is the "+
				"standard library", dep)
		}
	}

	// A go list that silently listed nothing but stdlib would still be a valid
	// tree, so prove the walk actually saw the client's own package.
	found := false
	for _, dep := range deps {
		if dep == self {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("go list -deps did not report %q itself; the output is not what this "+
			"test thinks it is:\n%s", self, strings.Join(deps, "\n"))
	}
}
