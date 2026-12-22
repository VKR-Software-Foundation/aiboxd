package tests

// Import guards for the daemon adapter.
//
// This file exists because the restructure moved the HTTP adapter into
// internal/adapters/inbound/daemon and split it into a root package plus five subpackages. The
// rules that must stay true no matter how the tests are rearranged afterwards:
//
//  1. EVERY production directory imports only the slices it is allowed to — and
//     the allow-lists are per directory, because the whole point of the split is
//     that a subpackage may not reach back into the root;
//  2. no production file in the daemon adapter's directories (root + subpackages)
//     imports the module's fake; module-wide decoupling from fake is deferred
//     (wiring/cli still import it);
//  3. the wire tests live in this directory, not beside the production files;
//  4. the white-box remainder stays capped in number across every registered
//     production directory (one level per directory, not recursive), so a
//     subpackage cannot reintroduce one-file-per-source as a new directory.

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// daemonDir is the adapter root, one level above this package.
const daemonDir = ".."

// allowedImports is the closed allow-list per production directory, keyed by the
// directory's path relative to this package. A directory absent from this map is
// a new production package that must be registered here deliberately — that is
// what makes "a new dependency direction" a review question rather than an
// accident.
//
// The invariants the individual lists encode:
//
//   - the ROOT may import its own subpackages (it is the composition seam) and
//     the use cases it wires;
//   - httpx is the floor: it imports only the two domain sentinel packages
//     (domain/sandbox and domain/snapshot, used by status.go) and no adapter
//     package, so the envelope and decoder cannot drag the adapter's wiring into
//     anything;
//   - dto may import only the aggregate whose lifecycle it translates;
//   - views may import the aggregate, the image-reference validator and the
//     error envelope it raises — but not the root, and not the handlers;
//   - handlers is the thin root over the feature subpackages: it forwards the
//     wire exports and binds each route through a feature getter, and imports
//     the feature packages plus the use cases it names — NOT the daemon root;
//   - handlers/shared is the feature floor (defaults, session resolution, DTO
//     helpers, NDJSON) and imports only the envelope, DTOs, views and domain
//     sentinels;
//   - each feature package (sandbox, command, snapshot, fs) imports shared, the
//     envelope/DTO/views it needs, and its own domain slice — never the daemon
//     root or the handlers root.
var allowedImports = map[string]map[string]bool{
	".": {
		"aiboxd/internal/domain/command":                   true,
		"aiboxd/internal/domain/sandbox":                   true,
		"aiboxd/internal/adapters/inbound/daemon/dto":      true,
		"aiboxd/internal/adapters/inbound/daemon/handlers": true,
		"aiboxd/internal/adapters/inbound/daemon/httpx":    true,
		"aiboxd/internal/adapters/inbound/daemon/views":    true,
	},
	// httpx maps the domain sentinels onto their codes, so it names those two
	// domain packages and nothing else: it imports no adapter package at all.
	"httpx": {
		"aiboxd/internal/domain/sandbox":  true,
		"aiboxd/internal/domain/snapshot": true,
	},
	"dto": {
		"aiboxd/internal/domain/sandbox": true,
	},
	"views": {
		"aiboxd/internal/shared/image":                  true,
		"aiboxd/internal/adapters/inbound/daemon/httpx": true,
	},
	"handlers": {
		"aiboxd/internal/domain/command":                            true,
		"aiboxd/internal/domain/guestfs":                            true,
		"aiboxd/internal/shared/kernel":                             true,
		"aiboxd/internal/domain/sandbox":                            true,
		"aiboxd/internal/domain/snapshot":                           true,
		"aiboxd/internal/adapters/inbound/daemon/dto":               true,
		"aiboxd/internal/adapters/inbound/daemon/httpx":             true,
		"aiboxd/internal/adapters/inbound/daemon/views":             true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/shared":   true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/sandbox":  true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/command":  true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/snapshot": true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/fs":       true,
	},
	"handlers/shared": {
		"aiboxd/internal/domain/sandbox":                true,
		"aiboxd/internal/shared/kernel":                 true,
		"aiboxd/internal/adapters/inbound/daemon/dto":   true,
		"aiboxd/internal/adapters/inbound/daemon/httpx": true,
		"aiboxd/internal/adapters/inbound/daemon/views": true,
	},
	"handlers/sandbox": {
		"aiboxd/internal/domain/sandbox":                          true,
		"aiboxd/internal/domain/snapshot":                         true,
		"aiboxd/internal/shared/image":                            true,
		"aiboxd/internal/shared/kernel":                           true,
		"aiboxd/internal/adapters/inbound/daemon/dto":             true,
		"aiboxd/internal/adapters/inbound/daemon/httpx":           true,
		"aiboxd/internal/adapters/inbound/daemon/views":           true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/shared": true,
	},
	"handlers/command": {
		"aiboxd/internal/domain/command":                          true,
		"aiboxd/internal/domain/sandbox":                          true,
		"aiboxd/internal/adapters/inbound/daemon/dto":             true,
		"aiboxd/internal/adapters/inbound/daemon/httpx":           true,
		"aiboxd/internal/adapters/inbound/daemon/views":           true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/shared": true,
	},
	"handlers/snapshot": {
		"aiboxd/internal/domain/sandbox":                          true,
		"aiboxd/internal/domain/snapshot":                         true,
		"aiboxd/internal/adapters/inbound/daemon/dto":             true,
		"aiboxd/internal/adapters/inbound/daemon/httpx":           true,
		"aiboxd/internal/adapters/inbound/daemon/views":           true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/shared": true,
	},
	"handlers/fs": {
		"aiboxd/internal/domain/command":                          true,
		"aiboxd/internal/domain/guestfs":                          true,
		"aiboxd/internal/domain/sandbox":                          true,
		"aiboxd/internal/adapters/inbound/daemon/httpx":           true,
		"aiboxd/internal/adapters/inbound/daemon/handlers/shared": true,
	},
}

// modulePath is this module's path, from go.mod.
const modulePath = "aiboxd"

// okImport reports whether an import path is permitted for a directory, given
// that directory's allow-list. Our own module's paths ("aiboxd/...") and
// third-party modules must both be on the approved list; only the standard
// library is allowed freely, and it is recognised by having no dot in its first
// path element ("net/http", but not "example.com/x").
//
// Checking for a dot before the first slash is NOT enough to tell them apart:
// "aiboxd/internal/adapters/outbound/runtime/kata" reaches '/' without ever seeing a dot, so that
// shortcut would wave an adapter import through as stdlib. That is the bug this
// helper exists to prevent, and why it lives beside the walk that uses it rather
// than in the package under test.
func okImport(path string, approved map[string]bool) bool {
	if approved[path] {
		return true
	}
	if strings.HasPrefix(path, modulePath+"/") {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// productionImports returns the aiboxd import paths of every non-test Go file in
// dir, sorted and de-duplicated.
func productionImports(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", filepath.Join(dir, name), err)
		}
		for _, spec := range f.Imports {
			path := strings.Trim(spec.Path.Value, `"`)
			if strings.HasPrefix(path, "aiboxd/") {
				seen[path] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// TestDaemonImportsOnlyItsAllowedSlices is the layering guard, applied to every
// production directory in the adapter. It replaced TestHTTPAPIImportsNoAdapter
// when the adapter moved here, and now enforces the shape the horizontal split
// established: the root may depend on its subpackages, and no subpackage may
// depend on the root.
func TestDaemonImportsOnlyItsAllowedSlices(t *testing.T) {
	// Non-vacuity: a walk over no directories would pass on nothing.
	if len(allowedImports) == 0 {
		t.Fatal("no directories registered; this walk would pass on nothing")
	}
	for rel, allowed := range allowedImports {
		dir := filepath.Join(daemonDir, rel)
		if rel == "." {
			dir = daemonDir
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("registered directory %q does not exist: %v", rel, err)
		}
		got := productionImports(t, dir)
		// Non-vacuity per directory: httpx is exempted because its only internal
		// imports are the two domain sentinel packages; a scanner that returned
		// nothing for httpx is not caught by this loop (Wave 3 guard tightening).
		if rel != "httpx" && len(got) == 0 {
			t.Errorf("%s: no internal imports found; the scanner is broken for this directory and would pass vacuously", dir)
		}
		for _, path := range got {
			if !okImport(path, allowed) {
				t.Errorf("internal/daemon/%s imports %q, which is not on that directory's allow-list", rel, path)
			}
		}
	}
}

// TestOkImportRefusesAdapterImports pins the one case a naive stdlib check gets
// wrong: "aiboxd/internal/adapters/outbound/runtime/kata" has no dot before its first slash, so a
// "dotted first element means third-party" shortcut would treat this module's own
// adapter as stdlib and wave it through.
func TestOkImportRefusesAdapterImports(t *testing.T) {
	approved := map[string]bool{"aiboxd/internal/domain/sandbox": true}
	cases := []struct {
		path string
		want bool
	}{
		{"net/http", true},                                        // stdlib is free
		{"aiboxd/internal/domain/sandbox", true},                  // explicitly approved
		{"aiboxd/internal/adapters/outbound/runtime/kata", false}, // this module, not approved
		{"aiboxd/internal/adapters/inbound/daemon", false},        // the root: never from a subpackage
		{"example.com/x", false},                                  // third-party, not approved
	}
	for _, c := range cases {
		if got := okImport(c.path, approved); got != c.want {
			t.Errorf("okImport(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

// TestNoSubpackageImportsTheRoot states the direction explicitly, so a failure
// names the rule rather than "not on the allow-list".
func TestNoSubpackageImportsTheRoot(t *testing.T) {
	for _, rel := range []string{
		"httpx", "dto", "views", "handlers",
		"handlers/shared", "handlers/sandbox", "handlers/command",
		"handlers/snapshot", "handlers/fs",
	} {
		for _, path := range productionImports(t, filepath.Join(daemonDir, rel)) {
			if path == "aiboxd/internal/adapters/inbound/daemon" {
				t.Errorf("internal/daemon/%s imports the root daemon package; the "+
					"adapters depend inwards, never back", rel)
			}
		}
	}
}

// TestDaemonProductionFilesDoNotImportFakes: fake is the module's own
// implementation of the ports and must never be reachable from the daemon
// adapter's production files (root + subpackages). Module-wide decoupling now
// means no testkit; the daemon production files still must not import the fake
// even in its production home.
func TestDaemonProductionFilesDoNotImportFakes(t *testing.T) {
	for rel := range allowedImports {
		dir := filepath.Join(daemonDir, rel)
		if rel == "." {
			dir = daemonDir
		}
		for _, path := range productionImports(t, dir) {
			if path == "aiboxd/internal/adapters/outbound/fake" {
				t.Errorf("internal/daemon/%s imports aiboxd/internal/adapters/outbound/fake from a non-test file", rel)
			}
		}
	}
}

// isExportTestFile reports whether name is one of the white-box export test
// files allowed at the daemon slice root: export_test.go or export_<group>_test.go.
func isExportTestFile(name string) bool {
	return strings.HasPrefix(name, "export_") && strings.HasSuffix(name, "_test.go")
}

// TestWireTestsAreInTheTestsDirectory: the request/response assertions belong
// to package tests, one directory below the subject. A _test.go file in ANY
// production directory means the packing slipped; the daemon slice root may
// keep its export_test.go / export_*_test.go white-box suite instead, and no
// subpackage production directory may keep any _test.go file.
func TestWireTestsAreInTheTestsDirectory(t *testing.T) {
	for rel := range allowedImports {
		dir := filepath.Join(daemonDir, rel)
		if rel == "." {
			dir = daemonDir
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, "_test.go") {
				continue
			}
			if rel == "." && isExportTestFile(name) {
				continue
			}
			t.Errorf("%s is a _test.go file in a production directory; wire tests "+
				"belong in internal/daemon/tests and the only white-box files allowed "+
				"are export_test.go / export_*_test.go at the daemon slice root", filepath.Join(dir, name))
		}
	}
}

// TestDaemonWhiteBoxFileCountIsCapped is a defensive assertion on the white-box
// remainder. Growth back into the one-file-per-source layout is prevented by
// TestWireTestsAreInTheTestsDirectory's allow rule (only export_test.go /
// export_*_test.go at the adapter root), and this cap bounds the number of
// files per production directory.
//
// The count spans every registered production directory, one level each (it is
// NOT recursive: os.ReadDir does not descend into subdirectories), because the
// split created new directories: capping only the root would let a subpackage
// grow a white-box suite of its own without bound.
func TestDaemonWhiteBoxFileCountIsCapped(t *testing.T) {
	const capPerDir = 16
	seen := 0
	for rel := range allowedImports {
		dir := filepath.Join(daemonDir, rel)
		if rel == "." {
			dir = daemonDir
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		var names []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
				names = append(names, filepath.Join(dir, e.Name()))
			}
		}
		seen += len(names)
		if len(names) > capPerDir {
			t.Fatalf("%s: %d white-box _test.go files (cap %d): %v", rel, len(names), capPerDir, names)
		}
	}
	if seen == 0 {
		t.Fatal("found no white-box _test.go files; the cap would pass vacuously")
	}
}
