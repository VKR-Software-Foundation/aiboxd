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

// TestFirecrackerImportsOnlyStdlibSandboxAndKernel is the architectural guard for
// this slice: the firecracker adapter sits below the use cases, so it may reach
// only downward — the standard library, and the two leaf slices it genuinely
// shares (internal/domain/sandbox/model for the value objects, internal/domain/sandbox/ports
// for the interfaces it implements and the boot spec it consumes), plus
// internal/shared/image for the reference that spec names.
//
// The slice is walked as a whole (root + config + boot (with config/stage/launch)
// + sweep + process + jail + proc), because a subpackage is exactly where an
// import that the root's list forbids can hide. Each directory has its OWN
// closed allow-list and forbidden list, and the lists are written out in full
// rather than merged: a merged list would let `boot` import `sweep` unseen.
//
// The per-directory split also encodes the direction: config and jail may not
// read a sibling, boot, sweep and process share config and proc but not each
// other, and only the root (the composition) may name all of them. No
// subpackage may import the root, and no boot subpackage may import the boot
// root.
//
// The one deliberate back-edge is process -> boot: Stop type-asserts the
// concrete handle Boot returned, because the jail directory is the adapter's own
// field and is not on ports.Machine. That is the adapter's single component
// boundary and it is listed, not smuggled in silently.
//
// The check is a CLOSED allow-list, the only form that also fails on a NEW stdlib
// import nobody considered. os/exec and syscall are ALLOWED here deliberately and
// are named in the list: this adapter launches the jailer and signals the VMM's
// pid, so a guard that borrowed the sandbox slice's "no os/exec, no syscall" rule
// would redden on day one against correct code.
//
// This is what keeps the slice extractable: a firecracker that imported an app use
// case, the HTTP server, or a sibling adapter would re-create the coupling the
// restructure exists to remove, and the import would be invisible in any test that
// only exercises a boot.
func TestFirecrackerImportsOnlyStdlibSandboxAndKernel(t *testing.T) {
	const mod = "aiboxd/internal/adapters/outbound/runtime/firecracker"

	// These are the directions the slice must not grow back toward.
	//
	// internal/shared/image is deliberately NOT here. It is a LEAF: image imports only
	// the stdlib and internal/shared/kernel, so firecracker reading an image reference
	// is downward like reading a kernel value, not the layering inversion the
	// rest of this list forbids. Listing it as forbidden was a guard that
	// disagreed with the graph: `go list -f '{{join .Imports " "}}'
	// ./internal/shared/image` names errors, fmt, strings and internal/shared/kernel, no more.
	//
	// The root's entry is listed WITHOUT the slice's own prefix on purpose: the
	// walk below matches it against every package of the slice, so one entry
	// forbids "a subpackage imports the root" everywhere rather than in the root.
	forbiddenRoot := map[string]bool{
		"aiboxd/cmd": true,
		"aiboxd/internal/adapters/outbound/network":      true,
		"aiboxd/internal/adapters/outbound/artifacts":    true,
		"aiboxd/internal/adapters/outbound/fake":         true,
		"aiboxd/internal/domain/snapshot":                true,
		"aiboxd/internal/domain/command":                 true,
		"aiboxd/internal/domain/guestfs":                 true,
		"aiboxd/internal/adapters/outbound/runtime/kata": true,
	}

	// slice are the packages the root composes. dir is relative to this test
	// (which lives in tests/), so ".." is the root package.
	slice := []string{".", "config", "boot", "sweep", "process", "jail", "proc", "boot/config", "boot/stage", "boot/launch"}

	// rootAllowed is the composition's own list: it names every component
	// because composing them is its whole job.
	rootAllowed := map[string]bool{
		"context": true,
		"os":      true,

		"aiboxd/internal/domain/sandbox/model": true,
		"aiboxd/internal/domain/sandbox/ports": true,

		mod + "/boot":    true,
		mod + "/config":  true,
		mod + "/jail":    true,
		mod + "/process": true,
		mod + "/sweep":   true,
	}

	// configAllowed is the leaf below everything: the boot spec's validation and
	// the sentinels every other component wraps.
	//
	// io and syscall are here for the copy-back seam (copyback.go): Stop publishes
	// the jail copy of the writable drive onto the host artifact, and that publish
	// is "copy, fsync, rename, fsync the directory" — io.Copy plus the two fsync
	// error codes syscall names — so those imports belong to whichever package
	// owns the seam. That package is config, and the seam lives here because
	// Config is the leaf permitted io and syscall while process is not: config
	// carries CopyBackOps on Config, ResolveCopyBackOps fills the nil hooks, and
	// process consumes the result through Config.CopyBack. That is what lets a
	// test replace ONE step (a failing rename, a cancelled copy) and prove Stop's
	// durability claims without process itself importing io/syscall helpers.
	configAllowed := map[string]bool{
		"errors":        true,
		"fmt":           true,
		"io":            true,
		"os":            true,
		"path/filepath": true,
		"strconv":       true,
		"strings":       true,
		"syscall":       true,

		"aiboxd/internal/domain/sandbox/model": true,
		"aiboxd/internal/domain/sandbox/ports": true,
	}

	// jailAllowed: CheckConfinement reads the host, and asks config only for the
	// sentinels it refuses with.
	jailAllowed := map[string]bool{
		"errors":        true,
		"fmt":           true,
		"os":            true,
		"path/filepath": true,
		"strconv":       true,
		"strings":       true,

		"aiboxd/internal/domain/sandbox/model": true,

		mod + "/config": true,
	}

	// bootAllowed: the boot root composes the three boot subpackages and holds
	// the Machine handle, the Booter facade and Diagnose.
	bootAllowed := map[string]bool{
		"context":       true,
		"fmt":           true,
		"path/filepath": true,
		"strings":       true,

		"aiboxd/internal/domain/sandbox/model": true,
		"aiboxd/internal/domain/sandbox/ports": true,

		mod + "/boot/config": true,
		mod + "/boot/stage":  true,
		mod + "/boot/launch": true,
		mod + "/config":      true,
		mod + "/jail":        true,
		mod + "/proc":        true,
	}

	// bootConfigAllowed: the generated fc.json, over the boot spec and config's
	// proven constants.
	bootConfigAllowed := map[string]bool{
		"encoding/json": true,
		"fmt":           true,
		"os":            true,
		"path/filepath": true,
		"runtime":       true,

		"aiboxd/internal/domain/sandbox/ports": true,

		mod + "/config": true,
	}

	// bootStageAllowed: the jail copies and their ownership, over config's jail
	// layout.
	bootStageAllowed := map[string]bool{
		"fmt":           true,
		"io":            true,
		"os":            true,
		"path/filepath": true,
		"strings":       true,

		"aiboxd/internal/domain/sandbox/ports": true,

		mod + "/config": true,
		mod + "/proc":   true,
	}

	// bootLaunchAllowed: the jailer exec, the pid-file wait, the watch bookkeeping
	// and the cleanup of a failed launch.
	bootLaunchAllowed := map[string]bool{
		"context":       true,
		"errors":        true,
		"fmt":           true,
		"os":            true,
		"os/exec":       true,
		"path/filepath": true,
		"strings":       true,
		"sync":          true,
		"syscall":       true,
		"time":          true,

		"aiboxd/internal/domain/sandbox/model": true,
		"aiboxd/internal/domain/sandbox/ports": true,

		mod + "/config": true,
		mod + "/proc":   true,
	}

	// sweepAllowed: the startup orphan sweep, over the same Config and the same
	// pid file the boot path writes.
	sweepAllowed := map[string]bool{
		"context":       true,
		"errors":        true,
		"fmt":           true,
		"os":            true,
		"path":          true,
		"path/filepath": true,
		"strconv":       true,

		mod + "/config": true,
		mod + "/proc":   true,
	}

	// processAllowed: Stop and Diagnose, which act on a booted machine. It reads
	// boot for the concrete handle's jail directory; that is the one component
	// edge and it is named here so it cannot grow silently.
	//
	// io/fs and os are the copy-back (copyback.go): the mode the host artifact is
	// republished with, and the "is the jail copy missing" test, which is a
	// success rather than a failure. context is there for the same copy-back: a
	// cancelled Stop must check ctx before it starts copying and again before it
	// renames, so the copy honours the same context AwaitGone does.
	processAllowed := map[string]bool{
		"context":       true,
		"errors":        true,
		"fmt":           true,
		"io/fs":         true,
		"os":            true,
		"path/filepath": true,
		"strings":       true,

		"aiboxd/internal/domain/sandbox/ports": true,

		mod + "/boot":   true,
		mod + "/config": true,
		mod + "/proc":   true,
	}

	// procAllowed: the shared process, tree and log helpers boot, process and
	// sweep delegate to.
	procAllowed := map[string]bool{
		"context": true,
		"errors":  true,
		"fmt":     true,
		"os":      true,
		"strings": true,
		"syscall": true,
		"time":    true,

		mod + "/config": true,
	}

	allow := map[string]map[string]bool{
		".":           rootAllowed,
		"config":      configAllowed,
		"jail":        jailAllowed,
		"boot":        bootAllowed,
		"sweep":       sweepAllowed,
		"process":     processAllowed,
		"proc":        procAllowed,
		"boot/config": bootConfigAllowed,
		"boot/stage":  bootStageAllowed,
		"boot/launch": bootLaunchAllowed,
	}

	// The adapter-shaped home is gone for good: a shim beside the new one would
	// be a second import path to the same code.
	if _, err := os.Stat(filepath.Join("..", "..", "..", "..", "..", "infra", "runtime", "firecracker")); !os.IsNotExist(err) {
		t.Errorf("internal/infra/runtime/firecracker exists again; the hexagon layout moved it to " +
			"internal/adapters/outbound/runtime/firecracker and a shim beside the new home is a second " +
			"import path to the same adapter")
	}

	// Every listed package must exist, or a rename would leave the walk checking
	// a directory that is not there and passing vacuously.
	for _, dir := range slice {
		if fi, err := os.Stat(filepath.Join("..", dir)); err != nil || !fi.IsDir() {
			t.Fatalf("slice package %q does not exist (%v): the walk below would check "+
				"nothing, so an import could hide in a package this test no longer sees", dir, err)
		}
	}

	// The expected directory set is CLOSED, so a new subpackage cannot appear
	// without a deliberate allow-list entry above. tests/, boot/tests,
	// process/tests and sweep/tests are test directories, expected but not
	// walked as production packages.
	expectedDirs := map[string]bool{
		"config":        true,
		"boot":          true,
		"sweep":         true,
		"process":       true,
		"jail":          true,
		"proc":          true,
		"tests":         true,
		"boot/config":   true,
		"boot/stage":    true,
		"boot/launch":   true,
		"boot/tests":    true,
		"process/tests": true,
		"sweep/tests":   true,
		"jail/tests":    true,
	}
	testDirs := map[string]bool{
		"tests":         true,
		"boot/tests":    true,
		"process/tests": true,
		"sweep/tests":   true,
		"jail/tests":    true,
	}
	seenDirs := map[string]bool{}
	for _, parent := range []struct {
		dir    string
		prefix string
	}{
		{"..", ""},
		{filepath.Join("..", "boot"), "boot/"},
		{filepath.Join("..", "config"), "config/"},
		{filepath.Join("..", "sweep"), "sweep/"},
		{filepath.Join("..", "process"), "process/"},
		{filepath.Join("..", "jail"), "jail/"},
		{filepath.Join("..", "proc"), "proc/"},
		{filepath.Join("..", "boot", "config"), "boot/config/"},
		{filepath.Join("..", "boot", "stage"), "boot/stage/"},
		{filepath.Join("..", "boot", "launch"), "boot/launch/"},
	} {
		entries, err := os.ReadDir(parent.dir)
		if err != nil {
			t.Fatalf("read %s: %v", parent.dir, err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := parent.prefix + e.Name()
			seenDirs[name] = true
			if !expectedDirs[name] {
				t.Errorf("unexpected directory %s under %s; add it to the expected set "+
					"and its own closed allow-list deliberately", name, parent.dir)
			}
		}
	}
	for name := range expectedDirs {
		if !seenDirs[name] {
			t.Errorf("expected directory %s missing; the walk would check a package "+
				"that no longer exists", name)
		}
	}
	for _, name := range []string{"tests", "boot/tests", "process/tests", "sweep/tests", "jail/tests"} {
		if !testDirs[name] {
			t.Fatalf("test directory set lost %s", name)
		}
	}
	for _, name := range []string{"tests", "boot/tests", "process/tests", "sweep/tests", "jail/tests"} {
		dir := filepath.Join("..", filepath.FromSlash(name))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		testFiles := 0
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
				testFiles++
			}
		}
		if testFiles == 0 {
			t.Errorf("%s holds no *_test.go files: the test directory is vacuous", dir)
		}
	}

	// The boot slice root stays thin: at most four production files and 600
	// production lines.
	bootRootFiles := productionGoFiles(t, filepath.Join("..", "boot"))
	if len(bootRootFiles) == 0 {
		t.Fatal("boot root has no production files: the thinness check would pass vacuously")
	}
	if len(bootRootFiles) > 4 {
		t.Errorf("boot root has %d production files %v, want <= 4", len(bootRootFiles), bootRootFiles)
	}
	bootRootLines := 0
	for _, name := range bootRootFiles {
		b, err := os.ReadFile(filepath.Join("..", "boot", name))
		if err != nil {
			t.Fatalf("read boot/%s: %v", name, err)
		}
		bootRootLines += countFileLines(b)
	}
	if bootRootLines > 600 {
		t.Errorf("boot root has %d production lines, want <= 600", bootRootLines)
	}

	// No test file lives in a production directory: every test in this slice
	// lives in a tests/ directory as package tests.
	testScanned := 0
	for _, rel := range slice {
		dir := filepath.Join("..", rel)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			testScanned++
			if strings.HasSuffix(e.Name(), "_test.go") {
				t.Errorf("%s/%s is a test file in production directory %s; move it to a tests/ directory as package tests",
					dir, e.Name(), rel)
			}
		}
	}
	if testScanned == 0 {
		t.Fatal("scanned no production Go file, so the test placement rule was never checked")
	}

	for _, dir := range slice {
		var seen map[string][]string
		var ok bool
		if dir == "." {
			seen, ok = importsIn(t, filepath.Join(".."))
		} else {
			seen, ok = importsIn(t, filepath.Join("..", dir))
		}
		if !ok {
			t.Fatalf("%s: found no imports at all: the walk is looking in the wrong "+
				"directory, so it would pass vacuously", dir)
		}

		allowed := allow[dir]
		var imports []string
		for path := range seen {
			imports = append(imports, path)
		}
		sort.Strings(imports)

		for _, path := range imports {
			if forbiddenRoot[path] {
				t.Errorf("%s: forbidden import %q in %v", dir, path, seen[path])
				continue
			}
			if dir != "." && path == mod {
				t.Errorf("%s: imports the slice root %q in %v; subpackages never import "+
					"the root, only the root composes them", dir, path, seen[path])
				continue
			}
			if (dir == "boot/config" || dir == "boot/stage" || dir == "boot/launch") && path == mod+"/boot" {
				t.Errorf("%s: imports the boot slice root %q in %v; boot subpackages never "+
					"import the boot root, only the boot root composes them", dir, path, seen[path])
				continue
			}
			if allowed[path] {
				continue
			}
			if strings.Contains(path, ".") {
				t.Errorf("%s: imports %q in %v, which is outside this directory's closed "+
					"allow-list (%v)", dir, path, seen[path], sortedKeys(allowed))
				continue
			}
			t.Errorf("%s: imports %q in %v, which is not in the allowed set %v",
				dir, path, seen[path], sortedKeys(allowed))
		}
	}
}

// TestImageIsALeafSoFirecrackerMayReadIt pins the FACT the allow-list above is
// built on: internal/shared/image imports only the stdlib and internal/shared/kernel, so
// naming it from firecracker is a downward edge.
//
// Without this, the guard's exception is an assertion nobody checks and the next
// reader has to re-derive it. If image ever grows an import of a use case, this
// fails FIRST and the firecracker allow-list is re-examined deliberately.
func TestImageIsALeafSoFirecrackerMayReadIt(t *testing.T) {
	seen, ok := importsIn(t, filepath.Join("..", "..", "..", "..", "..", "shared", "image"))
	if !ok {
		t.Fatal("found no imports under internal/image: the walk is looking in the wrong directory")
	}
	// A CLOSED list, so "image grew a leaf-ish neighbour" is a finding too: the
	// point is that image depends on nothing that could depend back on
	// firecracker, and only this exact set proves it.
	leaf := map[string]bool{
		"errors":                        true,
		"fmt":                           true,
		"strings":                       true,
		"aiboxd/internal/shared/kernel": true,
	}
	for path := range seen {
		if !leaf[path] {
			t.Errorf("internal/image now imports %q; image is no longer the leaf this "+
				"allow-list was derived from, so firecracker's sliceImports must be re-derived", path)
		}
	}
}

// importsIn parses the non-test .go files of dir and returns import path → the
// files that import it. The bool is false when nothing was found, which is the
// distinction between "a clean package" and "the wrong directory": the latter
// would let every allow-list check pass while looking at nothing.
func importsIn(t *testing.T, dir string) (map[string][]string, bool) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	files := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", filepath.Join(dir, name), err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", name, imp.Path.Value, err)
			}
			seen[path] = append(seen[path], name)
		}
	}
	return seen, files > 0 && len(seen) > 0
}

// productionGoFiles lists the non-test Go files in dir, sorted.
func productionGoFiles(t *testing.T, dir string) []string {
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

// countFileLines counts the lines of b the way a line cap does: a final line
// without a trailing newline still counts.
func countFileLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := strings.Count(string(b), "\n")
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
