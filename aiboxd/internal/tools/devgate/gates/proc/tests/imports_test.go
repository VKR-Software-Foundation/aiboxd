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

// TestDevgateRootIsStdlibOnly is the architectural guard for the devgate root.
//
// The root holds the seams the gates and their tests share: the spawn, the port,
// the readiness poll. It takes plain values and io.Writers, so it may import the
// standard library and nothing of this project. Naming the CLI here would put
// the layering inversion at the bottom of the tree, where nobody would look for
// it.
func TestDevgateRootIsStdlibOnly(t *testing.T) {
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
			if isStdlib(path) {
				continue
			}
			t.Errorf("%s imports %q: the devgate root is stdlib-only so the layering "+
				"inversion cannot hide at the bottom of the tree", name, path)
		}
	}
	if checked == 0 {
		t.Fatal("found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
	}
	if imports == 0 {
		t.Fatal("checked no imports at all: the guard proves nothing")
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

// dirOf finds the devgate root directory from THIS file.
func dirOf(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this test")
	}
	return filepath.Dir(filepath.Dir(file))
}
