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

const guestfsRoot = ".."

// prodDirs are the production directories of the guestfs slice, in import
// order: the facade may import its own layers, and the layers import only
// downward. tests/ is deliberately absent: it is not production and has its own
// placement check below.
var prodDirs = []string{"", "model", "ports", "store", "usecase"}

// expectedFiles is the closed production file set of each directory. A new file
// or a moved file must be reflected here deliberately, or the guard fails.
var expectedFiles = map[string][]string{
	"":        {"doc.go", "errors.go", "facade.go"},
	"model":   {"decode.go", "errors.go", "limits.go", "mkdir.go", "paths.go", "spec.go", "staging.go", "write_argv.go", "write_plan.go"},
	"ports":   {"deps.go", "ports.go"},
	"store":   {"staging.go"},
	"usecase": {"service.go", "write.go"},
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
		stdlib: set("io"),
		slices: set(
			"aiboxd/internal/domain/guestfs/model",
			"aiboxd/internal/domain/guestfs/ports",
			"aiboxd/internal/domain/guestfs/store",
			"aiboxd/internal/domain/guestfs/usecase",
		),
	},
	"model": {
		stdlib: set(
			"archive/tar",
			"bytes",
			"compress/gzip",
			"crypto/sha256",
			"encoding/base64",
			"encoding/hex",
			"errors",
			"fmt",
			"io",
			"path",
			"strings",
		),
	},
	"ports": {
		stdlib: set("errors", "fmt"),
		slices: set("aiboxd/internal/domain/guestfs/model"),
	},
	"store": {
		stdlib: set("sync/atomic"),
		slices: set("aiboxd/internal/domain/guestfs/model"),
	},
	"usecase": {
		stdlib: set("fmt"),
		slices: set(
			"aiboxd/internal/domain/guestfs/model",
			"aiboxd/internal/domain/guestfs/ports",
		),
	},
}

// forbidden is the set of directions the slice must not grow back toward, for
// EVERY production directory.
var forbidden = map[string]bool{
	"aiboxd/cmd":                              true,
	"aiboxd/internal/domain/command":          true,
	"aiboxd/internal/domain/sandbox":          true,
	"aiboxd/internal/domain/snapshot":         true,
	"aiboxd/internal/shared/image":            true,
	"aiboxd/internal/adapters/inbound/daemon": true,
	"aiboxd/internal/adapters/inbound/cli":    true,
	"aiboxd/internal/adapters/outbound/fake":  true,
}

// TestGuestfsImportsOnlyStdlibAndAllowed is the architectural guard for this
// slice: it owns the filesystem rules (tar.gz decode, the size caps, the
// path-escape refusal and the argv that installs a file), so it may reach only
// the standard library and its own layers.
//
// Every production directory is checked against its own closed list, and the
// root is a FACADE: aliases and forwarding wrappers over model, ports, store and
// usecase, never a body.
//
// It must not import any adapter, the command slice, or the sandbox lifecycle:
// the fs routes are served by an adapter, and this slice BUILDS command values
// rather than running one.
//
// The check is a CLOSED allow-list, which is the only form that also fails on a
// NEW import nobody considered.
func TestGuestfsImportsOnlyStdlibAndAllowed(t *testing.T) {
	// The expected directory set is CLOSED: every production directory in
	// prodDirs plus tests/. A new subpackage must be added deliberately, with
	// its own closed allow-list in allowed.
	expectedDirs := map[string]bool{"tests": true}
	for _, dir := range prodDirs {
		if dir != "" {
			expectedDirs[dir] = true
		}
	}
	entries, err := os.ReadDir(guestfsRoot)
	if err != nil {
		t.Fatalf("read %s: %v", guestfsRoot, err)
	}
	seenDirs := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		seenDirs[name] = true
		if !expectedDirs[name] {
			t.Errorf("directory %q under the guestfs root is not in the expected set; "+
				"add it to prodDirs with a closed allow-list deliberately", name)
		}
	}
	for name := range expectedDirs {
		if !seenDirs[name] {
			t.Errorf("expected directory %q is missing from %s; the guard would check a "+
				"package that no longer exists", name, guestfsRoot)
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

			files := productionFiles(t, filepath.Join(guestfsRoot, dir))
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

			seen := importsOf(t, filepath.Join(guestfsRoot, dir))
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
				if dir != "" && path == "aiboxd/internal/domain/guestfs" {
					t.Errorf("%s imports the guestfs facade (%v): the root wires the "+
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

// TestGuestfsHasOneExportTestFile is the test-placement and root-shape rule for
// this slice: behaviour tests live in internal/domain/guestfs/tests (package
// tests), no production directory carries a test file, the root carries NO
// export_test.go (the decode probe is driven through exported
// model.DecompressedCounter), and the root stays thin: at most four production
// files, 600 lines total, and no production file over 350 lines.
func TestGuestfsHasOneExportTestFile(t *testing.T) {
	for _, dir := range prodDirs {
		full := filepath.Join(guestfsRoot, dir)
		entries, err := os.ReadDir(full)
		if err != nil {
			t.Fatalf("read package dir %s: %v", full, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			if dir == "" {
				t.Errorf("internal/guestfs carries test file %s; behaviour tests belong in "+
					"internal/guestfs/tests and the root carries no export_test.go", e.Name())
				continue
			}
			t.Errorf("%s/%s is a test file in a production directory; move it to %s/tests as "+
				"package tests", dirName(dir), e.Name(), guestfsRoot)
		}
	}

	// The slice root stays thin: at most four production files and 600 lines.
	rootFiles := productionFiles(t, guestfsRoot)
	if len(rootFiles) == 0 {
		t.Fatal("guestfs root has no production files: the thin-root check would pass vacuously")
	}
	if len(rootFiles) > 4 {
		t.Errorf("guestfs root has %d production files %v, want <= 4", len(rootFiles), rootFiles)
	}
	if lines := productionLines(t, guestfsRoot, rootFiles); lines > 600 {
		t.Errorf("guestfs root has %d production lines, want <= 600", lines)
	}

	// No single production file may grow past the 350-line cap, in the root or
	// any production subpackage.
	scannedFiles := 0
	for _, dir := range prodDirs {
		full := filepath.Join(guestfsRoot, dir)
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
