package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestWiringImportsOnlyAdapterPackages is the architectural guard for the
// composition root.
//
// THE PROPERTY. internal/composition/wiring exists to be the ONE place that knows which
// concrete adapter implements each port. Everything above it (internal/adapters/inbound/cli, the
// command surface) is supposed to talk to the ports, and everything below it to
// one implementation. That boundary is only real if wiring does not reach back
// up: an import of internal/adapters/inbound/cli, or of the command surface, would make the
// composition root depend on its own caller and the arrow would be a cycle in
// everything but name.
//
// It is an ALLOW-LIST rather than a deny-list because the point is not "do not
// import X" but "these are the only packages a composition root may know". A new
// adapter is a deliberate entry here, which is exactly the review moment the
// boundary wants.
func TestWiringImportsOnlyAdapterPackages(t *testing.T) {
	allowed := map[string]bool{
		"crypto/rand": true,
		"errors":      true,
		"fmt":         true,

		// The ports and the slices that own their in-process implementations.
		"aiboxd/internal/adapters/outbound/artifacts":           true,
		"aiboxd/internal/adapters/outbound/fake":                true,
		"aiboxd/internal/adapters/outbound/network":             true,
		"aiboxd/internal/adapters/outbound/runtime/firecracker": true,
		"aiboxd/internal/adapters/outbound/runtime/kata":        true,
		"aiboxd/internal/domain/command":                        true,
		"aiboxd/internal/domain/sandbox":                        true,
		"aiboxd/internal/domain/snapshot":                       true,
		"aiboxd/internal/shared/kernel":                         true,
	}

	dir := dirOf(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	checked, imports := 0, 0
	seenAllowed := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		if strings.HasSuffix(name, "_test.go") {
			t.Errorf("root test file %s must live under tests/ as package tests", name)
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: bad import path %s: %v", name, spec.Path.Value, err)
			}
			imports++
			if !allowed[path] {
				t.Errorf("%s imports %q, which is not on the composition root's allow-list: "+
					"internal/composition/wiring may know the adapters and the ports, never a caller", name, path)
				continue
			}
			seenAllowed[path] = true
		}
	}
	if checked == 0 {
		t.Fatal("found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
	}
	if imports == 0 {
		t.Fatal("checked no imports at all: every file was empty of them, so the guard proves nothing")
	}
	for path := range allowed {
		if !seenAllowed[path] {
			t.Errorf("allow-list names %q, but no production file in internal/composition/wiring imports it; remove the stale entry", path)
		}
	}

	// The black-box test package is closed too: it may reach the wiring root,
	// the fakes, the domain slices the wiring composes, and the standard
	// library, and nothing else.
	testAllowed := map[string]bool{
		"context":       true,
		"go/parser":     true,
		"go/token":      true,
		"os":            true,
		"path/filepath": true,
		"runtime":       true,
		"strconv":       true,
		"strings":       true,
		"testing":       true,

		"aiboxd/internal/adapters/outbound/fake": true,
		"aiboxd/internal/composition/wiring":     true,
		"aiboxd/internal/domain/command":         true,
		"aiboxd/internal/domain/sandbox":         true,
		"aiboxd/internal/shared/kernel":          true,
	}
	testDir := filepath.Join(dir, "tests")
	testEntries, err := os.ReadDir(testDir)
	if err != nil {
		t.Fatalf("read tests dir %s: %v", testDir, err)
	}
	testFiles, testImports := 0, 0
	seenTestAllowed := map[string]bool{}
	for _, e := range testEntries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		testFiles++
		f, err := parser.ParseFile(fset, filepath.Join(testDir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse tests/%s: %v", name, err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("tests/%s: bad import path %s: %v", name, spec.Path.Value, err)
			}
			testImports++
			if !testAllowed[path] {
				t.Errorf("tests/%s imports %q, which is not on the tests package allow-list", name, path)
				continue
			}
			seenTestAllowed[path] = true
		}
	}
	if testFiles == 0 {
		t.Fatal("tests/ holds no *_test.go files: the test package guard would pass vacuously")
	}
	if testImports == 0 {
		t.Fatal("tests/ checked no imports at all: the guard proves nothing")
	}
	for path := range testAllowed {
		if !seenTestAllowed[path] {
			t.Errorf("tests allow-list names %q, but no file under tests/ imports it; remove the stale entry", path)
		}
	}
}

// dirOf finds the package directory from THIS file's path, so the guard walks the
// package it claims to walk no matter how deep it sits.
func dirOf(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this test, so the walk would guess")
	}
	return filepath.Dir(filepath.Dir(file))
}
