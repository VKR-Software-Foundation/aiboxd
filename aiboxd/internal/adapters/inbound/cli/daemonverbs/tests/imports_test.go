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

// Import and shape guards for the daemonverbs slice.
//
// The slice is a thin root facade plus five subpackages (flags, client, verbs,
// fs, help) and all tests live in tests/. Each production directory gets its own
// CLOSED allow-list, so a new import is a review moment and a subpackage cannot
// reach back into the root.

const sliceImportPath = "aiboxd/internal/adapters/inbound/cli/daemonverbs"

type sliceDirSpec struct {
	path    string
	allowed []string
}

var sliceDirs = map[string]sliceDirSpec{
	"..": {
		path: sliceImportPath,
		allowed: []string{
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/verbs",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/fs",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/help",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/sandbox",
		},
	},
	"../flags": {
		path: sliceImportPath + "/flags",
		allowed: []string{
			"aiboxd/internal/adapters/inbound/cli/options",
			"aiboxd/internal/adapters/outbound/client",
		},
	},
	"../client": {
		path: sliceImportPath + "/client",
		allowed: []string{
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags",
			"aiboxd/internal/adapters/inbound/cli/options",
			"aiboxd/internal/adapters/outbound/client",
		},
	},
	"../verbs": {
		path: sliceImportPath + "/verbs",
		allowed: []string{
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/client",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/help",
			"aiboxd/internal/adapters/inbound/cli/options",
			"aiboxd/internal/adapters/inbound/cli/sandboxverbs",
			"aiboxd/internal/adapters/inbound/cli/ui",
			"aiboxd/internal/adapters/outbound/client",
		},
	},
	"../fs": {
		path: sliceImportPath + "/fs",
		allowed: []string{
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/client",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/help",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/verbs",
			"aiboxd/internal/adapters/inbound/cli/options",
			"aiboxd/internal/adapters/inbound/cli/ui",
			"aiboxd/internal/adapters/outbound/client",
		},
	},
	"../help": {
		path: sliceImportPath + "/help",
		allowed: []string{
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/client",
			"aiboxd/internal/adapters/inbound/cli/options",
			"aiboxd/internal/adapters/inbound/cli/ui",
		},
	},
	"../sandbox": {
		path: sliceImportPath + "/sandbox",
		allowed: []string{
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/help",
			"aiboxd/internal/adapters/inbound/cli/daemonverbs/verbs",
			"aiboxd/internal/adapters/inbound/cli/options",
			"aiboxd/internal/adapters/inbound/cli/ui",
		},
	},
}

var expectedSliceSubdirs = map[string]bool{
	"flags":   true,
	"client":  true,
	"verbs":   true,
	"fs":      true,
	"help":    true,
	"sandbox": true,
	"tests":   true,
}

func testsDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this guard")
	}
	return filepath.Dir(file)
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

func TestSliceImportsOnlyAllowedPackages(t *testing.T) {
	t.Run("guard self-tests", func(t *testing.T) {
		allowed := map[string]bool{"aiboxd/internal/adapters/inbound/cli/options": true}
		if sliceStdlib("aiboxd/internal/domain/sandbox") {
			t.Fatal("sliceStdlib classified a module path as stdlib; the allow-list would be skipped")
		}
		if !sliceStdlib("fmt") {
			t.Fatal("sliceStdlib did not classify fmt as stdlib")
		}
		if got := sliceImportViolation("flags", "x.go", "aiboxd/internal/domain/sandbox", allowed); got == "" {
			t.Error("unallowed aiboxd/internal path passed the allow-list")
		}
		if got := sliceImportViolation("flags", "x.go", "aiboxd/internal/adapters/inbound/cli/options", allowed); got != "" {
			t.Errorf("allowed aiboxd/internal path was flagged: %s", got)
		}
		if got := sliceImportViolation("flags", "x.go", sliceImportPath, allowed); got == "" {
			t.Error("a subpackage importing the slice root was not flagged")
		}
		if got := sliceImportViolation("..", "x.go", sliceImportPath+"/verbs", map[string]bool{sliceImportPath + "/verbs": true}); got != "" {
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
			seenAllowed := map[string]bool{}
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
					if allowed[path] {
						seenAllowed[path] = true
					}
				}
			}
			for _, a := range spec.allowed {
				if !seenAllowed[a] {
					t.Errorf("%s's allow-list names %q, but no file under it imports that package", rel, a)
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
		for _, name := range []string{"flags", "client", "verbs", "fs", "help", "sandbox", "tests"} {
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

	checkedDirs, checkedFiles, checkedImports := 0, 0, 0
	for _, name := range []string{"flags", "client", "verbs", "fs", "help", "sandbox"} {
		dir := filepath.Join(root, name)
		files := listProductionFiles(t, dir)
		if len(files) == 0 {
			t.Fatalf("%s has no production Go files", name)
		}
		fset := token.NewFileSet()
		imports := 0
		for _, fname := range files {
			f, err := parser.ParseFile(fset, filepath.Join(dir, fname), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s/%s: %v", name, fname, err)
			}
			imports += len(f.Imports)
		}
		if imports == 0 {
			t.Fatalf("%s has production files but no imports: the dir check would pass vacuously", name)
		}
		checkedDirs++
		checkedFiles += len(files)
		checkedImports += imports
	}
	if checkedDirs != 6 || checkedFiles == 0 || checkedImports == 0 {
		t.Fatalf("checked %d dirs, %d files, %d imports: non-vacuity failed", checkedDirs, checkedFiles, checkedImports)
	}
}
