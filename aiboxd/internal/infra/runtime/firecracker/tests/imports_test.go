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
// shares (internal/contexts/sandbox/model for the value objects, internal/contexts/sandbox/ports
// for the interfaces it implements and the boot spec it consumes), plus
// internal/shared/image for the reference that spec names.
//
// The slice is walked as a whole (root + config + boot + sweep + process + jail),
// because a subpackage is exactly where an import that the root's list forbids
// can hide. Each directory has its OWN closed allow-list and forbidden list, and
// the lists are written out in full rather than merged: a merged list would let
// `boot` import `sweep` unseen.
//
// The per-directory split also encodes the direction: config and jail may not
// read a sibling, boot and sweep share config but not each other, and only the
// root (the composition) may name all six. No subpackage may import the root.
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
	const mod = "aiboxd/internal/infra/runtime/firecracker"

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
		"aiboxd/cmd":                         true,
		"aiboxd/internal/infra/network":      true,
		"aiboxd/internal/infra/artifacts":    true,
		"aiboxd/internal/testkit/fake":       true,
		"aiboxd/internal/contexts/snapshot":  true,
		"aiboxd/internal/contexts/command":   true,
		"aiboxd/internal/contexts/guestfs":   true,
		"aiboxd/internal/infra/runtime/kata": true,
	}

	// slice are the packages the root composes. dir is relative to this test
	// (which lives in tests/), so ".." is the root package.
	slice := []string{".", "config", "boot", "sweep", "process", "jail"}

	// rootAllowed is the composition's own list: it names every component
	// because composing them is its whole job.
	rootAllowed := map[string]bool{
		"context": true,

		"aiboxd/internal/contexts/sandbox/model": true,
		"aiboxd/internal/contexts/sandbox/ports": true,

		mod + "/boot":    true,
		mod + "/config":  true,
		mod + "/jail":    true,
		mod + "/process": true,
		mod + "/sweep":   true,
	}

	// configAllowed is the leaf below everything: the boot spec's validation and
	// the sentinels every other component wraps.
	configAllowed := map[string]bool{
		"errors":        true,
		"fmt":           true,
		"os":            true,
		"path/filepath": true,
		"strconv":       true,
		"strings":       true,

		"aiboxd/internal/contexts/sandbox/model": true,
		"aiboxd/internal/contexts/sandbox/ports": true,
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

		"aiboxd/internal/contexts/sandbox/model": true,

		mod + "/config": true,
	}

	// bootAllowed: one component, so the launch path is readable on its own.
	bootAllowed := map[string]bool{
		"context":       true,
		"encoding/json": true,
		"errors":        true,
		"fmt":           true,
		"io":            true,
		"os":            true,
		"os/exec":       true,
		"path/filepath": true,
		"strings":       true,
		"sync":          true,
		"syscall":       true,
		"time":          true,

		"aiboxd/internal/contexts/sandbox/model": true,
		"aiboxd/internal/contexts/sandbox/ports": true,

		mod + "/config": true,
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
		"strings":       true,
		"syscall":       true,
		"time":          true,

		mod + "/config": true,
	}

	// processAllowed: Stop and Diagnose, which act on a booted machine. It reads
	// boot for the concrete handle's jail directory; that is the one component
	// edge and it is named here so it cannot grow silently.
	processAllowed := map[string]bool{
		"context":       true,
		"errors":        true,
		"fmt":           true,
		"os":            true,
		"path/filepath": true,
		"strings":       true,
		"syscall":       true,
		"time":          true,

		"aiboxd/internal/contexts/sandbox/ports": true,

		mod + "/boot":   true,
		mod + "/config": true,
	}

	allow := map[string]map[string]bool{
		".":       rootAllowed,
		"config":  configAllowed,
		"jail":    jailAllowed,
		"boot":    bootAllowed,
		"sweep":   sweepAllowed,
		"process": processAllowed,
	}

	// The adapter-shaped home is gone for good: a shim beside the new one would
	// be a second import path to the same code.
	if _, err := os.Stat(filepath.Join("..", "..", "..", "..", "adapters", "firecracker")); !os.IsNotExist(err) {
		t.Errorf("internal/adapters/firecracker exists again; P4 moved it to " +
			"internal/runtime/firecracker and a shim beside the new home is a second " +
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
	seen, ok := importsIn(t, filepath.Join("..", "..", "..", "..", "shared", "image"))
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

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
