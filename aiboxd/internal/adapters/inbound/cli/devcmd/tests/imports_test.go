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

// TestDevcmdImportsOnlyItsAllowedDependencies is the architectural guard for the
// `dev` group.
//
// The group is a THIN CLI ROOT: it parses flags and names steps, and the steps
// themselves live in internal/tools/devgate. The allow-list is CLOSED, so a new
// dependency is a deliberate entry here rather than a quiet import.
//
// THE ARROW: devcmd → devgate (the gate logic), options/ui (the CLI's shared
// leaves), and nothing else. In particular devcmd may NOT import the root
// package (that would be a cycle) and may NOT import sdkcmd or
// artifacts/runner, which the dev gate deliberately does not reuse.
var devcmdAllowed = map[string]bool{
	"aiboxd/internal/adapters/inbound/cli/options": true,
	"aiboxd/internal/adapters/inbound/cli/ui":      true,
	"aiboxd/internal/tools/devgate/gates":          true,
}

// devcmdBanned are the imports the gate must not grow back into, stated on their
// own so a failure names the reason rather than an absent allow-list entry.
var devcmdBanned = map[string]string{
	"aiboxd/internal/adapters/inbound/cli":               "the root names this package; the reverse edge is a cycle",
	"aiboxd/internal/adapters/inbound/cli/sdkcmd":        "sdkcmd is a different group; the dev gate does not reuse it",
	"aiboxd/internal/adapters/outbound/artifacts/runner": "runner buffers stderr, which is wrong for a gate",
}

func TestDevcmdImportsOnlyItsAllowedDependencies(t *testing.T) {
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
			if reason, banned := devcmdBanned[path]; banned {
				t.Errorf("%s imports %q: %s", name, path, reason)
				continue
			}
			if isStdlib(path) {
				continue
			}
			if !devcmdAllowed[path] {
				t.Errorf("%s imports %q, which is not on devcmd's allow-list", name, path)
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

// TestDevcmdThinRoot pins the slice-root budget: at most 4 production files and
// 600 production lines (layout_test.go's cap, stated here so the group fails
// close to the file that broke it).
func TestDevcmdThinRoot(t *testing.T) {
	dir := dirOf(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	files, lines := 0, 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		n := strings.Count(string(data), "\n")
		lines += n
		if n > 350 {
			t.Errorf("%s is %d lines; a production file holds at most 350", name, n)
		}
	}
	if files > 4 {
		t.Errorf("devcmd holds %d production files; a slice root holds at most 4", files)
	}
	if lines > 600 {
		t.Errorf("devcmd holds %d production lines; a slice root holds at most 600", lines)
	}
}

// isStdlib reports whether path is a standard-library import: no dot in its
// first segment, and not one of this module's.
func isStdlib(path string) bool {
	if path == "aiboxd" || strings.HasPrefix(path, "aiboxd/") {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// dirOf finds the devcmd package directory from THIS file.
func dirOf(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this test")
	}
	return filepath.Dir(filepath.Dir(file))
}
