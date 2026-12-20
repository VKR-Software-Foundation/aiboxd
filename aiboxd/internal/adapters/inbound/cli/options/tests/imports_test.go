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

// Import and shape guards for the options slice.
//
// The slice is a thin root facade plus nine subpackages (model, config, flags,
// assets, auth, dns, adapters, help, jailer) and all tests live in tests/.
// Each production directory gets its own CLOSED allow-list, so a new import is
// a review moment and a subpackage cannot reach back into the root.

const sliceImportPath = "aiboxd/internal/adapters/inbound/cli/options"

type sliceDirSpec struct {
	path    string
	allowed []string
}

var sliceDirs = map[string]sliceDirSpec{
	"..": {
		path: sliceImportPath,
		allowed: []string{
			sliceImportPath + "/model",
			sliceImportPath + "/config",
			sliceImportPath + "/flags",
			sliceImportPath + "/assets",
			sliceImportPath + "/auth",
			sliceImportPath + "/dns",
			sliceImportPath + "/adapters",
			sliceImportPath + "/help",
			sliceImportPath + "/jailer",
			"aiboxd/internal/domain/command",
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/adapters/outbound/artifacts",
			"aiboxd/internal/adapters/outbound/network",
			"aiboxd/internal/adapters/outbound/runtime/firecracker",
			"aiboxd/internal/shared/kernel",
			"aiboxd/internal/testkit/fake",
		},
	},
	"../model": {
		path: sliceImportPath + "/model",
		allowed: []string{
			"aiboxd/internal/composition/wiring",
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/shared/config",
			"aiboxd/internal/shared/kernel",
		},
	},
	"../config": {
		path: sliceImportPath + "/config",
		allowed: []string{
			sliceImportPath + "/model",
			sliceImportPath + "/flags",
			sliceImportPath + "/assets",
			sliceImportPath + "/auth",
			"aiboxd/internal/shared/config",
		},
	},
	"../flags": {
		path: sliceImportPath + "/flags",
		allowed: []string{
			sliceImportPath + "/model",
			sliceImportPath + "/assets",
			sliceImportPath + "/dns",
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/shared/kernel",
		},
	},
	"../assets": {
		path: sliceImportPath + "/assets",
		allowed: []string{
			sliceImportPath + "/model",
			"aiboxd/internal/domain/sandbox",
		},
	},
	"../auth": {
		path: sliceImportPath + "/auth",
		allowed: []string{
			sliceImportPath + "/model",
			sliceImportPath + "/dns",
			sliceImportPath + "/assets",
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/shared/kernel",
		},
	},
	"../dns": {
		path: sliceImportPath + "/dns",
		allowed: []string{
			sliceImportPath + "/model",
		},
	},
	"../adapters": {
		path: sliceImportPath + "/adapters",
		allowed: []string{
			sliceImportPath + "/model",
			sliceImportPath + "/jailer",
			"aiboxd/internal/composition/wiring",
			"aiboxd/internal/domain/command",
			"aiboxd/internal/adapters/outbound/artifacts",
			"aiboxd/internal/adapters/outbound/network",
			"aiboxd/internal/adapters/outbound/runtime/firecracker",
			"aiboxd/internal/shared/kernel",
			"aiboxd/internal/testkit/fake",
		},
	},
	"../help": {
		path: sliceImportPath + "/help",
		allowed: []string{
			sliceImportPath + "/model",
			sliceImportPath + "/flags",
			sliceImportPath + "/assets",
			"aiboxd/internal/adapters/inbound/cli/ui",
		},
	},
	"../jailer": {
		path: sliceImportPath + "/jailer",
		allowed: []string{
			"aiboxd/internal/adapters/outbound/host/install",
		},
	},
}

var expectedSliceSubdirs = map[string]bool{
	"model":    true,
	"config":   true,
	"flags":    true,
	"assets":   true,
	"auth":     true,
	"dns":      true,
	"adapters": true,
	"help":     true,
	"jailer":   true,
	"tests":    true,
}

var productionSubdirs = []string{
	"../model",
	"../config",
	"../flags",
	"../assets",
	"../auth",
	"../dns",
	"../adapters",
	"../help",
	"../jailer",
}

func testsDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this guard")
	}
	return filepath.Dir(file)
}

func sliceRoot(t *testing.T) string {
	t.Helper()
	return filepath.Dir(testsDir(t))
}

func sliceStdlib(path string) bool {
	if path == "aiboxd" || strings.HasPrefix(path, "aiboxd/") {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

func sliceImportViolation(dir, name, path string, allowed map[string]bool) string {
	if sliceStdlib(path) {
		return ""
	}
	if path == sliceImportPath && dir != ".." {
		return name + " imports " + strconv.Quote(path) + ": a subpackage may not import the slice root"
	}
	if !allowed[path] {
		return name + " imports " + strconv.Quote(path) + ", which is not on " + dir + "'s allow-list"
	}
	return ""
}

func listProductionFiles(t *testing.T, dir string) []string {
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

func TestSliceImportsOnlyAllowedPackages(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		allowed := map[string]bool{"aiboxd/internal/adapters/inbound/cli/options/model": true}
		if sliceStdlib("aiboxd/internal/shared/kernel") {
			t.Fatal("sliceStdlib classified a module path as stdlib; the allow-list would be skipped")
		}
		if !sliceStdlib("fmt") {
			t.Fatal("sliceStdlib did not classify fmt as stdlib")
		}
		if got := sliceImportViolation("flags", "x.go", "aiboxd/internal/shared/kernel", allowed); got == "" {
			t.Error("unallowed aiboxd/internal path passed the allow-list")
		}
		if got := sliceImportViolation("flags", "x.go", "aiboxd/internal/adapters/inbound/cli/options/model", allowed); got != "" {
			t.Errorf("allowed aiboxd/internal path was flagged: %s", got)
		}
		if got := sliceImportViolation("flags", "x.go", sliceImportPath, allowed); got == "" {
			t.Error("a subpackage importing the slice root was not flagged")
		}
		if got := sliceImportViolation("..", "x.go", sliceImportPath+"/model", map[string]bool{sliceImportPath + "/model": true}); got != "" {
			t.Errorf("the root importing a subpackage was flagged: %s", got)
		}
	})

	base := testsDir(t)
	fset := token.NewFileSet()
	totalFiles, totalImports := 0, 0
	keys := make([]string, 0, len(sliceDirs))
	for k := range sliceDirs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		rel := rel
		spec := sliceDirs[rel]
		t.Run(spec.path, func(t *testing.T) {
			allowed := map[string]bool{}
			for _, a := range spec.allowed {
				allowed[a] = true
			}
			dir := filepath.Clean(filepath.Join(base, rel))
			files := listProductionFiles(t, dir)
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
					if v := sliceImportViolation(rel, name, path, allowed); v != "" {
						t.Error(v)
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
		for _, name := range []string{"model", "config", "flags", "assets", "auth", "dns", "adapters", "help", "jailer", "tests"} {
			if !expectedSliceSubdirs[name] {
				t.Errorf("expected dir %q is missing from the guard's expectation set", name)
			}
		}
		if expectedSliceSubdirs["unexpected"] {
			t.Error("expected dir set admits an unexpected name")
		}
	})

	root := sliceRoot(t)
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
		if !expectedSliceSubdirs[name] {
			t.Errorf("unexpected directory %s under %s", name, root)
		}
	}
	for name := range expectedSliceSubdirs {
		if !seen[name] {
			t.Errorf("expected directory %s missing under %s", name, root)
		}
	}

	base := testsDir(t)
	checkedDirs, checkedFiles, checkedImports := 0, 0, 0
	for _, rel := range productionSubdirs {
		dir := filepath.Clean(filepath.Join(base, rel))
		files := listProductionFiles(t, dir)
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
	if checkedDirs != len(productionSubdirs) || checkedFiles == 0 || checkedImports == 0 {
		t.Fatalf("checked %d dirs, %d files, %d imports: non-vacuity failed", checkedDirs, checkedFiles, checkedImports)
	}
}

func TestNoSubpackageImportsSliceRoot(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		if sliceImportPath != "aiboxd/internal/adapters/inbound/cli/options" {
			t.Fatalf("slice import path = %q", sliceImportPath)
		}
		if sliceImportPath+"/flags" == sliceImportPath {
			t.Error("subpackage path must not equal the slice root path")
		}
	})

	base := testsDir(t)
	fset := token.NewFileSet()
	scanned := 0
	for _, rel := range productionSubdirs {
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
	for _, rel := range append([]string{".."}, productionSubdirs...) {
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
	for _, rel := range append([]string{".."}, productionSubdirs...) {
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
