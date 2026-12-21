package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestWiringImportsOnlyAdapterPackages is the architectural guard for the
// composition root.
//
// THE PROPERTY. internal/composition/wiring exists to be the ONE place that knows which
// concrete adapter implements each port. Everything above it (internal/adapters/inbound/cli, the
// command surface) is supposed to talk to the ports, and everything below it to
// one implementation. That boundary is only real if wiring does not reach back
// up: an import of internal/adapters/inbound/cli, or of the command surface, would make the
// composition root depend on its own caller and the arrow would be a cycle in
// everything but name.
//
// It is an ALLOW-LIST rather than a deny-list because the point is not "do not
// import X" but "these are the only packages a composition root may know". A new
// adapter is a deliberate entry here, which is exactly the review moment the
// boundary wants.
func TestWiringImportsOnlyAdapterPackages(t *testing.T) {
	allowed := map[string]bool{
		"context":     true,
		"crypto/rand": true,
		"errors":      true,
		"fmt":         true,
		"io":          true,
		"log":         true,
		"log/slog":    true,
		"net":         true,
		"net/http":    true,
		"os":          true,
		"os/signal":   true,
		"syscall":     true,
		"strings":     true,
		"time":        true,

		// The ports and the slices that own their in-process implementations.
		"aiboxd/internal/adapters/outbound/artifacts":           true,
		"aiboxd/internal/domain/command":                        true,
		"aiboxd/internal/adapters/inbound/daemon":               true,
		"aiboxd/internal/adapters/outbound/fake":                true,
		"aiboxd/internal/adapters/outbound/host":                true,
		"aiboxd/internal/shared/kernel":                         true,
		"aiboxd/internal/adapters/outbound/network":             true,
		"aiboxd/internal/adapters/outbound/runtime/firecracker": true,
		"aiboxd/internal/adapters/outbound/runtime/kata":        true,
		"aiboxd/internal/domain/sandbox":                        true,
		"aiboxd/internal/domain/snapshot":                       true,
	}

	dir := dirOf(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	checked, imports := 0, 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: bad import path %s: %v", name, spec.Path.Value, err)
			}
			imports++
			if !allowed[path] {
				t.Errorf("%s imports %q, which is not on the composition root's allow-list: "+
					"internal/wiring may know the adapters and the ports, never a caller", name, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
	}
	if imports == 0 {
		t.Fatal("checked no imports at all: every file was empty of them, so the guard proves nothing")
	}
}

// dirOf finds the package directory from THIS file's path, so the guard walks the
// package it claims to walk no matter how deep it sits.
func dirOf(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this test, so the walk would guess")
	}
	return filepath.Dir(filepath.Dir(file))
}
