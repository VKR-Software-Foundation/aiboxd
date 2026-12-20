package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// stdlib is every standard-library import the command surface is allowed: the
// whole group is one entry, because "is this Go's" is not the question this guard
// asks. What it asks is which of the project's packages each half may name.
func stdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// cliPkg is one directory of the command surface: its import path, the directory
// under internal/cli, and the EXACT set of project packages it may import.
//
// It is a CLOSED allow-list rather than a deny-list because the question is not
// "did someone import X" but "is this the whole set of things this half is allowed
// to know". A new entry is the review moment the boundary wants.
//
// THE ARROW POINTS ONE WAY:
//
//	root → every verb + options/backend/daemonrun
//	daemonrun → backend, sandboxverbs
//	sandboxverbs → backend
//	daemonverbs → sandboxverbs
//	install → sdkcmd
//	backend → options
//	testhelp → options (test-only seam)
//	everything → options, ui
//
// and NOTHING below the root may name `aiboxd/internal/cli` — including a verb
// naming another verb's parent, and including options naming its own parent. The
// last rule is the one that keeps the split from quietly becoming a cycle, so it
// is asserted for every entry in the table.
type cliPkg struct {
	path    string   // import path
	dir     string   // directory under internal/cli; "" for the root package
	allowed []string // project packages this one may import
}

var cliPackages = []cliPkg{
	{
		path: "aiboxd/internal/cli",
		dir:  "",
		allowed: []string{
			"aiboxd/internal/cli/configcmd",
			"aiboxd/internal/cli/daemonrun",
			"aiboxd/internal/cli/daemonverbs",
			"aiboxd/internal/cli/install",
			"aiboxd/internal/cli/options",
			"aiboxd/internal/cli/sandboxverbs",
			"aiboxd/internal/cli/sdkcmd",
			"aiboxd/internal/cli/statuscmd",
			"aiboxd/internal/cli/ui",
			"aiboxd/internal/host/assets",
		},
	},
	{
		path: "aiboxd/internal/cli/options",
		dir:  "options",
		allowed: []string{
			"aiboxd/internal/artifacts",
			"aiboxd/internal/cli/ui",
			"aiboxd/internal/command",
			"aiboxd/internal/config",
			"aiboxd/internal/fake",
			"aiboxd/internal/host/install",
			"aiboxd/internal/kernel",
			"aiboxd/internal/network",
			"aiboxd/internal/runtime/firecracker",
			"aiboxd/internal/sandbox",
			"aiboxd/internal/wiring",
		},
	},
	{
		path: "aiboxd/internal/cli/backend",
		dir:  "backend",
		allowed: []string{
			"aiboxd/internal/artifacts",
			"aiboxd/internal/cli/options",
			"aiboxd/internal/command",
			"aiboxd/internal/fake",
			"aiboxd/internal/host",
			"aiboxd/internal/kernel",
			"aiboxd/internal/network",
			"aiboxd/internal/runtime/firecracker",
			"aiboxd/internal/runtime/kata",
			"aiboxd/internal/sandbox",
			"aiboxd/internal/snapshot",
			"aiboxd/internal/wiring",
		},
	},
	{
		path: "aiboxd/internal/cli/daemonrun",
		dir:  "daemonrun",
		allowed: []string{
			"aiboxd/internal/cli/backend",
			"aiboxd/internal/cli/options",
			"aiboxd/internal/cli/sandboxverbs",
			"aiboxd/internal/command",
			"aiboxd/internal/daemon",
			"aiboxd/internal/fake",
			"aiboxd/internal/host",
			"aiboxd/internal/kernel",
			"aiboxd/internal/sandbox",
			"aiboxd/internal/snapshot",
		},
	},
	{
		path: "aiboxd/internal/cli/statuscmd",
		dir:  "statuscmd",
		allowed: []string{
			"aiboxd/internal/cli/options",
			"aiboxd/internal/host",
			"aiboxd/internal/sandbox",
		},
	},
	{
		path: "aiboxd/internal/cli/sandboxverbs",
		dir:  "sandboxverbs",
		allowed: []string{
			"aiboxd/internal/cli/backend",
			"aiboxd/internal/cli/options",
			"aiboxd/internal/cli/ui",
			"aiboxd/internal/command",
			"aiboxd/internal/fake",
			"aiboxd/internal/sandbox",
		},
	},
	{
		path: "aiboxd/internal/cli/daemonverbs",
		dir:  "daemonverbs",
		allowed: []string{
			"aiboxd/internal/cli/options",
			"aiboxd/internal/cli/sandboxverbs",
			"aiboxd/internal/cli/ui",
			"aiboxd/internal/client",
		},
	},
	{
		path: "aiboxd/internal/cli/configcmd",
		dir:  "configcmd",
		allowed: []string{
			"aiboxd/internal/cli/options",
			"aiboxd/internal/config",
		},
	},
	{
		path: "aiboxd/internal/cli/install",
		dir:  "install",
		allowed: []string{
			"aiboxd/internal/cli/options",
			"aiboxd/internal/cli/sdkcmd",
			"aiboxd/internal/host/install",
		},
	},
	{
		path: "aiboxd/internal/cli/sdkcmd",
		dir:  "sdkcmd",
		allowed: []string{
			"aiboxd/internal/cli/options",
			"aiboxd/internal/cli/ui",
		},
	},
	{
		path: "aiboxd/internal/cli/testhelp",
		dir:  "testhelp",
		allowed: []string{
			"aiboxd/internal/cli/options",
		},
	},
}

// TestCLIImportsOnlyItsAllowedDependencies is the architectural guard for the
// command surface, now that it is a package rather than a file set.
//
// THE PROPERTY. internal/cli is the TOP of the tree and each half below it is a
// layer: the verb packages, then the backend wiring, then the shared options leaf.
// Everything a layer imports is a slice it drives, and the arrow only points down.
// A closed per-directory allow-list turns a boundary crossing into a named failure
// instead of a cycle discovered later.
//
// The root is checked too: it names the verbs and nothing they own.
func TestCLIImportsOnlyItsAllowedDependencies(t *testing.T) {
	base := dirOf(t)
	fset := token.NewFileSet()
	totalChecked, totalImports := 0, 0
	for _, p := range cliPackages {
		p := p
		t.Run(p.path, func(t *testing.T) {
			allowed := map[string]bool{}
			for _, a := range p.allowed {
				allowed[a] = true
			}
			dir := base
			if p.dir != "" {
				dir = filepath.Join(base, p.dir)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("read package dir %s: %v", dir, err)
			}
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
					if stdlib(path) {
						continue
					}
					if path == "aiboxd/internal/cli" && p.dir != "" {
						t.Errorf("%s imports %q: a subpackage may not name the root package, "+
							"which would make the dispatch table and the verb a cycle", name, path)
						continue
					}
					if !allowed[path] {
						t.Errorf("%s imports %q, which is not on %s's allow-list", name, path, p.path)
					}
				}
			}
			if checked == 0 {
				t.Fatalf("found no non-test Go files under %s: the walk is looking in the "+
					"wrong directory, so it would pass vacuously", dir)
			}
			totalChecked += checked
			totalImports += imports
		})
	}
	if totalChecked == 0 {
		t.Fatal("no file in any package was checked: the guard proves nothing")
	}
	if totalImports == 0 {
		t.Fatal("checked no imports at all: every file was empty of them, so the guard proves nothing")
	}
}

// TestNoVerbPackageImportsItsRoot is the arrow's hard rule stated on its own, so a
// failure names the cycle rather than an allow-list entry.
//
// A verb importing `aiboxd/internal/cli` would make the dispatch table and the verb
// mutually dependent. The root imports each verb; the verb must not reach back.
func TestNoVerbPackageImportsItsRoot(t *testing.T) {
	const self = "aiboxd/internal/cli"
	base := dirOf(t)
	fset := token.NewFileSet()
	scanned := 0
	for _, p := range cliPackages {
		if p.dir == "" {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(base, p.dir))
		if err != nil {
			t.Fatalf("read %s: %v", p.dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") {
				continue
			}
			scanned++
			f, err := parser.ParseFile(fset, filepath.Join(base, p.dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s/%s: %v", p.dir, name, err)
			}
			for _, spec := range f.Imports {
				got, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					continue
				}
				if got == self {
					t.Errorf("%s/%s imports %q: the root names this package, so the "+
						"reverse edge is a cycle", p.dir, name, got)
				}
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no subpackage file, so the rule was never checked")
	}
}

// TestNothingBelowImportsTheCLI is the other half of the arrow: the surface is
// the top of the tree, so no slice under it may name it. A production file that
// did would be a cycle waiting for the next import.
//
// Two imports are NOT violations and are excluded by name:
//
//   - cmd/** is ABOVE the surface — an entrypoint calling cli.Run is the point.
//   - internal/cli/ui is a SIBLING leaf (the renderer), not a parent: it is its
//     own package, and the installer and this surface both draw with it. The same
//     goes for internal/cli/testhelp, the shared TEST seam, which only _test.go
//     files may import — pinned by TestTesthelpIsImportedOnlyByTests in
//     testhelp_imports_test.go.
func TestNothingBelowImportsTheCLI(t *testing.T) {
	root := moduleRoot(t)
	// The package itself, matched exactly. A prefix match would also catch the
	// sibling internal/cli/ui, which is not a child of this package.
	const self = "aiboxd/internal/cli"
	cliDir := filepath.Join(root, "internal", "cli")
	cmdDir := filepath.Join(root, "cmd")

	fset := token.NewFileSet()
	found := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			base := filepath.Base(path)
			switch {
			case path == cliDir, path == cmdDir, base == "vendor", strings.HasPrefix(base, "."):
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			// EXACT match: internal/cli/ui is a sibling package, not this one.
			if p == self {
				found++
				rel, _ := filepath.Rel(root, path)
				t.Errorf("%s imports %q: internal/cli is the top of the tree and nothing below it may name it",
					rel, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if found != 0 {
		t.Fatalf("%d import(s) of internal/cli from below it", found)
	}
}

// TestCLIUIIsALeafRenderer pins that the renderer is a LEAF: it may import the
// standard library and nothing of this project. Everything above draws with it,
// so a package import from it would point the arrow back up.
func TestCLIUIIsALeafRenderer(t *testing.T) {
	dir := filepath.Join(dirOf(t), "ui")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse ui/%s: %v", name, err)
		}
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if strings.HasPrefix(p, "aiboxd/") {
				t.Errorf("ui/%s imports %q: the renderer is a leaf and may not name this "+
					"project", name, p)
			}
		}
	}
	if checked == 0 {
		t.Fatal("ui/ has no non-test Go files: the leaf guard proves nothing")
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

// moduleRoot is the aiboxd module directory, found by walking up from THIS file
// until a go.mod is seen.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir := dirOf(t)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above this test file")
		}
		dir = parent
	}
}

var _ = sort.Strings
