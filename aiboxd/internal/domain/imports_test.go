package domain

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

// TestDomainImportsOnlyStdlibAndAllowed is the architectural guard: the domain
// must not reach for context, process execution, networking, or the ports
// package. A comment cannot enforce that, so this test reads the package's own
// source. It also catches a domain file that starts depending on a sibling
// package by accident.
func TestDomainImportsOnlyStdlibAndAllowed(t *testing.T) {
	allowed := map[string]bool{
		"errors":        true,
		"fmt":           true,
		"strings":       true,
		"strconv":       true,
		"testing":       true,
		"go/parser":     true,
		"go/token":      true,
		"os":            true,
		"path/filepath": true,
		"sort":          true,
		"reflect":       true,
		"sync":          true,
		"time":          true,
	}
	// These are explicitly forbidden even if they look innocuous.
	forbidden := map[string]bool{
		"context":                  true,
		"os/exec":                  true,
		"net":                      true,
		"net/http":                 true,
		"syscall":                  true,
		"aiboxd/internal/ports":    true,
		"aiboxd/internal/app":      true,
		"aiboxd/internal/adapters": true,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, parser.ImportsOnly)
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
		if strings.Contains(path, ".") && !strings.HasPrefix(path, "go/") {
			t.Errorf("domain imports non-stdlib package %q in %v", path, seen[path])
			continue
		}
		if !allowed[path] {
			t.Errorf("domain imports %q, which is not in the allowed set %v", path, sortedKeys(allowed))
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
