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

// TestImageImportsOnlyStdlibAndKernel is the architectural guard for this
// slice: the image slice may import the standard library and internal/shared/kernel,
// and nothing else.
//
// The kernel is on the list because ImageConfig.UserIDs takes the operator's
// UserGroupPolicy, which the kernel owns; that is the whole dependency. The
// dissolved packages (the old domain, ports and app) and every adapter must all
// be absent: each of them depended on THIS package (or on the domain that
// re-exported it), and an import back would be a cycle or a layering inversion.
// The sandbox slice depends on image too, which is the other reason this list is
// closed: firecracker and artifacts both derive their reach from image being a
// leaf (internal/adapters/outbound/runtime/firecracker/tests/imports_test.go pins that).
//
// The check is a CLOSED allow-list, the same shape internal/shared/kernel/tests and
// internal/domain/sandbox/tests use: a stdlib path must be named to pass, so a new
// import cannot slip in just by being stdlib.
func TestImageImportsOnlyStdlibAndKernel(t *testing.T) {
	allowed := map[string]bool{
		"errors":                        true,
		"fmt":                           true,
		"strings":                       true,
		"aiboxd/internal/shared/kernel": true,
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
		if !allowed[path] {
			t.Errorf("image imports %q, which is not in the allowed set %v (in %v)", path, sortedKeys(allowed), seen[path])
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
