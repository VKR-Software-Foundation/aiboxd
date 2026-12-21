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

// TestNetworkImportsOnlyItsAllowedSiblings is the architectural guard for this
// slice: the network adapter sits below the use cases, so it may reach only
// downward — the standard library and the one slice whose port it implements
// (internal/domain/sandbox).
//
// The slice is now split into sibling packages (ports, naming, firewall,
// egress) with the root package as the public adapter facade. Each directory
// therefore gets its OWN closed allow-list, so a subpackage cannot quietly
// reach sideways or back up into the root: that would re-create the flat
// package this split exists to remove, and the cycle would be invisible to any
// test that only exercises an attach.
//
// Every list is CLOSED — the only form that also fails on a NEW stdlib import
// nobody considered. os/exec and syscall appear where they are actually needed
// (the root runner, the naming netlink constants) and are named deliberately,
// not inherited from another slice's blanket ban.
func TestNetworkImportsOnlyItsAllowedSiblings(t *testing.T) {
	// stdlib names every standard-library package the slice may import at all.
	//
	// It is a union across the five packages, kept CLOSED so a NEW stdlib import
	// nobody considered still fails, but the union is only as tight as the
	// loosest package. sync is here because of testkit specifically: its fake
	// runner guards its recorded history with a mutex, so ../testkit's own entry
	// in dirs is what keeps the allowance from spreading.
	stdlib := set(
		"context",
		"crypto/sha256",
		"encoding/hex",
		"errors",
		"fmt",
		"net",
		"os",
		"os/exec",
		"path/filepath",
		"strconv",
		"strings",
		"sync",
		"syscall",
		"time",
	)

	// dirs is the closed allow-list per directory, relative to this tests/ dir.
	//
	// The direction is one-way and acyclic:
	//
	//	ports     (stdlib)
	//	naming    (stdlib)
	//	firewall  -> ports
	//	egress    -> ports, naming, firewall, sandbox/model
	//	reconcile -> naming, ports
	//	testkit   -> ports
	//	root      -> ports, naming, firewall, egress, reconcile, sandbox/model, sandbox/ports
	//
	// No subpackage may import the root package, and nothing outside the slice
	// may be reached in any direction.
	//
	// testkit is listed even though it is a test-only home: its imports are
	// compiled into every test that uses the fakes, so leaving it out made it
	// the one directory a "reach up into the root" mutation could hide in (the
	// fakes would then depend on the adapter they stand in for). Its own list is
	// the narrowest of the five, and a second test keeps testkit out of every
	// OTHER directory's production imports — the two guards are complements.
	dirs := map[string]map[string]bool{
		"..": set(
			"aiboxd/internal/domain/sandbox/model",
			"aiboxd/internal/domain/sandbox/ports",
			"aiboxd/internal/adapters/outbound/network/ports",
			"aiboxd/internal/adapters/outbound/network/naming",
			"aiboxd/internal/adapters/outbound/network/firewall",
			"aiboxd/internal/adapters/outbound/network/egress",
			"aiboxd/internal/adapters/outbound/network/reconcile",
		),
		"../ports":  set(),
		"../naming": set(),
		"../firewall": set(
			"aiboxd/internal/adapters/outbound/network/ports",
		),
		"../egress": set(
			"aiboxd/internal/adapters/outbound/network/ports",
			"aiboxd/internal/adapters/outbound/network/naming",
			"aiboxd/internal/adapters/outbound/network/firewall",
			"aiboxd/internal/domain/sandbox/model",
		),
		// reconcile is the startup namespace sweep: it may name the naming
		// slice for the handle family and ports for the shared error values.
		"../reconcile": set(
			"aiboxd/internal/adapters/outbound/network/naming",
			"aiboxd/internal/adapters/outbound/network/ports",
		),
		// testkit's fakes implement ports.Runner and ports.FirewallTool, so ports
		// is the only in-module package they are allowed to name. Reaching the
		// root adapter would make the fake depend on the thing it fakes, and
		// reaching egress/firewall would let a fixture pin implementation
		// details the production seams deliberately hide.
		"../testkit": set(
			"aiboxd/internal/adapters/outbound/network/ports",
		),
	}

	// These are the directions the slice must not grow back toward.
	forbidden := map[string]bool{
		"aiboxd/cmd": true,
		"aiboxd/internal/adapters/outbound/runtime":   true,
		"aiboxd/internal/adapters/outbound/artifacts": true,
		"aiboxd/internal/adapters/outbound/fake":      true,
		"aiboxd/internal/domain/snapshot":             true,
		"aiboxd/internal/domain/command":              true,
		"aiboxd/internal/domain/guestfs":              true,
		"aiboxd/internal/shared/image":                true,
		"aiboxd/internal/shared/kernel":               true,
	}

	// The adapter-shaped home is gone for good: a shim beside the new one would be
	// a second import path to the same code.
	if _, err := os.Stat(filepath.Join("..", "..", "..", "network")); !os.IsNotExist(err) {
		t.Errorf("internal/adapters/network exists again; P4 moved it to " +
			"internal/adapters/outbound/network and a shim beside the new home is a second " +
			"import path to the same adapter")
	}

	checked := 0
	for dir, local := range dirs {
		seen := scanImports(t, dir)
		checked++
		var paths []string
		for path := range seen {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			if forbidden[path] {
				t.Errorf("%s: forbidden import %q in %v", dir, path, seen[path])
				continue
			}
			if local[path] {
				continue
			}
			if strings.Contains(path, ".") {
				t.Errorf("%s imports %q in %v, which is outside %s's closed "+
					"allow-list %v", dir, path, seen[path], dir, sortedKeys(local))
				continue
			}
			if !stdlib[path] {
				t.Errorf("%s imports %q in %v, which is not in the shared allowed "+
					"set %v", dir, path, seen[path], sortedKeys(stdlib))
			}
		}
	}
	if checked != len(dirs) {
		t.Fatalf("checked %d directories, want %d: the guard would pass vacuously",
			checked, len(dirs))
	}
}

// TestNetworkPackageDirsExist pins the split itself. Without it, a directory
// deleted in a refactor would leave scanImports returning no files, and a
// per-dir allow-list over zero files passes for the wrong reason.
func TestNetworkPackageDirsExist(t *testing.T) {
	dirs := []string{"..", "../ports", "../naming", "../firewall", "../egress", "../reconcile", "../testkit"}
	for _, dir := range dirs {
		files := scanImports(t, dir)
		if len(files) == 0 {
			t.Errorf("%s has no production imports: the package was emptied or "+
				"moved, so the slice is not the shape the split promised", dir)
		}
	}

	// Tests live only under tests/. A *_test.go in a production directory
	// would be compiled into that package and could reach unexported state
	// without going through a named seam.
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read package dir %s: %v", dir, err)
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
				t.Errorf("%s/%s is a test file in a production directory; tests belong under tests/",
					dir, e.Name())
			}
		}
	}

	// The root stays thin: at most four production files and 600 lines total.
	rootFiles := productionFiles(t, "..")
	if len(rootFiles) > 4 {
		t.Errorf("root has %d production files %v, want <= 4", len(rootFiles), rootFiles)
	}
	if lines := productionLines(t, "..", rootFiles); lines > 600 {
		t.Errorf("root has %d production lines, want <= 600", lines)
	}

	// No single production file may grow past the 350-line cap.
	scannedFiles := 0
	for _, dir := range dirs {
		for _, name := range productionFiles(t, dir) {
			scannedFiles++
			if n := countLines(t, filepath.Join(dir, name)); n > 350 {
				t.Errorf("%s/%s is %d lines, want <= 350", dir, name, n)
			}
		}
	}
	if scannedFiles == 0 {
		t.Fatal("scanned no production files: the line cap would pass vacuously")
	}
}

// TestTestkitIsNeverAProductionImport keeps the fakes out of shipped code:
// testkit is a test-only home, so no production file in the slice may import
// it.
func TestTestkitIsNeverAProductionImport(t *testing.T) {
	scanned := 0
	for _, dir := range []string{"..", "../ports", "../naming", "../firewall", "../egress", "../reconcile"} {
		seen := scanImports(t, dir)
		scanned += len(seen)
		for path, files := range seen {
			if strings.HasSuffix(path, "network/testkit") || path == "aiboxd/internal/adapters/outbound/network/testkit" {
				t.Errorf("%s: production file(s) %v import the testkit package; "+
					"fakes belong to tests only", dir, files)
			}
		}
	}
	// Non-vacuity: the loop above proves absence only over what it actually
	// parsed. If every scanImports returned nothing (a moved tree), "no file
	// imports testkit" would be true and meaningless.
	if scanned == 0 {
		t.Fatal("scanned no production imports at all across .., ../ports, ../naming, " +
			"../firewall, ../egress, ../reconcile: an empty scan makes the absence assertion vacuous")
	}
}

// scanImports parses every non-test Go file in dir and returns import path ->
// files naming it. It fails the test rather than reporting quietly when the
// directory cannot be read.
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

func scanImports(t *testing.T, dir string) map[string][]string {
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
			t.Fatalf("parse %s/%s: %v", dir, name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s/%s: unquote %s: %v", dir, name, imp.Path.Value, err)
			}
			seen[path] = append(seen[path], name)
		}
	}
	return seen
}

func set(items ...string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
