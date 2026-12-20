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

// TestSnapshotImportsOnlyStdlibAndAllowed is the architectural guard for this
// slice: a snapshot records a captured disk and reads it back, so it may reach
// only downward — the standard library, the kernel's value objects, and the
// sandbox lifecycle it captures FROM.
//
// It must not import internal/contexts/command: a snapshot does not run a command. The
// capture path issues its teardown through the use case , which is the
// lifecycle slice, and that is the whole of its reach into the tree.
//
// The check is a CLOSED allow-list, which is the only form that also fails on a
// NEW import nobody considered.
func TestSnapshotImportsOnlyStdlibAndAllowed(t *testing.T) {
	allowed := map[string]bool{
		"context":                          true,
		"encoding/json":                    true,
		"errors":                           true,
		"fmt":                              true,
		"sort":                             true,
		"sync":                             true,
		"time":                             true,
		"aiboxd/internal/shared/kernel":    true,
		"aiboxd/internal/contexts/sandbox": true,
	}

	pkgs := parsePackage(t, "..")
	if len(pkgs) == 0 {
		t.Fatal("no non-test source found in internal/snapshot")
	}
	for _, pkg := range pkgs {
		for _, imp := range pkg.imports {
			if !allowed[imp.path] {
				t.Errorf("%s imports %q, which is not on the snapshot allow-list: %v",
					pkg.file, imp.path, sortedKeys(allowed))
			}
		}
	}
}

// TestSnapshotHasOneExportTestFile is the test-placement rule for every slice in
// this restructure: behaviour tests live in internal/contexts/snapshot/tests (package
// tests), and the SLICE directory itself carries at most one export_test.go for
// the identifiers an external test package cannot reach.
func TestSnapshotHasOneExportTestFile(t *testing.T) {
	dir := filepath.Join("..")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	var testFiles []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		testFiles = append(testFiles, e.Name())
	}
	if len(testFiles) > 1 || (len(testFiles) == 1 && testFiles[0] != "export_test.go") {
		t.Errorf("internal/snapshot carries test files %v; behaviour tests belong in internal/snapshot/tests "+
			"and the slice may carry only one export_test.go", testFiles)
	}
}

type parsedImport struct {
	path string
}

type parsedPackage struct {
	file    string
	imports []parsedImport
}

// parsePackage reads every non-test .go file in dir and returns its imports.
func parsePackage(t *testing.T, dir string) []parsedPackage {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var out []parsedPackage
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		p := parsedPackage{file: path}
		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", path, err)
			}
			p.imports = append(p.imports, parsedImport{path: imp})
		}
		out = append(out, p)
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
