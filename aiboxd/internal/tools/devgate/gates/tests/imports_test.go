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

// TestGatesImportsOnlyAllowedDependencies is the architectural guard for the
// gate logic.
//
// gates is a TOOL SLICE like internal/tools/resumespike: it takes plain values
// and io.Writers and drives processes. It may import the standard library and
// the devgate root (the spawn and port seams) and NOTHING else. The moment it
// named the CLI it would be a second front end rather than a tool the front end
// calls.
var gatesAllowed = map[string]bool{
	"aiboxd/internal/tools/devgate/gates/cov":  true,
	"aiboxd/internal/tools/devgate/gates/proc": true,
}

// gatesBanned names the imports this slice must never grow, with the reason, so
// a failure reads as a design rule rather than a missing allow-list entry.
var gatesBanned = map[string]string{
	"aiboxd/internal/adapters/inbound/cli":               "gates takes plain values and writers; naming the CLI inverts the layering",
	"aiboxd/internal/adapters/inbound/cli/options":       "same: the flags are the caller's business, not the gate's",
	"aiboxd/internal/adapters/outbound/artifacts/runner": "runner buffers stderr, which is wrong for a gate",
}

func TestGatesImportsOnlyAllowedDependencies(t *testing.T) {
	dir := dirOf(t)
	fset := token.NewFileSet()
	checked, imports := 0, 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: bad import path %s: %v", name, spec.Path.Value, err)
			}
			imports++
			if reason, banned := gatesBanned[path]; banned {
				t.Errorf("%s imports %q: %s", name, path, reason)
				continue
			}
			if isStdlib(path) {
				continue
			}
			if !gatesAllowed[path] {
				t.Errorf("%s imports %q, which is not on gates' allow-list", name, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
	}
	if imports == 0 {
		t.Fatal("checked no imports at all: the guard proves nothing")
	}
}

// TestGatesFilesStayUnderTheLineCap pins the per-file cap close to the file that
// breaks it, and asserts the package still has production files so the check
// cannot pass vacuously.
func TestGatesFilesStayUnderTheLineCap(t *testing.T) {
	dir := dirOf(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if n := strings.Count(string(data), "\n"); n > 350 {
			t.Errorf("%s is %d lines; a production file holds at most 350", name, n)
		}
	}
	if checked == 0 {
		t.Fatal("gates has no production files")
	}
}

// isStdlib reports whether path is a standard-library import.
func isStdlib(path string) bool {
	if path == "aiboxd" || strings.HasPrefix(path, "aiboxd/") {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// dirOf finds the gates package directory from THIS file.
func dirOf(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this test")
	}
	return filepath.Dir(filepath.Dir(file))
}
