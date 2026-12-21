package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Layout and shape guards for the sandboxverbs slice: the thin root, the
// per-file line cap, no root test files and no subpackage importing its slice
// root.

func sliceRoot(t *testing.T) string {
	t.Helper()
	return filepath.Dir(testsDir(t))
}

func isTestFile(name string) bool {
	return strings.HasSuffix(name, "_test.go")
}

func lineCount(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := strings.Count(string(b), "\n")
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func TestNoSubpackageImportsSliceRoot(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		if sliceImportPath != "aiboxd/internal/adapters/inbound/cli/sandboxverbs" {
			t.Fatalf("slice import path = %q", sliceImportPath)
		}
		if sliceImportPath+"/flags" == sliceImportPath {
			t.Error("subpackage path must not equal the slice root path")
		}
	})

	base := testsDir(t)
	fset := token.NewFileSet()
	scanned := 0
	for _, rel := range []string{"../flags", "../help", "../invoke", "../verbs", "../deps", "../render"} {
		dir := filepath.Clean(filepath.Join(base, rel))
		for _, name := range listProductionFiles(t, dir) {
			scanned++
			f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s/%s: %v", rel, name, err)
			}
			for _, imp := range f.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				if path == sliceImportPath {
					t.Errorf("%s/%s imports %q: a subpackage may not import the slice root", rel, name, path)
				}
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no subpackage production file, so the rule was never checked")
	}
}

func TestNoRootTestFiles(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		if !isTestFile("x_test.go") {
			t.Error("isTestFile did not recognise x_test.go")
		}
		if isTestFile("x.go") {
			t.Error("isTestFile classified x.go as a test file")
		}
	})

	base := testsDir(t)
	scanned := 0
	for _, rel := range []string{"..", "../flags", "../help", "../invoke", "../verbs", "../deps", "../render"} {
		dir := filepath.Clean(filepath.Join(base, rel))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			scanned++
			if isTestFile(e.Name()) {
				t.Errorf("%s/%s is a test file outside tests/", rel, e.Name())
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no production Go file, so the placement rule was never checked")
	}
}

func TestSliceRootStaysThin(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		if got := lineCount([]byte("a\nb\n")); got != 2 {
			t.Errorf("lineCount(\"a\\nb\\n\") = %d, want 2", got)
		}
		if got := lineCount([]byte("a\nb")); got != 2 {
			t.Errorf("lineCount(\"a\\nb\") = %d, want 2", got)
		}
	})

	root := sliceRoot(t)
	files := listProductionFiles(t, root)
	if len(files) == 0 {
		t.Fatal("no production files in the slice root: the thinness check would pass vacuously")
	}
	if len(files) > 4 {
		t.Errorf("slice root has %d production files (%v), cap is 4", len(files), files)
	}
	total := 0
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		total += lineCount(b)
	}
	if total > 600 {
		t.Errorf("slice root has %d production lines, cap is 600", total)
	}
}

func TestProductionFilesStayUnderLineCap(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		if got := lineCount([]byte("one\ntwo\nthree\n")); got != 3 {
			t.Errorf("lineCount = %d, want 3", got)
		}
	})

	base := testsDir(t)
	scanned := 0
	for _, rel := range []string{"..", "../flags", "../help", "../invoke", "../verbs", "../deps", "../render"} {
		dir := filepath.Clean(filepath.Join(base, rel))
		for _, name := range listProductionFiles(t, dir) {
			scanned++
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("read %s/%s: %v", rel, name, err)
			}
			if n := lineCount(b); n > 350 {
				t.Errorf("%s/%s is %d lines, production cap is 350", rel, name, n)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no production Go file, so the line cap was never checked")
	}
}
