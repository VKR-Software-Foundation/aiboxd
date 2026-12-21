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

// TestGuestfsImportsOnlyStdlibAndAllowed is the architectural guard for the
// guestfs slice: it owns the filesystem rules (tar.gz decode, the size caps, the
// path-escape refusal and the argv that installs a file), so it may reach the
// standard library and NOTHING ELSE.
//
// It must not import internal/domain/snapshot or any adapter: the fs routes are served
// by an adapter, and a rule that only the adapter could call would not be a slice.
// It must not import internal/domain/command either: this package BUILDS command values
// (ShScript returns Command) rather than running one, so the slice owns the argv
// and no use case can ever reach back into it. The list below is the real graph,
// read from `go list -f '{{join .Imports " "}}' ./internal/domain/guestfs` — an entry
// that is never imported is a claim the guard cannot fail on, so it is not here.
//
// The check is a CLOSED allow-list. net/http and encoding/json are both stdlib
// and both wrong here for the same reason: a guestfs that decodes a request body
// has re-grown the handler this extraction exists to thin out.
func TestGuestfsImportsOnlyStdlibAndAllowed(t *testing.T) {
	allowed := map[string]bool{
		"archive/tar":     true,
		"bytes":           true,
		"compress/gzip":   true,
		"crypto/sha256":   true,
		"encoding/base64": true,
		"encoding/hex":    true,
		"errors":          true,
		"fmt":             true,
		"io":              true,
		"path":            true,
		"strings":         true,
		"sync/atomic":     true,
	}

	pkgs := parsePackage(t, "..")
	if len(pkgs) == 0 {
		t.Fatal("no non-test source found in internal/guestfs")
	}
	for _, pkg := range pkgs {
		for _, imp := range pkg.imports {
			if !allowed[imp.path] {
				t.Errorf("%s imports %q, which is not on the guestfs allow-list: %v",
					pkg.file, imp.path, sortedKeys(allowed))
			}
		}
	}
}

// TestGuestfsHasOneExportTestFile is the test-placement rule for this slice.
func TestGuestfsHasOneExportTestFile(t *testing.T) {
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
		t.Errorf("internal/guestfs carries test files %v; behaviour tests belong in internal/guestfs/tests "+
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
