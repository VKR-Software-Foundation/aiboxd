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
//  3. all tests live in tests/ packages, never beside the production files;
//  4. every production directory under the daemon tree is registered in
//     allowedImports — the walk discovers directories, so an unregistered one
//     fails rather than silently going unchecked.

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
//     the use cases it wires — never the HTTP envelope: httpx stays at the
//     dispatcher/handler edge;
//   - httpx is the floor: it imports only the two domain sentinel packages
//     (domain/sandbox and domain/snapshot, used by status.go) and no adapter
//     package, so the envelope and decoder cannot drag the adapter's wiring into
//     anything;
//   - dto may import only the aggregate whose lifecycle it translates;
//   - views may import the aggregate and the image-reference validator — but not
//     the root, not the handlers, and not the HTTP envelope: a view returns a
//     transport-neutral refusal and the handler maps it to a code;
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
		"aiboxd/internal/domain/session":                   true,
		"aiboxd/internal/adapters/inbound/daemon/dto":      true,
		"aiboxd/internal/adapters/inbound/daemon/handlers": true,
		"aiboxd/internal/adapters/inbound/daemon/router":   true,
		"aiboxd/internal/adapters/inbound/daemon/views":    true,
	},
	// router is the generic dispatcher/route/body-limit policy: it knows the
	// error envelope and nothing else about the daemon.
	"router": {
		"aiboxd/internal/adapters/inbound/daemon/httpx": true,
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
		"aiboxd/internal/shared/image": true,
	},
	"handlers": {
		"aiboxd/internal/domain/command":                            true,
		"aiboxd/internal/domain/guestfs":                            true,
		"aiboxd/internal/shared/kernel":                             true,
		"aiboxd/internal/domain/sandbox":                            true,
		"aiboxd/internal/domain/session":                            true,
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
		"aiboxd/internal/domain/session":                          true,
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

// daemonWalk is the result of walking the daemon adapter tree: every
// production directory (relative to the adapter root), the production files it
// holds, and any *_test.go files found outside a tests/ directory.
type daemonWalk struct {
	prodDirs  map[string]bool
	prodFiles map[string][]string
	testFiles map[string][]string
}

// walkDaemon walks the daemon adapter tree, skipping test-only tests/
// directories, so the guards discover the real layout rather than trusting the
// allow-list map.
func walkDaemon(t *testing.T) daemonWalk {
	t.Helper()
	w := daemonWalk{
		prodDirs:  map[string]bool{},
		prodFiles: map[string][]string{},
		testFiles: map[string][]string{},
	}
	err := filepath.WalkDir(daemonDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "tests" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		relDir, err := filepath.Rel(daemonDir, filepath.Dir(path))
		if err != nil {
			return err
		}
		relDir = filepath.ToSlash(relDir)
		if strings.HasSuffix(name, "_test.go") {
			w.testFiles[relDir] = append(w.testFiles[relDir], name)
			return nil
		}
		w.prodDirs[relDir] = true
		w.prodFiles[relDir] = append(w.prodFiles[relDir], name)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", daemonDir, err)
	}
	return w
}

func daemonDirPath(rel string) string {
	if rel == "." {
		return daemonDir
	}
	return filepath.Join(daemonDir, rel)
}

// TestDaemonImportsOnlyItsAllowedSlices is the layering guard, applied to every
// production directory in the adapter. It replaced TestHTTPAPIImportsNoAdapter
// when the adapter moved here, and now enforces the shape the horizontal split
// established: the root may depend on its subpackages, and no subpackage may
// depend on the root. The walk discovers directories, so an unregistered
// production package fails instead of escaping the allow-list.
func TestDaemonImportsOnlyItsAllowedSlices(t *testing.T) {
	walk := walkDaemon(t)
	// Non-vacuity: a walk over no directories would pass on nothing.
	if len(allowedImports) == 0 || len(walk.prodDirs) == 0 {
		t.Fatal("no production directories found; this walk would pass on nothing")
	}
	for rel := range walk.prodDirs {
		if _, ok := allowedImports[rel]; !ok {
			t.Errorf("internal/daemon/%s has production Go files but no entry in allowedImports; register a closed allow-list for it", rel)
		}
	}
	for rel := range allowedImports {
		if !walk.prodDirs[rel] {
			t.Errorf("allowedImports has stale entry %q: no production Go files found there", rel)
		}
	}
	for rel, allowed := range allowedImports {
		if !walk.prodDirs[rel] {
			continue
		}
		dir := daemonDirPath(rel)
		got := productionImports(t, dir)
		// Non-vacuity per directory: every production directory imports at
		// least one internal slice, so an empty result means the scanner broke.
		if len(got) == 0 {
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
// names the rule rather than "not on the allow-list". The list of subpackages
// comes from the walk, so a new package is covered without editing the test.
func TestNoSubpackageImportsTheRoot(t *testing.T) {
	walk := walkDaemon(t)
	checked := 0
	for rel := range walk.prodDirs {
		if rel == "." {
			continue
		}
		checked++
		for _, path := range productionImports(t, daemonDirPath(rel)) {
			if path == "aiboxd/internal/adapters/inbound/daemon" {
				t.Errorf("internal/daemon/%s imports the root daemon package; the "+
					"adapters depend inwards, never back", rel)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no subpackage production directories found; the direction guard would pass vacuously")
	}
}

// TestDaemonProductionFilesDoNotImportFakes: fake is the module's own
// implementation of the ports and must never be reachable from the daemon
// adapter's production files (root + subpackages). Module-wide decoupling now
// means no testkit; the daemon production files still must not import the fake
// even in its production home.
func TestDaemonProductionFilesDoNotImportFakes(t *testing.T) {
	walk := walkDaemon(t)
	if len(walk.prodDirs) == 0 {
		t.Fatal("no production directories found; the fake guard would pass vacuously")
	}
	for rel := range walk.prodDirs {
		for _, path := range productionImports(t, daemonDirPath(rel)) {
			if path == "aiboxd/internal/adapters/outbound/fake" {
				t.Errorf("internal/daemon/%s imports aiboxd/internal/adapters/outbound/fake from a non-test file", rel)
			}
		}
	}
}

// TestWireTestsAreInTheTestsDirectory: the request/response assertions belong
// to package tests, one directory below the subject. No production directory
// may hold a *_test.go file — there is no white-box export suite exemption.
func TestWireTestsAreInTheTestsDirectory(t *testing.T) {
	walk := walkDaemon(t)
	for rel, names := range walk.testFiles {
		for _, name := range names {
			t.Errorf("%s is a _test.go file in a production directory; tests "+
				"belong in internal/daemon/tests or a feature's tests/ package",
				filepath.Join(daemonDirPath(rel), name))
		}
	}
}
