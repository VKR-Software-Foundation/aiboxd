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

// Layout and shape guards for the boot slice: the thin root, the per-file line
// cap, no root test files and no subpackage importing its slice root.

func bootGuardIsTestFile(name string) bool {
	return strings.HasSuffix(name, "_test.go")
}

func bootGuardLineCount(b []byte) int {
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
		if bootSliceImportPath != "aiboxd/internal/adapters/outbound/runtime/firecracker/boot" {
			t.Fatalf("slice import path = %q", bootSliceImportPath)
		}
		if bootSliceImportPath+"/launch" == bootSliceImportPath {
			t.Error("subpackage path must not equal the slice root path")
		}
	})

	base := bootGuardTestsDir(t)
	fset := token.NewFileSet()
	scanned := 0
	for _, rel := range bootProductionSubdirs {
		dir := filepath.Clean(filepath.Join(base, rel))
		for _, name := range bootGuardProductionFiles(t, dir) {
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
				if path == bootSliceImportPath {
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
		if !bootGuardIsTestFile("x_test.go") {
			t.Error("isTestFile did not recognise x_test.go")
		}
		if bootGuardIsTestFile("x.go") {
			t.Error("isTestFile classified x.go as a test file")
		}
	})

	base := bootGuardTestsDir(t)
	scanned := 0
	for _, rel := range append([]string{".."}, bootProductionSubdirs...) {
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
			if bootGuardIsTestFile(e.Name()) {
				t.Errorf("%s/%s is a test file outside tests/", rel, e.Name())
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no production Go file, so the placement rule was never checked")
	}

	testDir := base
	testEntries, err := os.ReadDir(testDir)
	if err != nil {
		t.Fatalf("read %s: %v", testDir, err)
	}
	testFiles := 0
	for _, e := range testEntries {
		if !e.IsDir() && bootGuardIsTestFile(e.Name()) {
			testFiles++
		}
	}
	if testFiles == 0 {
		t.Fatal("tests/ holds no test files: the placement check would pass vacuously")
	}
}

func TestSliceRootStaysThin(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		if got := bootGuardLineCount([]byte("a\nb\n")); got != 2 {
			t.Errorf("lineCount(\"a\\nb\\n\") = %d, want 2", got)
		}
		if got := bootGuardLineCount([]byte("a\nb")); got != 2 {
			t.Errorf("lineCount(\"a\\nb\") = %d, want 2", got)
		}
	})

	root := bootGuardRoot(t)
	files := bootGuardProductionFiles(t, root)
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
		total += bootGuardLineCount(b)
	}
	if total > 600 {
		t.Errorf("slice root has %d production lines, cap is 600", total)
	}
}

func TestProductionFilesStayUnderLineCap(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		if got := bootGuardLineCount([]byte("one\ntwo\nthree\n")); got != 3 {
			t.Errorf("lineCount = %d, want 3", got)
		}
	})

	base := bootGuardTestsDir(t)
	scanned := 0
	for _, rel := range append([]string{".."}, bootProductionSubdirs...) {
		dir := filepath.Clean(filepath.Join(base, rel))
		for _, name := range bootGuardProductionFiles(t, dir) {
			scanned++
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("read %s/%s: %v", rel, name, err)
			}
			if n := bootGuardLineCount(b); n > 350 {
				t.Errorf("%s/%s is %d lines, production cap is 350", rel, name, n)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no production Go file, so the line cap was never checked")
	}
}
