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

// TestFakeImportsOnlyTheContextsItImpersonates is the architectural guard for
// this slice, and it states the ONE rule that makes internal/adapters/outbound/fake different from
// every other slice: internal/adapters/outbound/fake is the production in-memory
// backend, and the fakes are allowed to reach every context, because their
// whole job is to stand in for each of those contexts' ports at once.
//
// That makes a closed allow-list MORE important here, not less. A fake that
// grew an import nobody considered — an adapter, a command package, a daemon
// client — would stop being a double and start being a second implementation of
// a path it is meant to observe. The list below is the set of contexts whose
// ports the fakes implement, and nothing else is welcome.
//
// The library imports are closed too: crypto/sha256 and path/filepath are here
// because the fake mints deterministic ids and paths that an assertion can
// predict; a new stdlib import (os/exec, net) means the fake started doing real
// I/O, which is the one thing a double must never do.
//
// This package carries no build tag and is compiled into cmd/aiboxd, so the
// check runs on the daemon's own dependency graph, not on a test-only view.
func TestFakeImportsOnlyTheContextsItImpersonates(t *testing.T) {
	allowed := map[string]bool{
		"context":       true,
		"crypto/sha256": true,
		"fmt":           true,
		"path/filepath": true,
		"strconv":       true,
		"sync":          true,
		"time":          true,
	}
	// sliceImports are the module's own contexts the fakes impersonate. Every one
	// of these appears as an interface or a value type the fake implementer
	// returns, which is exactly why the set is broad.
	sliceImports := map[string]bool{
		"aiboxd/internal/domain/command":  true,
		"aiboxd/internal/shared/image":    true,
		"aiboxd/internal/shared/kernel":   true,
		"aiboxd/internal/domain/sandbox":  true,
		"aiboxd/internal/domain/snapshot": true,
	}
	// These are the directions the fakes must never grow toward: an adapter (a
	// fake must not build on the real thing it replaces), a use case, or the CLI.
	forbidden := map[string]bool{
		"aiboxd/cmd": true,
		"os/exec":    true,
		"net":        true,
		"net/http":   true,
		"syscall":    true,
	}

	// No shim at the old testkit home and none at the earlier adapter home:
	// a shim beside the new path would be a second import path to the same fakes.
	oldTestkit := filepath.Join("internal", "testkit", "fake")
	if _, err := os.Stat(filepath.Join("..", "..", "..", "..", "testkit", "fake")); !os.IsNotExist(err) {
		t.Errorf("%s exists again; the fakes live at internal/adapters/outbound/fake", oldTestkit)
	}
	oldAdapter := filepath.Join("internal", "adapters", "fake")
	if _, err := os.Stat(filepath.Join("..", "..", "..", "..", "adapters", "fake")); !os.IsNotExist(err) {
		t.Errorf("%s exists again; the fakes live at internal/adapters/outbound/fake", oldAdapter)
	}

	// The package is the parent directory; this test lives in tests/.
	dir := filepath.Join("..")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", name, imp.Path.Value, err)
			}
			seen[path] = append(seen[path], name)
		}
	}
	if len(seen) == 0 {
		t.Fatal("found no imports at all: the walk is looking in the wrong directory, so it would pass vacuously")
	}

	var imports []string
	for path := range seen {
		imports = append(imports, path)
	}
	sort.Strings(imports)

	for _, path := range imports {
		if forbidden[path] {
			t.Errorf("forbidden import %q in %v", path, seen[path])
			continue
		}
		if sliceImports[path] {
			continue
		}
		if strings.Contains(path, ".") {
			t.Errorf("fake imports %q in %v, which is outside the closed allow-list "+
				"(stdlib + the contexts the fakes impersonate)", path, seen[path])
			continue
		}
		if !allowed[path] {
			t.Errorf("fake imports %q in %v, which is not in the allowed set %v",
				path, seen[path], sortedKeys(allowed))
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
