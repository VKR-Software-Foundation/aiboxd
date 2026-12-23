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

const commandRoot = ".."

// prodDirs are the production directories of the command slice, in import order:
// the facade may import its own layers, and the layers import only downward.
// tests/ is deliberately absent: it is not production and has its own placement
// check below.
var prodDirs = []string{"", "ports", "store", "usecase"}

// expectedFiles is the closed production file set of each directory. A new file
// or a moved file must be reflected here deliberately, or the guard fails.
var expectedFiles = map[string][]string{
	"":        {"doc.go", "errors.go", "facade.go"},
	"ports":   {"agent.go", "deps.go", "exec_stream.go"},
	"store":   {"ledger.go", "record.go", "registry.go"},
	"usecase": {"exec.go", "kill.go", "run_command.go"},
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
			"aiboxd/internal/domain/command/ports",
			"aiboxd/internal/domain/command/store",
			"aiboxd/internal/domain/command/usecase",
			"aiboxd/internal/domain/sandbox",
		),
	},
	"ports": {
		stdlib: set("context", "errors", "fmt"),
		slices: set(
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/shared/kernel",
		),
	},
	"store": {
		stdlib: set("errors", "fmt", "sync"),
	},
	"usecase": {
		stdlib: set("context", "errors"),
		slices: set(
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/domain/command/ports",
		),
	},
}

// forbidden is the set of directions the slice must not grow back toward, for
// EVERY production directory.
var forbidden = map[string]bool{
	"aiboxd/cmd":                              true,
	"aiboxd/internal/domain/snapshot":         true,
	"aiboxd/internal/shared/image":            true,
	"aiboxd/internal/adapters/inbound/daemon": true,
	"aiboxd/internal/adapters/inbound/cli":    true,
	"aiboxd/internal/adapters/outbound/fake":  true,
}

// TestCommandImportsOnlyStdlibAndAllowed is the architectural guard for the
// command slice: a command runs one process in an already-ready guest, so it may
// reach only the standard library, the kernel's exit-code value, the sandbox
// aggregate it refuses by state, and its own layers. Every production directory
// is checked against its own closed list, and the root is a FACADE: aliases and
// forwarding constructors over ports, store and usecase, never a body.
//
// It must not import internal/domain/snapshot (a command does not capture a disk),
// may not import the HTTP adapter (the wire DTOs are the adapter's), and does
// NOT import internal/shared/image: the "image" in this slice is a locally-declared
// string field on Command, not the image reference type.
func TestCommandImportsOnlyStdlibAndAllowed(t *testing.T) {
	// The expected directory set is CLOSED: every production directory in
	// prodDirs plus tests/. A new subpackage must be added deliberately, with
	// its own closed allow-list in allowed.
	expectedDirs := map[string]bool{"tests": true}
	for _, dir := range prodDirs {
		if dir != "" {
			expectedDirs[dir] = true
		}
	}
	entries, err := os.ReadDir(commandRoot)
	if err != nil {
		t.Fatalf("read %s: %v", commandRoot, err)
	}
	seenDirs := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		seenDirs[name] = true
		if !expectedDirs[name] {
			t.Errorf("directory %q under the command root is not in the expected set; "+
				"add it to prodDirs with a closed allow-list deliberately", name)
		}
	}
	for name := range expectedDirs {
		if !seenDirs[name] {
			t.Errorf("expected directory %q is missing from %s; the guard would check a "+
				"package that no longer exists", name, commandRoot)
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

			files := productionFiles(t, filepath.Join(commandRoot, dir))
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

			seen := importsOf(t, filepath.Join(commandRoot, dir))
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
				if dir != "" && path == "aiboxd/internal/domain/command" {
					t.Errorf("%s imports the command facade (%v): the root wires the "+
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

// TestCommandHasOneExportTestFile is the test-placement and root-shape rule for
// this slice. The slice carries no root test files (the former white-box case
// lives in tests/ against the exported usecase seam), no production subpackage
// carries one either, and the root stays thin: at most four production files,
// 600 lines total, and no production file over 350 lines.
func TestCommandHasOneExportTestFile(t *testing.T) {
	// No test file may live in the slice root or in a production subpackage:
	// behaviour tests belong under tests/ as package tests.
	for _, dir := range prodDirs {
		full := filepath.Join(commandRoot, dir)
		entries, err := os.ReadDir(full)
		if err != nil {
			t.Fatalf("read package dir %s: %v", full, err)
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
				t.Errorf("%s/%s is a test file in a production directory; move it to %s/tests as "+
					"package tests", dirName(dir), e.Name(), commandRoot)
			}
		}
	}

	// The slice root stays thin: at most four production files and 600 lines.
	rootFiles := productionFiles(t, commandRoot)
	if len(rootFiles) == 0 {
		t.Fatal("command root has no production files: the thin-root check would pass vacuously")
	}
	if len(rootFiles) > 4 {
		t.Errorf("command root has %d production files %v, want <= 4", len(rootFiles), rootFiles)
	}
	if lines := productionLines(t, commandRoot, rootFiles); lines > 600 {
		t.Errorf("command root has %d production lines, want <= 600", lines)
	}

	// No single production file may grow past the 350-line cap, in the root or
	// any production subpackage.
	scannedFiles := 0
	for _, dir := range prodDirs {
		full := filepath.Join(commandRoot, dir)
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
