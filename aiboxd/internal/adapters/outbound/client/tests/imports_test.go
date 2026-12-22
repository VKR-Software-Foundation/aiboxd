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

// allowedClientImports is the closed per-directory dependency DAG for the
// client slice. Every production directory under
// internal/adapters/outbound/client (the root facade and each subpackage) may
// import only the standard library plus the own-client-subtree paths listed
// here; anything else — any other aiboxd package, the daemon, a third-party
// module — is a failure. Keeping each list closed also pins the one-way
// direction: wire <- transport <- {sandbox, snapshot, command, files} <- root.
var allowedClientImports = map[string][]string{
	".": {
		"aiboxd/internal/adapters/outbound/client/command",
		"aiboxd/internal/adapters/outbound/client/files",
		"aiboxd/internal/adapters/outbound/client/sandbox",
		"aiboxd/internal/adapters/outbound/client/snapshot",
		"aiboxd/internal/adapters/outbound/client/transport",
		"aiboxd/internal/adapters/outbound/client/wire",
	},
	"wire":      {},
	"transport": {"aiboxd/internal/adapters/outbound/client/wire"},
	"sandbox": {
		"aiboxd/internal/adapters/outbound/client/transport",
		"aiboxd/internal/adapters/outbound/client/wire",
	},
	"snapshot": {
		"aiboxd/internal/adapters/outbound/client/transport",
		"aiboxd/internal/adapters/outbound/client/wire",
	},
	"command": {
		"aiboxd/internal/adapters/outbound/client/transport",
		"aiboxd/internal/adapters/outbound/client/wire",
	},
	"files": {"aiboxd/internal/adapters/outbound/client/transport"},
}

// TestClientImportsOnlyTheStandardLibrary is the architectural guard for the
// client slice, and it is STRICTER than every sibling guard in this tree: the
// client slice may import the standard library and its own subpackages — and
// NOTHING else.
//
// # Why so strict
//
// The client's whole value is being an INDEPENDENT reading of the wire. It
// duplicates the daemon's DTOs on purpose (see the package comment in
// client/doc.go): a client that imported internal/adapters/inbound/daemon could
// not notice the daemon changing, because the two would have changed together.
// The same rule rules out every other aiboxd package — a client that reached
// into internal/domain/sandbox or internal/shared/kernel would compile through
// a change to the contract those packages already express.
//
// So the list is not "allowed aiboxd slices"; it is the client's own subtree
// only, and each directory names which of those subpackages it may import.
// Anything with a dot in its first path element is a third-party module and is
// refused for the same reason. TestClientDependsOnNoAiboxdPackage below checks
// the same property through the build graph, which is the half this source-level
// scan cannot see (a transitive dependency it never names).
func TestClientImportsOnlyTheStandardLibrary(t *testing.T) {
	root := ".."
	fset := token.NewFileSet()
	// seen maps an import path to the "dir/file.go" sites (or "file.go" at the
	// root) that import it.
	seen := map[string][]string{}
	filesByDir := map[string]int{}
	dirsFound := map[string]bool{}

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "tests" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		relDir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		relDir = filepath.ToSlash(relDir)
		dirsFound[relDir] = true
		filesByDir[relDir]++
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		site := name
		if relDir != "." {
			site = relDir + "/" + name
		}
		for _, imp := range f.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", site, imp.Path.Value, err)
			}
			seen[importPath] = append(seen[importPath], site)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk client dirs: %v", err)
	}

	// A walk that found nothing would pass vacuously, so it is fatal: the files
	// moved to internal/adapters/outbound/client during P5, and if this directory
	// is the wrong one the guard must say so rather than report a clean tree.
	files := 0
	for _, n := range filesByDir {
		files += n
	}
	if files == 0 {
		t.Fatal("no non-test Go files found under internal/adapters/outbound/client; the guard would pass on nothing")
	}

	const self = "aiboxd/internal/adapters/outbound/client"

	// Every production directory must have a closed allow-list entry, every
	// entry must name a directory with production files, and every allow-list
	// path must be one of the client's own subpackages.
	for dir := range dirsFound {
		if _, ok := allowedClientImports[dir]; !ok {
			t.Errorf("client directory %q has no entry in allowedClientImports; add a closed allow-list for it", dir)
		}
	}
	for dir, allowed := range allowedClientImports {
		if !dirsFound[dir] {
			t.Errorf("allowedClientImports has stale entry %q: no production Go files found there", dir)
		}
		for _, p := range allowed {
			if p == self || !strings.HasPrefix(p, self+"/") {
				t.Errorf("allowedClientImports[%q] permits %q; allow-lists may name only the client's own subpackages", dir, p)
			}
		}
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
		// The mirror of the rule: the client must not have grown back an import
		// of the server it talks to. Named separately so the failure says which
		// direction was violated.
		if path == "aiboxd/internal/adapters/inbound/daemon" || strings.HasPrefix(path, "aiboxd/internal/adapters/inbound/daemon/") {
			t.Errorf("client imports %q (in %v); the client must not share the daemon's types — that is what makes a wire change visible",
				path, seen[path])
			continue
		}
		if path == self {
			t.Errorf("a client subpackage imports the slice root %q (in %v); the root is a facade over the subpackages and the dependency direction is one-way",
				path, seen[path])
			continue
		}
		if !strings.HasPrefix(path, self+"/") {
			t.Errorf("client imports %q (in %v); the client may import the standard library and its own subpackages only — it duplicates the wire types instead of sharing them",
				path, seen[path])
			continue
		}
		for _, site := range seen[path] {
			dir, _, hasDir := strings.Cut(site, "/")
			if !hasDir {
				dir = "."
			}
			allowed := allowedClientImports[dir]
			ok := false
			for _, a := range allowed {
				if a == path {
					ok = true
					break
				}
			}
			if !ok {
				t.Errorf("%s imports %q; its closed allow-list permits only %v", site, path, allowed)
			}
		}
	}
}

// isStdlib reports whether an import path is a standard-library package.
//
// The test is the one the Go toolchain itself uses: a standard library path has
// no dot in its FIRST element ("net/http" and "encoding/json" qualify,
// "example.com/x" and "aiboxd/internal/adapters/outbound/client" do not). It is
// written out here rather than imported from internal/adapters/inbound/daemon's
// okImport because the client may not import the daemon.
func isStdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// TestClientDependsOnNoAiboxdPackage is the half the source scan cannot see.
//
// `go list -deps` follows the whole graph, so a package that is only reachable
// through a dependency is caught here too. It is the machine-checked form of
// the DoD line "go list -deps ./internal/adapters/outbound/client contains no
// aiboxd/ package outside the client slice", which would otherwise be an
// operator remembering to run it.
//
// The client's own slice root and its subpackages are the only aiboxd paths
// allowed; every other aiboxd path is a failure.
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
		if dep == self || dep == "aiboxd" || strings.HasPrefix(dep, self+"/") {
			continue
		}
		if strings.HasPrefix(dep, "aiboxd/") || dep == "aiboxd" {
			t.Errorf("client depends on %q; the client's only dependencies are the standard "+
				"library and its own subpackages", dep)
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
