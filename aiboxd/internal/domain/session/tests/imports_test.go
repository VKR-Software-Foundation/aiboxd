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

const sessionRoot = ".."

// prodDirs are the production directories of the session slice, in import order:
// the facade may import its own layers, and the layers import only downward.
// tests/ is deliberately absent: it is not production and has its own placement
// check below.
var prodDirs = []string{"", "model", "store"}

// expectedFiles is the closed production file set of each directory. A new file
// or a moved file must be reflected here deliberately, or the guard fails.
var expectedFiles = map[string][]string{
	"":      {"doc.go", "errors.go", "facade.go"},
	"model": {"record.go"},
	"store": {"catalogue.go"},
}

type dirGuard struct {
	stdlib map[string]bool
	slices map[string]bool
}

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// allowed maps each production directory to its CLOSED allow-list. The session
// slice records the ended sessions of a sandbox aggregate: it may depend on the
// standard library, the sandbox aggregate it observes, and its own layers.
var allowed = map[string]dirGuard{
	"": {
		slices: set(
			"aiboxd/internal/domain/session/model",
			"aiboxd/internal/domain/session/store",
		),
	},
	"model": {
		stdlib: set("errors", "fmt"),
	},
	"store": {
		stdlib: set("fmt", "sort", "sync"),
		slices: set(
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/domain/session/model",
		),
	},
}

// forbidden is the set of directions the slice must not grow toward, for EVERY
// production directory.
var forbidden = map[string]bool{
	"aiboxd/cmd": true,
	"aiboxd/internal/adapters/inbound/daemon": true,
	"aiboxd/internal/adapters/inbound/cli":    true,
	"aiboxd/internal/adapters/outbound/state": true,
	"aiboxd/internal/adapters/outbound/fake":  true,
	"aiboxd/internal/domain/snapshot":         true,
	"aiboxd/internal/shared/image":            true,
}

// TestSessionImportsOnlyStdlibSandboxAndOwnLayers is the architectural guard for
// the session slice: it records ended sessions, so it may reach the sandbox
// aggregate it observes and its own layers, never an adapter or a sibling slice.
func TestSessionImportsOnlyStdlibSandboxAndOwnLayers(t *testing.T) {
	expectedDirs := map[string]bool{"tests": true}
	for _, dir := range prodDirs {
		if dir != "" {
			expectedDirs[dir] = true
		}
	}
	entries, err := os.ReadDir(sessionRoot)
	if err != nil {
		t.Fatalf("read %s: %v", sessionRoot, err)
	}
	seenDirs := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		seenDirs[name] = true
		if !expectedDirs[name] {
			t.Errorf("directory %q under the session root is not in the expected set; "+
				"add it to prodDirs with a closed allow-list deliberately", name)
		}
	}
	for name := range expectedDirs {
		if !seenDirs[name] {
			t.Errorf("expected directory %q is missing from %s; the guard would check a "+
				"package that no longer exists", name, sessionRoot)
		}
	}

	scannedFiles := 0
	scannedImports := 0
	for _, dir := range prodDirs {
		t.Run("dir="+dirName(dir), func(t *testing.T) {
			g, ok := allowed[dir]
			if !ok {
				t.Fatalf("no allow-list for production directory %q: the guard would pass "+
					"vacuously", dirName(dir))
			}

			files := productionFiles(t, filepath.Join(sessionRoot, dir))
			if len(files) == 0 {
				t.Fatalf("no production files in %s: the walk is looking in the wrong "+
					"directory, so it would pass vacuously", dirName(dir))
			}
			scannedFiles += len(files)
			wantFiles := expectedFiles[dir]
			if strings.Join(files, ",") != strings.Join(wantFiles, ",") {
				t.Errorf("%s production files = %v, want %v; update the guard deliberately "+
					"when a file moves", dirName(dir), files, wantFiles)
			}

			seen := importsOf(t, filepath.Join(sessionRoot, dir))
			if len(seen) == 0 {
				t.Fatalf("found no imports in %s: the walk is looking in the wrong "+
					"directory, so it would pass vacuously", dirName(dir))
			}
			scannedImports += len(seen)

			paths := make([]string, 0, len(seen))
			for path := range seen {
				paths = append(paths, path)
			}
			sort.Strings(paths)

			for _, path := range paths {
				if forbidden[path] {
					t.Errorf("forbidden import %q in %v", path, seen[path])
					continue
				}
				if dir != "" && path == "aiboxd/internal/domain/session" {
					t.Errorf("%s imports the session facade (%v): the root wires the "+
						"subpackages, never the other way round — a back-edge is a cycle",
						dirName(dir), seen[path])
					continue
				}
				if g.stdlib[path] || g.slices[path] {
					continue
				}
				t.Errorf("%s imports %q in %v, which is not in its closed allow-list",
					dirName(dir), path, seen[path])
			}
		})
	}
	if scannedFiles == 0 {
		t.Fatal("scanned no production files: the guard would pass vacuously")
	}
	if scannedImports == 0 {
		t.Fatal("scanned no production imports: the guard would pass vacuously")
	}
}

// TestSessionSliceStaysThin pins the test-placement and root-shape rule: no test
// files in production directories, at most four production files and 600 lines
// at the root, and no production file over 350 lines.
func TestSessionSliceStaysThin(t *testing.T) {
	for _, dir := range prodDirs {
		full := filepath.Join(sessionRoot, dir)
		entries, err := os.ReadDir(full)
		if err != nil {
			t.Fatalf("read package dir %s: %v", full, err)
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
				t.Errorf("%s/%s is a test file in a production directory; move it to %s/tests as "+
					"package tests", dirName(dir), e.Name(), sessionRoot)
			}
		}
	}

	rootFiles := productionFiles(t, sessionRoot)
	if len(rootFiles) == 0 {
		t.Fatal("session root has no production files: the thin-root check would pass vacuously")
	}
	if len(rootFiles) > 4 {
		t.Errorf("session root has %d production files %v, want <= 4", len(rootFiles), rootFiles)
	}
	if lines := productionLines(t, sessionRoot, rootFiles); lines > 600 {
		t.Errorf("session root has %d production lines, want <= 600", lines)
	}

	scannedFiles := 0
	for _, dir := range prodDirs {
		full := filepath.Join(sessionRoot, dir)
		for _, name := range productionFiles(t, full) {
			scannedFiles++
			if n := countLines(t, filepath.Join(full, name)); n > 350 {
				t.Errorf("%s/%s is %d lines, want <= 350", dirName(dir), name, n)
			}
		}
	}
	if scannedFiles == 0 {
		t.Fatal("scanned no production files: the line cap would pass vacuously")
	}
}

func importsOf(t *testing.T, dir string) map[string][]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", name, imp.Path.Value, err)
			}
			seen[path] = append(seen[path], name)
		}
	}
	return seen
}

func productionFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func productionLines(t *testing.T, dir string, files []string) int {
	t.Helper()
	total := 0
	for _, name := range files {
		total += countLines(t, filepath.Join(dir, name))
	}
	return total
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(data) == 0 {
		return 0
	}
	n := strings.Count(string(data), "\n")
	if !strings.HasSuffix(string(data), "\n") {
		n++
	}
	return n
}

func dirName(dir string) string {
	if dir == "" {
		return "<root>"
	}
	return dir
}
