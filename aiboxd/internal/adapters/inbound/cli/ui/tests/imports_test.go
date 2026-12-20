package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestCLIUIIsALeafRenderer is the architectural guard for the shared renderer.
//
// internal/adapters/inbound/cli/ui renders the manual pages, the tables, the key/value blocks and the
// progress lines for BOTH binaries. It is the bottom of the CLI stack: a renderer
// that imported a command, a config loader or an adapter would make the layout
// depend on what it is laying out, and the two binaries could then print two
// different shapes of the same document.
//
// The check is a CLOSED allow-list of the standard library plus golang.org/x/sys's
// unix package (the one third-party import, for the terminal check).
func TestCLIUIIsALeafRenderer(t *testing.T) {
	allowed := map[string]bool{
		"fmt":          true,
		"flag":         true,
		"io":           true,
		"os":           true,
		"strings":      true,
		"sync":         true,
		"unicode":      true,
		"unicode/utf8": true,
	}
	thirdParty := map[string]bool{
		"golang.org/x/sys/unix": true,
	}
	forbidden := map[string]bool{
		"os/exec":    true,
		"net":        true,
		"net/http":   true,
		"aiboxd/cmd": true,
	}

	dir := dirOf(t)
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
		if thirdParty[path] {
			continue
		}
		if strings.Contains(path, ".") {
			t.Errorf("cli/ui imports %q in %v, which is outside the closed allow-list "+
				"(standard library + golang.org/x/sys/unix)", path, seen[path])
			continue
		}
		if !allowed[path] {
			t.Errorf("cli/ui imports %q in %v, which is not in the allowed set %v",
				path, seen[path], sortedKeys(allowed))
		}
	}
}

// dirOf finds the renderer's own directory from THIS file's path, so the guard
// walks the package it claims to walk no matter how deep internal/adapters/inbound/cli/ui sits. A
// relative "../.." would silently depend on the nesting depth: one level too deep
// and the walk finds nothing, which the vacuous-walk check below catches but a
// hand-counted prefix is exactly the kind of thing that drifts.
func dirOf(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this test, so the walk would guess")
	}
	return filepath.Dir(filepath.Dir(file))
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
