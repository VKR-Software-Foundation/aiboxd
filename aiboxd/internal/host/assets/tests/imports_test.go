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

// TestAssetsImportsOnlyProvisioningDependencies is the architectural guard for
// this slice.
//
// THE PROPERTY. internal/host/assets provisions the VM tree on disk: it speaks
// tar, gzip, HTTP, sha256 and MBR partitions. It is deliberately NOT part of the
// daemon's request path, and it must never reach back into it — an import of
// internal/cli, internal/daemon or internal/sandbox would make the installer
// depend on the runtime it installs for, which is the cycle that makes a
// provisioner untestable without a daemon.
//
// The allow-list is CLOSED: a new dependency is a deliberate entry here.
func TestAssetsImportsOnlyProvisioningDependencies(t *testing.T) {
	allowed := map[string]bool{
		"archive/tar":     true,
		"bufio":           true,
		"bytes":           true,
		"compress/gzip":   true,
		"context":         true,
		"crypto/sha256":   true,
		"encoding/binary": true,
		"encoding/hex":    true,
		"encoding/json":   true,
		"errors":          true,
		"flag":            true,
		"fmt":             true,
		"io":              true,
		"io/fs":           true,
		"net/http":        true,
		"os":              true,
		"path/filepath":   true,
		"regexp":          true,
		"sort":            true,
		"strconv":         true,
		"strings":         true,
		"sync":            true,
		"syscall":         true,
		"testing":         true,
		"time":            true,

		// The renderer the group's help page is drawn with, and the CLI slice it
		// belongs to. Nothing above it.
		"aiboxd/internal/cli/ui": true,
		// The daemon's exit-code discipline is shared so a caller can tell a
		// usage error (2) from a failure (1) without parsing English.
		"aiboxd/internal/host/install": true,
		// The kata archive is zstd, and the standard library has no decoder.
		"github.com/klauspost/compress/zstd": true,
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
				t.Errorf("%s imports %q, which is not on the provisioner's allow-list: "+
					"internal/host/assets may not depend on the daemon, the CLI or the runtime it installs for", name, path)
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
