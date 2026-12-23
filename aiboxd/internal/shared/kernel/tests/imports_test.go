package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestKernelImportsOnlyStdlib is the architectural guard for this slice: the
// kernel is the bottom of the tree, so every import it makes is one no other
// slice can take away. A comment cannot enforce that, so this reads the
// package's own non-test source.
//
// The check is a CLOSED allow-list: a stdlib path must be named here to pass,
// rather than being waved through for having no dot in its first element. It is
// the form every sibling slice's imports_test.go uses (internal/shared/image/tests,
// internal/domain/sandbox/tests, …), and it is the only one that also fails on a NEW
// stdlib import nobody considered — context and os/exec are both stdlib and both
// wrong here.
func TestKernelImportsOnlyStdlib(t *testing.T) {
	allowed := map[string]bool{
		"errors":  true,
		"fmt":     true,
		"strconv": true,
		"strings": true,
		// time is the parameter of SnapshotExpired, the ONE expiry rule the
		// snapshot registry, its reaper and its delete all ask. It is a
		// value-object rule over a deadline, so it belongs beside the id and
		// charset rules rather than in a slice that would have to own a fact
		// both slices state. Nothing here forms or compares a clock: no time.Now,
		// no elapsed arithmetic — the caller supplies now, because the registry
		// owns the slice's clock.
		"time": true,
	}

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
	if files == 0 {
		t.Fatal("no non-test Go files found; the guard would pass on nothing")
	}

	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	for _, path := range paths {
		// Any module path — ours or a third party — has a dot in its first
		// element, and the kernel may import neither.
		if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") {
			t.Errorf("kernel imports non-stdlib package %q in %v", path, seen[path])
			continue
		}
		if !allowed[path] {
			t.Errorf("kernel imports %q, which is not in the allowed set %v", path, sortedKeys(allowed))
		}
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
