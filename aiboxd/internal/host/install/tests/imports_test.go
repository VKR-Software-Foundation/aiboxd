package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestInstallWritesOnlyThroughItsFilesystemSeam is the architectural guard for
// this slice.
//
// `aiboxd install` is the ONE command that writes outside a staged tree, and its
// whole promise is that a failed install leaves nothing behind. That promise is
// only testable because every write goes through installFS — a fake filesystem a
// test can make fail at any of the seven steps. A write that bypasses the seam
// (os.WriteFile, os.Rename straight to the destination) is a write no test can
// observe, so this reads the package's own non-test source and refuses the calls
// that would route around it.
//
// The rule: outside the file that DECLARES the seam, the os calls whose
// PLACEMENT is the durability promise are refused. Removal and stat are allowed:
// uninstall deletes exactly what install wrote, and a missing path is a no-op
// rather than a durability question.
func TestInstallWritesOnlyThroughItsFilesystemSeam(t *testing.T) {
	forbidden := map[string]string{
		"os.WriteFile": "write through FS.CreateTemp + Rename so a test can fail it",
		"os.Create":    "write through FS.CreateTemp so a test can fail it",
		"os.OpenFile":  "write through FS.CreateTemp so a test can fail it",
		"os.MkdirTemp": "use FS.CreateTemp in the destination directory",
		"os.Rename":    "call FS.Rename",
		"os.Symlink":   "call FS.Symlink",
		"os.RemoveAll": "uninstall removes exactly what install wrote, one path at a time",
	}

	dir := dirOf(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		// The seam's own defaults live in fs.go: that is the ONE file allowed to
		// name the real calls, because those defaults ARE the real implementation.
		if strings.HasSuffix(name, "fs.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != "os" {
				return true
			}
			call := "os." + sel.Sel.Name
			if why, bad := forbidden[call]; bad {
				t.Errorf("%s: %s bypasses the filesystem seam: %s", name, call, why)
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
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
