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

// TestCommandImportsOnlyStdlibAndAllowed is the architectural guard for the
// command slice: a command runs one process in an already-ready guest, so it may
// reach only the standard library, the kernel's exit-code value, and the sandbox
// aggregate it refuses by state.
//
// It must not import internal/contexts/snapshot (a command does not capture a disk), may
// not import the HTTP adapter (the wire DTOs are the adapter's), and does NOT
// import internal/shared/image: the "image" in this slice is a locally-declared string
// field on Command, not the image reference type. That entry was on the list
// while nothing here imported the package, so it guarded nothing; the real graph
// (`go list -f '{{join .Imports " "}}' ./internal/contexts/command`) names kernel and
// sandbox and no third slice.
//
// The check is a CLOSED allow-list, which is the only form that also fails on a
// NEW import nobody considered: net/http is stdlib and wrong here, because a
// command use case that decodes a request has re-grown the god-package this split
// exists to delete.
func TestCommandImportsOnlyStdlibAndAllowed(t *testing.T) {
	allowed := map[string]bool{
		"context":                          true,
		"errors":                           true,
		"fmt":                              true,
		"strconv":                          true,
		"sync":                             true,
		"aiboxd/internal/shared/kernel":    true,
		"aiboxd/internal/contexts/sandbox": true,
	}

	pkgs := parsePackage(t, "..")
	if len(pkgs) == 0 {
		t.Fatal("no non-test source found in internal/command")
	}
	for _, pkg := range pkgs {
		for _, imp := range pkg.imports {
			if !allowed[imp.path] {
				t.Errorf("%s imports %q, which is not on the command allow-list: %v",
					pkg.file, imp.path, sortedKeys(allowed))
			}
		}
	}
}

// TestCommandHasOneExportTestFile is the test-placement rule for this slice.
func TestCommandHasOneExportTestFile(t *testing.T) {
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
		t.Errorf("internal/command carries test files %v; behaviour tests belong in internal/command/tests "+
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
