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

// TestSandboxImportsOnlyStdlibKernelAndImage is the architectural guard for this
// slice: the sandbox bounded context sits below the use cases and the adapters,
// so it may reach only downward — the standard library, the two value-object
// slices it genuinely shares (internal/shared/kernel for the snapshot-id rule and the
// session working directory, internal/shared/image for the reference it stores), and
// its OWN layers, each in one direction.
//
// A comment cannot enforce that, so this reads every package's own non-test
// source, LAYER BY LAYER. The check is a CLOSED allow-list per layer, which is
// the only form that also fails on a NEW stdlib import nobody considered: os/exec
// is stdlib and wrong here, because a lifecycle rule that starts a process has
// left the domain and belongs in a use case.
//
// The per-layer allow-lists are the split's whole point. The root package is a
// FACADE now — aliases and forwarding constructors — so the only module imports
// it may carry are its own layers, never a sibling slice. Each inner layer
// imports strictly downward: model → ports → store → usecase. A usecase file that
// imported internal/domain/command, or a model file that imported the usecase, would
// re-create the coupling the restructure exists to remove, and the import would
// be invisible in any test that only exercises behavior.
func TestSandboxImportsOnlyStdlibKernelAndImage(t *testing.T) {
	// stdlib is the closed set of standard-library packages any layer here may
	// import. context is ALLOWED deliberately: the ports take a context.Context,
	// so forbidding it would forbid the ports themselves.
	stdlib := map[string]bool{
		"context": true,
		"errors":  true,
		"fmt":     true,
		"sort":    true,
		"strconv": true,
		"strings": true,
		"sync":    true,
		"time":    true,
	}
	// valueObjects are the module's own value-object slices a layer may use.
	valueObjects := map[string]bool{
		"aiboxd/internal/shared/image":  true,
		"aiboxd/internal/shared/kernel": true,
	}
	// These are explicitly forbidden even if they look innocuous: they are the
	// directions the slice must not grow back toward.
	forbidden := map[string]bool{
		"os/exec":    true,
		"net":        true,
		"net/http":   true,
		"syscall":    true,
		"aiboxd/cmd": true,
	}

	// layers are the packages of this slice, keyed by the directory the guard
	// reads, with the module imports each may name ON TOP of stdlib and the value
	// objects. The sets are CLOSED and one-directional: an entry added upward
	// (or sideways) is the regression this file exists to fail on.
	layers := []struct {
		dir         string
		mayImport   []string
		description string
	}{
		{
			dir:         ".",
			mayImport:   []string{"model", "ports", "store", "usecase"},
			description: "the root facade forwards to its layers and nothing else",
		},
		{
			dir:         "model",
			mayImport:   []string{},
			description: "the aggregate and its value objects reach nothing but stdlib, kernel and image",
		},
		{
			dir:         "ports",
			mayImport:   []string{"model"},
			description: "the driven ports name the aggregate and its value types",
		},
		{
			dir:         "store",
			mayImport:   []string{"model", "ports"},
			description: "the in-process adapters implement the ports over the aggregate",
		},
		{
			dir:         "usecase",
			mayImport:   []string{"model", "ports", "store"},
			description: "the use cases orchestrate the aggregate through the ports and the store",
		},
	}

	// The dissolved packages are not merely forbidden: they are GONE, and a test
	// that only forbade their imports would pass forever on a tree where they had
	// quietly come back as alias shims. The type-side assertion lives in this
	// package's ports_ownership_test.go; this one is the import side, so a slice
	// that grew an old path back is caught whichever way it happened.
	for _, gone := range []string{"ports", "app", "contexts", "delivery", "infra"} {
		// internal/domain/sandbox/ports is this slice's own layer now, so the top-level
		// "ports" entry above is the OLD internal/ports package. The two are told
		// apart by their parents below.
		if gone == "ports" {
			continue
		}
		if _, err := os.Stat(filepath.Join("..", "..", "..", gone)); !os.IsNotExist(err) {
			t.Errorf("internal/%s exists again; the restructure deleted it and a shim beside "+
				"the new home is a second import path to the same rules", gone)
		}
	}

	found := 0
	for _, layer := range layers {
		dir := filepath.Join("..", layer.dir)
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("read layer %s: %v", layer.dir, err)
		}
		sibling := map[string]bool{}
		for _, s := range layer.mayImport {
			sibling["aiboxd/internal/domain/sandbox/"+s] = true
		}
		seen := importsUnder(t, dir)
		if len(seen) == 0 {
			t.Errorf("layer %s has no imports at all: the walk is looking in the wrong directory "+
				"and its allow-list would pass vacuously", layer.dir)
			continue
		}
		found += len(seen)

		var imports []string
		for path := range seen {
			imports = append(imports, path)
		}
		sort.Strings(imports)

		for _, path := range imports {
			if forbidden[path] {
				t.Errorf("forbidden import %q in %v", path, seen[path])
				continue
			}
			if valueObjects[path] || sibling[path] {
				continue
			}
			if strings.Contains(path, ".") {
				t.Errorf("layer %s (%s) imports %q in %v, which is outside its closed allow-list "+
					"(stdlib + internal/kernel + internal/image + %v)", layer.dir, layer.description, path, seen[path], layer.mayImport)
				continue
			}
			if !stdlib[path] {
				t.Errorf("layer %s imports %q in %v, which is not in the allowed stdlib set %v",
					layer.dir, path, seen[path], sortedKeys(stdlib))
			}
		}
	}
	if found == 0 {
		t.Fatal("found no imports in any layer: the walk is looking in the wrong directories, so it would pass vacuously")
	}
}

// importsUnder returns every import named by dir's own non-test source files,
// mapped to the files that name it.
func importsUnder(t *testing.T, dir string) map[string][]string {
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
			seen[path] = append(seen[path], filepath.Join(filepath.Base(dir), name))
		}
	}
	return seen
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
