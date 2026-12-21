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

// artifactsRoot is the slice root; this test lives in its tests/ child.
const artifactsRoot = ".."

// prodDirs are the directories that hold PRODUCTION code, in import order: a
// directory may import only what its own list names, and the lists are written
// so the direction is downward (root -> {layout, registry, ingest, runner, disk,
// snapshots}; nothing reaches back up).
//
// tests/ and testkit/ are deliberately absent: they are not production, and the
// test packages get their own guard below.
var prodDirs = []string{"", "layout", "runner", "registry", "ingest", "disk", "snapshots"}

// testDirs are the test-only directories in this slice, relative to the slice
// root. Each holds package tests and no production code.
var testDirs = []string{"tests", "disk/tests", "registry/tests", "ingest/tests"}

// testAllowed is the CLOSED allow-list for the subpackage black-box test
// packages: they may reach only their slice's exported surface, the shared test
// harness and the standard library.
var testAllowed = map[string]map[string]bool{
	"disk/tests": set(
		"context", "errors", "os", "path/filepath", "sync", "testing",
		"aiboxd/internal/adapters/outbound/artifacts/disk",
		"aiboxd/internal/adapters/outbound/artifacts/runner",
		"aiboxd/internal/adapters/outbound/artifacts/testkit",
	),
	"registry/tests": set(
		"io", "testing",
		"aiboxd/internal/adapters/outbound/artifacts/registry",
		"aiboxd/internal/shared/image",
	),
	"ingest/tests": set(
		"context", "os", "path/filepath", "testing",
		"aiboxd/internal/adapters/outbound/artifacts/ingest",
		"aiboxd/internal/adapters/outbound/artifacts/runner",
		"aiboxd/internal/adapters/outbound/artifacts/testkit",
	),
}

// guard is one directory's CLOSED allow-list: every import it may have, and
// nothing else. A new import nobody considered fails the test.
type guard struct {
	stdlib  map[string]bool
	modules map[string]bool
	// slices are the module's own packages this directory may reach. Their
	// direction is part of the architecture, not an accident of what compiles.
	slices map[string]bool
}

// stdlib is the set most directories are allowed; it is spelled per directory
// rather than shared so widening one does not silently widen the rest.
func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// allowed maps each production directory to its guard.
//
// os/exec and syscall are allowed in the directories that genuinely shell out or
// stat inodes. They are named rather than inherited from a sibling rule: this
// adapter shells out to mkfs.ext4 and cp and calls lremovexattr, so borrowing
// another slice's "no exec, no syscall" rule would redden on day one against
// correct code.
var allowed = map[string]guard{
	// The facade: orchestration only. It must NOT pull the OCI/archive
	// libraries or syscall; those belong to the directories that use them.
	"": {
		stdlib: set(
			"context", "errors", "fmt", "os", "path/filepath", "sync", "time",
		),
		modules: set(
			// The user-namespace predicate is defaulted in New, so the facade
			// is where it is wired; the sanitiser that consults it lives in
			// ingest.
			"github.com/moby/sys/userns",
		),
		slices: set(
			"aiboxd/internal/adapters/outbound/artifacts/disk",
			"aiboxd/internal/adapters/outbound/artifacts/ingest",
			"aiboxd/internal/adapters/outbound/artifacts/layout",
			"aiboxd/internal/adapters/outbound/artifacts/registry",
			"aiboxd/internal/adapters/outbound/artifacts/runner",
			"aiboxd/internal/adapters/outbound/artifacts/snapshots",
			"aiboxd/internal/shared/image",
			"aiboxd/internal/shared/kernel",
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/domain/snapshot",
		),
	},
	// Path layout and naming: pure string work plus the ref value type.
	"layout": {
		stdlib: set(
			"crypto/sha256", "encoding/hex", "errors", "fmt", "path/filepath", "strings",
		),
		slices: set("aiboxd/internal/shared/image"),
	},
	// The exec runner, its command error and ErrReflinkUnsupported: stdlib only.
	"runner": {
		stdlib: set(
			"context", "errors", "os/exec", "strings",
		),
	},
	// The registry pull: the go-containerregistry client plus the ref type.
	"registry": {
		stdlib: set(
			"context", "fmt", "io",
		),
		modules: set(
			"github.com/google/go-containerregistry/pkg/authn",
			"github.com/google/go-containerregistry/pkg/name",
			"github.com/google/go-containerregistry/pkg/v1",
			"github.com/google/go-containerregistry/pkg/v1/remote",
		),
		slices: set("aiboxd/internal/shared/image"),
	},
	// Ingest: layer application, sanitising, xattr and resolv.conf. This is the
	// directory that legitimately needs containerd's archive and the raw
	// syscalls.
	"ingest": {
		stdlib: set(
			"archive/tar", "bytes", "context", "errors", "fmt", "io/fs", "os", "path/filepath", "strings", "syscall", "unsafe",
		),
		modules: set(
			"github.com/containerd/containerd/v2/pkg/archive",
		),
		slices: set(
			"aiboxd/internal/adapters/outbound/artifacts/registry",
			"aiboxd/internal/adapters/outbound/artifacts/runner",
			"aiboxd/internal/shared/image",
			"aiboxd/internal/shared/kernel",
			"aiboxd/internal/domain/sandbox",
		),
	},
	// The writable disk and the reflink cloner: sandbox value types, the image's
	// config, the user-namespace predicate and the runner it clones through.
	"disk": {
		stdlib: set(
			"context", "errors", "fmt", "os", "path/filepath", "strings",
		),
		modules: set(
			"github.com/moby/sys/userns",
		),
		slices: set(
			"aiboxd/internal/adapters/outbound/artifacts/layout",
			"aiboxd/internal/adapters/outbound/artifacts/runner",
			"aiboxd/internal/shared/image",
			"aiboxd/internal/shared/kernel",
			"aiboxd/internal/domain/sandbox",
		),
	},
	// Snapshots: preserve/reopen, the explicit snapshot store and the sweep.
	"snapshots": {
		stdlib: set(
			"context", "errors", "fmt", "io/fs", "os", "path/filepath",
		),
		slices: set(
			"aiboxd/internal/adapters/outbound/artifacts/disk",
			"aiboxd/internal/adapters/outbound/artifacts/ingest",
			"aiboxd/internal/adapters/outbound/artifacts/layout",
			"aiboxd/internal/adapters/outbound/artifacts/runner",
			"aiboxd/internal/shared/image",
			"aiboxd/internal/domain/sandbox",
			"aiboxd/internal/domain/snapshot",
		),
	},
}

// forbidden is the set of directions the slice must not grow back toward, for
// EVERY production directory.
var forbidden = map[string]bool{
	"aiboxd/cmd": true,
	"aiboxd/internal/adapters/outbound/runtime": true,
	"aiboxd/internal/adapters/outbound/network": true,
	"aiboxd/internal/adapters/outbound/fake":    true,
	"aiboxd/internal/domain/command":            true,
	"aiboxd/internal/domain/guestfs":            true,
	"aiboxd/internal/composition/wiring":        true,
	"aiboxd/internal/adapters/inbound/daemon":   true,
	"aiboxd/internal/adapters/inbound/cli":      true,
}

// TestArtifactsImportsOnlyItsAllowedSiblings is the architectural guard for this
// slice: the artifacts adapter sits below the use cases, so it may reach only
// downward, and the SPLIT into subpackages must not turn into a cycle or a
// back-edge. Every production directory is checked against its own closed list.
func TestArtifactsImportsOnlyItsAllowedSiblings(t *testing.T) {
	// The adapter-shaped home is gone for good.
	if _, err := os.Stat(filepath.Join(artifactsRoot, "..", "..", "artifacts")); !os.IsNotExist(err) {
		t.Errorf("internal/adapters/artifacts exists again; P4 moved it to " +
			"internal/adapters/outbound/artifacts and a shim beside the new home is a second " +
			"import path to the same adapter")
	}

	for _, dir := range prodDirs {
		t.Run("dir="+dirName(dir), func(t *testing.T) {
			g, ok := allowed[dir]
			if !ok {
				t.Fatalf("no allow-list for production directory %q: the guard would pass "+
					"vacuously", dirName(dir))
			}
			seen := importsOf(t, dir)
			if len(seen) == 0 {
				t.Fatalf("found no imports in %s: the walk is looking in the wrong "+
					"directory, so it would pass vacuously", filepath.Join(artifactsRoot, dir))
			}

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
				switch {
				case g.stdlib[path], g.modules[path], g.slices[path]:
					continue
				}
				t.Errorf("%s imports %q in %v, which is not in its closed allow-list",
					dirName(dir), path, seen[path])
			}
		})
	}
	for _, dir := range []string{"disk/tests", "registry/tests", "ingest/tests"} {
		t.Run("tests="+dir, func(t *testing.T) {
			g, ok := testAllowed[dir]
			if !ok {
				t.Fatalf("no allow-list for test directory %q: the guard would pass vacuously", dir)
			}
			seen := testImportsOf(t, dir)
			if len(seen) == 0 {
				t.Fatalf("found no test imports in %s: the walk is looking in the wrong "+
					"directory, so it would pass vacuously", dir)
			}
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
				if !g[path] {
					t.Errorf("%s imports %q in %v, which is not in its closed allow-list",
						dir, path, seen[path])
				}
			}
		})
	}
}

// testImportsOf returns every import path in dir's _test.go files, with the
// files that carry it.
func testImportsOf(t *testing.T, dir string) map[string][]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(artifactsRoot, dir))
	if err != nil {
		t.Fatalf("read test dir %s: %v", filepath.Join(artifactsRoot, dir), err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(artifactsRoot, dir, name), nil, parser.ImportsOnly)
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

// importsOf returns every import path in dir's non-test .go files, with the
// files that carry it.
func importsOf(t *testing.T, dir string) map[string][]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(artifactsRoot, dir))
	if err != nil {
		t.Fatalf("read package dir %s: %v", filepath.Join(artifactsRoot, dir), err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(artifactsRoot, dir, name), nil, parser.ImportsOnly)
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

// dirName names the root directory in test output; "" is unhelpful in a subtest.
func dirName(dir string) string {
	if dir == "" {
		return "<root>"
	}
	return dir
}

// TestNoSubpackageImportsTheArtifactsRoot is the no-cycle rule stated on its own,
// because a cycle is the one structural break the per-directory lists cannot
// express: the root legitimately imports every subpackage, so
// "aiboxd/internal/adapters/outbound/artifacts" being allowed SOMEWHERE is not
// allowed anywhere below it.
func TestNoSubpackageImportsTheArtifactsRoot(t *testing.T) {
	const root = "aiboxd/internal/adapters/outbound/artifacts"
	for _, dir := range prodDirs {
		if dir == "" {
			continue
		}
		for path, files := range importsOf(t, dir) {
			if path == root {
				t.Errorf("%s imports the artifacts facade (%v): the root wires the "+
					"subpackages, never the other way round — a back-edge is a cycle",
					dirName(dir), files)
			}
		}
	}
}

// TestTestkitIsNotProduction fails if any production directory imports the test
// harness. testkit exists so the five test packages share one fixture; importing
// it from production would make testing code part of the binary.
func TestTestkitIsNotProduction(t *testing.T) {
	const testkit = "aiboxd/internal/adapters/outbound/artifacts/testkit"
	for _, dir := range prodDirs {
		for path, files := range importsOf(t, dir) {
			if path == testkit {
				t.Errorf("%s imports testkit (%v): the shared harness is for tests only",
					dirName(dir), files)
			}
		}
	}
}

// TestTestkitImportsNoTestingPackage fails if the shared test harness starts
// depending on testing: testkit is a non-test package, so its helpers must take
// and return plain values and leave every t.Skip/t.Fatal decision to the
// _test.go callers.
func TestTestkitImportsNoTestingPackage(t *testing.T) {
	scanned := productionFiles(t, filepath.Join(artifactsRoot, "testkit"))
	if len(scanned) == 0 {
		t.Fatal("testkit holds no .go files: the testing-dependency guard would pass vacuously")
	}
	for path, files := range importsOf(t, "testkit") {
		if path == "testing" {
			t.Errorf("testkit imports testing (%v): helpers must return errors and let the "+
				"_test.go callers decide to skip or fail", files)
		}
	}
}

// TestEveryProductionDirIsGuarded fails when a new production directory appears
// without being added to prodDirs, when a directory expected to hold tests or
// fixtures is missing, or when the thin-root caps are exceeded: an unlisted
// directory is an unchecked one and a fat root is the split's reason to exist.
func TestEveryProductionDirIsGuarded(t *testing.T) {
	// The expected directory set is CLOSED: every production directory in
	// prodDirs plus the two test-only trees. A new subpackage must be added
	// deliberately, with its own closed allow-list in allowed.
	expectedDirs := map[string]bool{
		"tests":   true,
		"testkit": true,
	}
	for _, dir := range prodDirs {
		if dir != "" {
			expectedDirs[dir] = true
		}
	}
	entries, err := os.ReadDir(artifactsRoot)
	if err != nil {
		t.Fatalf("read %s: %v", artifactsRoot, err)
	}
	seenDirs := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		seenDirs[name] = true
		if !expectedDirs[name] {
			t.Errorf("directory %q under the artifacts root is not in the expected set; "+
				"add it to prodDirs with a closed allow-list deliberately", name)
		}
	}
	for name := range expectedDirs {
		if !seenDirs[name] {
			t.Errorf("expected directory %q is missing from %s; the guard would check a "+
				"package that no longer exists", name, artifactsRoot)
		}
	}

	// No test file may live in a production directory: tests belong under
	// tests/ as package tests.
	testScanned := 0
	for _, dir := range prodDirs {
		full := filepath.Join(artifactsRoot, dir)
		dirEntries, err := os.ReadDir(full)
		if err != nil {
			t.Fatalf("read package dir %s: %v", full, err)
		}
		for _, e := range dirEntries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			testScanned++
			if strings.HasSuffix(e.Name(), "_test.go") {
				t.Errorf("%s/%s is a test file in production directory %s; move it to tests/ as "+
					"package tests", dirName(dir), e.Name(), dirName(dir))
			}
		}
	}
	if testScanned == 0 {
		t.Fatal("scanned no production Go file, so the test placement rule was never checked")
	}

	// Every test directory must exist and hold at least one test file.
	for _, rel := range testDirs {
		entries, err := os.ReadDir(filepath.Join(artifactsRoot, rel))
		if err != nil {
			t.Errorf("expected test directory %q missing: %v", rel, err)
			continue
		}
		testFiles := 0
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
				testFiles++
			}
		}
		if testFiles == 0 {
			t.Errorf("%s holds no *_test.go files: the test directory is vacuous", rel)
		}
	}

	// The slice root stays thin: at most four production files and 600 lines.
	rootFiles := productionFiles(t, artifactsRoot)
	if len(rootFiles) == 0 {
		t.Fatal("artifacts root has no production files: the thin-root check would pass vacuously")
	}
	if len(rootFiles) > 4 {
		t.Errorf("artifacts root has %d production files %v, want <= 4", len(rootFiles), rootFiles)
	}
	if lines := productionLines(t, artifactsRoot, rootFiles); lines > 600 {
		t.Errorf("artifacts root has %d production lines, want <= 600", lines)
	}

	// No single production file may grow past the 350-line cap, in the root or
	// any production subpackage.
	scannedFiles := 0
	for _, dir := range prodDirs {
		full := filepath.Join(artifactsRoot, dir)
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
