package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Import and shape guards for the boot slice.
//
// The slice is a thin root facade plus three subpackages (config, stage, launch)
// and all tests live in tests/. Each production directory gets its own CLOSED
// allow-list, so a new import is a review moment and a subpackage cannot reach
// back into the root.

const bootSliceImportPath = "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"

type bootDirSpec struct {
	path    string
	allowed []string
}

var bootSliceDirs = map[string]bootDirSpec{
	"..": {
		path: bootSliceImportPath,
		allowed: []string{
			"context",
			"fmt",
			"path/filepath",
			"strings",
			"aiboxd/internal/domain/sandbox/model",
			"aiboxd/internal/domain/sandbox/ports",
			"aiboxd/internal/adapters/outbound/runtime/firecracker/config",
			"aiboxd/internal/adapters/outbound/runtime/firecracker/proc",
			bootSliceImportPath + "/config",
			bootSliceImportPath + "/stage",
			bootSliceImportPath + "/launch",
		},
	},
	"../config": {
		path: bootSliceImportPath + "/config",
		allowed: []string{
			"encoding/json",
			"fmt",
			"os",
			"path/filepath",
			"aiboxd/internal/domain/sandbox/ports",
			"aiboxd/internal/adapters/outbound/runtime/firecracker/config",
		},
	},
	"../stage": {
		path: bootSliceImportPath + "/stage",
		allowed: []string{
			"fmt",
			"io",
			"os",
			"path/filepath",
			"strings",
			"aiboxd/internal/domain/sandbox/ports",
			"aiboxd/internal/adapters/outbound/runtime/firecracker/config",
			"aiboxd/internal/adapters/outbound/runtime/firecracker/proc",
		},
	},
	"../launch": {
		path: bootSliceImportPath + "/launch",
		allowed: []string{
			"context",
			"errors",
			"fmt",
			"os",
			"os/exec",
			"path/filepath",
			"strings",
			"sync",
			"syscall",
			"time",
			"aiboxd/internal/domain/sandbox/model",
			"aiboxd/internal/domain/sandbox/ports",
			"aiboxd/internal/adapters/outbound/runtime/firecracker/config",
			"aiboxd/internal/adapters/outbound/runtime/firecracker/proc",
		},
	},
}

var bootExpectedSubdirs = map[string]bool{
	"config": true,
	"stage":  true,
	"launch": true,
	"tests":  true,
}

var bootProductionSubdirs = []string{"../config", "../stage", "../launch"}

func bootGuardTestsDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this guard")
	}
	return filepath.Dir(file)
}

func bootGuardRoot(t *testing.T) string {
	t.Helper()
	return filepath.Dir(bootGuardTestsDir(t))
}

func bootGuardImportViolation(dir, path string, allowed map[string]bool) string {
	if dir != ".." && path == bootSliceImportPath {
		return "a subpackage may not import the slice root " + strconv.Quote(path)
	}
	if !allowed[path] {
		return "imports " + strconv.Quote(path) + ", which is not on " + dir + "'s allow-list"
	}
	return ""
}

func bootGuardProductionFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	var files []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, name)
	}
	sort.Strings(files)
	return files
}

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

func TestSliceImportsOnlyAllowedPackages(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		allowed := map[string]bool{bootSliceImportPath + "/config": true}
		if got := bootGuardImportViolation("..", bootSliceImportPath+"/config", allowed); got != "" {
			t.Errorf("allowed root import was flagged: %s", got)
		}
		if got := bootGuardImportViolation("..", "aiboxd/internal/domain/sandbox/model", allowed); got == "" {
			t.Error("unallowed import passed the allow-list")
		}
		if got := bootGuardImportViolation("../launch", bootSliceImportPath, allowed); got == "" {
			t.Error("a subpackage importing the slice root was not flagged")
		}
	})

	base := bootGuardTestsDir(t)
	fset := token.NewFileSet()
	totalFiles, totalImports := 0, 0
	keys := make([]string, 0, len(bootSliceDirs))
	for k := range bootSliceDirs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		spec := bootSliceDirs[rel]
		t.Run(spec.path, func(t *testing.T) {
			allowed := map[string]bool{}
			for _, a := range spec.allowed {
				allowed[a] = true
			}
			dir := filepath.Clean(filepath.Join(base, rel))
			files := bootGuardProductionFiles(t, dir)
			if len(files) == 0 {
				t.Fatalf("found no non-test Go files under %s: the walk is looking in the wrong directory", dir)
			}
			imports := 0
			for _, name := range files {
				f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
				if err != nil {
					t.Fatalf("parse %s: %v", name, err)
				}
				for _, imp := range f.Imports {
					path, err := strconv.Unquote(imp.Path.Value)
					if err != nil {
						t.Fatalf("%s: bad import path %s: %v", name, imp.Path.Value, err)
					}
					imports++
					if v := bootGuardImportViolation(rel, path, allowed); v != "" {
						t.Error(rel + ": " + name + " " + v)
					}
				}
			}
			if imports == 0 {
				t.Fatalf("found no imports under %s: the guard would pass vacuously", dir)
			}
			totalFiles += len(files)
			totalImports += imports
		})
	}
	if totalFiles == 0 {
		t.Fatal("no production file was checked: the guard proves nothing")
	}
	if totalImports == 0 {
		t.Fatal("checked no imports at all: the guard proves nothing")
	}
}

func TestSlicePackageDirsExist(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		for _, name := range []string{"config", "stage", "launch", "tests"} {
			if !bootExpectedSubdirs[name] {
				t.Errorf("expected dir %q is missing from the guard's expectation set", name)
			}
		}
		if bootExpectedSubdirs["unexpected"] {
			t.Error("expected dir set admits an unexpected name")
		}
	})

	root := bootGuardRoot(t)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read slice root %s: %v", root, err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		seen[name] = true
		if !bootExpectedSubdirs[name] {
			t.Errorf("unexpected directory %s under %s", name, root)
		}
	}
	for name := range bootExpectedSubdirs {
		if !seen[name] {
			t.Errorf("expected directory %s missing under %s", name, root)
		}
	}

	base := bootGuardTestsDir(t)
	checkedDirs, checkedFiles, checkedImports := 0, 0, 0
	for _, rel := range append([]string{".."}, bootProductionSubdirs...) {
		dir := filepath.Clean(filepath.Join(base, rel))
		files := bootGuardProductionFiles(t, dir)
		if len(files) == 0 {
			t.Fatalf("%s has no production Go files", rel)
		}
		fset := token.NewFileSet()
		imports := 0
		for _, fname := range files {
			f, err := parser.ParseFile(fset, filepath.Join(dir, fname), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s/%s: %v", rel, fname, err)
			}
			imports += len(f.Imports)
		}
		if imports == 0 {
			t.Fatalf("%s has production files but no imports: the dir check would pass vacuously", rel)
		}
		checkedDirs++
		checkedFiles += len(files)
		checkedImports += imports
	}
	if checkedDirs != 1+len(bootProductionSubdirs) || checkedFiles == 0 || checkedImports == 0 {
		t.Fatalf("checked %d dirs, %d files, %d imports: non-vacuity failed", checkedDirs, checkedFiles, checkedImports)
	}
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
