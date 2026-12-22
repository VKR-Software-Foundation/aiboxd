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

const snapshotRoot = ".."

// prodDirs are the production directories of the snapshot slice, in import
// order: the facade may import its own layers, and the layers import only
// downward. tests/ is deliberately absent: it is not production and has its own
// placement check below.
var prodDirs = []string{"", "model", "ports", "store", "usecase"}

// expectedFiles is the closed production file set of each directory. A new file
// or a moved file must be reflected here deliberately, or the guard fails.
var expectedFiles = map[string][]string{
	"":        {"doc.go", "errors.go", "facade.go"},
	"model":   {"snapshot.go"},
	"ports":   {"deps.go", "ports.go"},
	"store":   {"registry.go"},
	"usecase": {"delete.go", "reap.go", "service.go", "session.go", "snapshot_source.go"},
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

// allowed maps each production directory to its CLOSED allow-list. The lists are
// written per directory rather than shared so widening one does not silently
// widen the rest; a new import nobody considered fails the test.
var allowed = map[string]dirGuard{
	"": {
		slices: set(
			"aiboxd/internal/domain/snapshot/model",
			"aiboxd/internal/domain/snapshot/ports",
			"aiboxd/internal/domain/snapshot/store",
			"aiboxd/internal/domain/snapshot/usecase",
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/shared/kernel",
		),
	},
	"model": {
		stdlib: set("time"),
		slices: set(
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/shared/kernel",
		),
	},
	"ports": {
		stdlib: set("context", "errors", "fmt", "time"),
		slices: set(
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/domain/snapshot/store",
			"aiboxd/internal/shared/kernel",
		),
	},
	"store": {
		stdlib: set("errors", "fmt", "sort", "sync", "time"),
		slices: set(
			"aiboxd/internal/domain/snapshot/model",
			"aiboxd/internal/shared/kernel",
		),
	},
	"usecase": {
		stdlib: set("context", "encoding/json", "errors", "fmt", "time"),
		slices: set(
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/domain/snapshot/model",
			"aiboxd/internal/domain/snapshot/ports",
			"aiboxd/internal/domain/snapshot/store",
			"aiboxd/internal/shared/kernel",
		),
	},
}

// forbidden is the set of directions the slice must not grow back toward, for
// EVERY production directory.
var forbidden = map[string]bool{
	"aiboxd/cmd":                              true,
	"aiboxd/internal/domain/command":          true,
	"aiboxd/internal/shared/image":            true,
	"aiboxd/internal/adapters/inbound/daemon": true,
	"aiboxd/internal/adapters/inbound/cli":    true,
	"aiboxd/internal/adapters/outbound/fake":  true,
}

// TestSnapshotImportsOnlyStdlibAndAllowed is the architectural guard for this
// slice: a snapshot records a captured disk and reads it back, so it may reach
// only downward — the standard library, the kernel's value objects, and the
// sandbox lifecycle it captures FROM. Every production directory is checked
// against its own closed list, and the root is a FACADE: aliases and forwarding
// constructors over model, ports, store and usecase, never a body.
//
// It must not import internal/domain/command: a snapshot does not run a command. The
// capture path issues its teardown through the use case , which is the
// lifecycle slice, and that is the whole of its reach into the tree.
//
// The check is a CLOSED allow-list, which is the only form that also fails on a
// NEW import nobody considered.
func TestSnapshotImportsOnlyStdlibAndAllowed(t *testing.T) {
	// The expected directory set is CLOSED: every production directory in
	// prodDirs plus tests/. A new subpackage must be added deliberately, with
	// its own closed allow-list in allowed.
	expectedDirs := map[string]bool{"tests": true}
	for _, dir := range prodDirs {
		if dir != "" {
			expectedDirs[dir] = true
		}
	}
	entries, err := os.ReadDir(snapshotRoot)
	if err != nil {
		t.Fatalf("read %s: %v", snapshotRoot, err)
	}
	seenDirs := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		seenDirs[name] = true
		if !expectedDirs[name] {
			t.Errorf("directory %q under the snapshot root is not in the expected set; "+
				"add it to prodDirs with a closed allow-list deliberately", name)
		}
	}
	for name := range expectedDirs {
		if !seenDirs[name] {
			t.Errorf("expected directory %q is missing from %s; the guard would check a "+
				"package that no longer exists", name, snapshotRoot)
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

			files := productionFiles(t, filepath.Join(snapshotRoot, dir))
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

			seen := importsOf(t, filepath.Join(snapshotRoot, dir))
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
				if dir != "" && path == "aiboxd/internal/domain/snapshot" {
					t.Errorf("%s imports the snapshot facade (%v): the root wires the "+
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

// TestSnapshotHasOneExportTestFile is the test-placement and root-shape rule for
// this slice: behaviour tests live in internal/domain/snapshot/tests (package
// tests), no production subpackage carries a test file, the root carries at most
// one export_test.go for the identifiers an external test package cannot reach,
// and the root stays thin: at most four production files, 600 lines total, and
// no production file over 350 lines.
func TestSnapshotHasOneExportTestFile(t *testing.T) {
	// No test file may live in a production subpackage, and the root may carry
	// at most its single export_test.go.
	for _, dir := range prodDirs {
		full := filepath.Join(snapshotRoot, dir)
		entries, err := os.ReadDir(full)
		if err != nil {
			t.Fatalf("read package dir %s: %v", full, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			if dir == "" && e.Name() == "export_test.go" {
				continue
			}
			if dir == "" {
				t.Errorf("internal/snapshot carries test file %s; behaviour tests belong in "+
					"internal/snapshot/tests and the slice may carry only one export_test.go", e.Name())
				continue
			}
			t.Errorf("%s/%s is a test file in a production directory; move it to %s/tests as "+
				"package tests", dirName(dir), e.Name(), snapshotRoot)
		}
	}

	// The slice root stays thin: at most four production files and 600 lines.
	rootFiles := productionFiles(t, snapshotRoot)
	if len(rootFiles) == 0 {
		t.Fatal("snapshot root has no production files: the thin-root check would pass vacuously")
	}
	if len(rootFiles) > 4 {
		t.Errorf("snapshot root has %d production files %v, want <= 4", len(rootFiles), rootFiles)
	}
	if lines := productionLines(t, snapshotRoot, rootFiles); lines > 600 {
		t.Errorf("snapshot root has %d production lines, want <= 600", lines)
	}

	// No single production file may grow past the 350-line cap, in the root or
	// any production subpackage.
	scannedFiles := 0
	for _, dir := range prodDirs {
		full := filepath.Join(snapshotRoot, dir)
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

// importsOf returns every import path in dir's non-test .go files, with the
// files that carry it.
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

// productionFiles lists the non-test Go files in dir, sorted.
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

// productionLines is the total line count of files in dir.
func productionLines(t *testing.T, dir string, files []string) int {
	t.Helper()
	total := 0
	for _, name := range files {
		total += countLines(t, filepath.Join(dir, name))
	}
	return total
}

// countLines counts the lines in path the way an editor does: a trailing
// newline ends the last line rather than starting an empty one.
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

// dirName names the root directory in test output; "" is unhelpful in a subtest.
func dirName(dir string) string {
	if dir == "" {
		return "<root>"
	}
	return dir
}
