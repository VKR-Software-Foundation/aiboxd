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

// TestConfigIsALeafOnTheStandardLibrary is the architectural guard for this slice.
//
// internal/shared/config is the ONE implementation of the -config file's TOML subset and
// of the flag > environment > file > default precedence. It sits BELOW every
// command, so it may reach only the standard library: a config package that
// imported a use case, an adapter or the CLI would make the precedence rule
// depend on the thing it configures.
//
// The check is a CLOSED allow-list, which is the only form that also fails on a
// NEW stdlib import nobody considered: os/exec is stdlib and wrong here, because a
// package that parses a settings file has no business starting a process.
func TestConfigIsALeafOnTheStandardLibrary(t *testing.T) {
	allowed := map[string]bool{
		"bufio":         true,
		"errors":        true,
		"flag":          true,
		"fmt":           true,
		"io":            true,
		"os":            true,
		"path":          true,
		"path/filepath": true,
		"sort":          true,
		"strconv":       true,
		"strings":       true,
	}
	// Explicitly forbidden even though they look innocuous: the directions this
	// slice must not grow back toward.
	forbidden := map[string]bool{
		"os/exec":                                true,
		"net":                                    true,
		"net/http":                               true,
		"syscall":                                true,
		"aiboxd/cmd":                             true,
		"aiboxd/internal/adapters/outbound/host": true,
	}

	dir := filepath.Join("..")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && strings.HasSuffix(name, "_test.go") && name != "export_test.go" {
			t.Errorf("%s/%s is a test file in a production directory; move it to tests/ as package tests",
				dir, name)
			continue
		}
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
		if strings.Contains(path, ".") {
			t.Errorf("config imports %q in %v, which is outside the closed allow-list "+
				"(standard library only)", path, seen[path])
			continue
		}
		if !allowed[path] {
			t.Errorf("config imports %q in %v, which is not in the allowed set %v",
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
