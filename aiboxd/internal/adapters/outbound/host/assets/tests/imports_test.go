package tests

import (
	"bytes"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestAssetsImportsOnlyProvisioningDependencies is the architectural guard for
// this slice.
//
// THE PROPERTY. internal/adapters/outbound/host/assets provisions the VM tree on disk: it speaks
// tar, gzip, HTTP, sha256 and MBR partitions. It is deliberately NOT part of the
// daemon's request path, and it must never reach back into it — an import of
// internal/adapters/inbound/cli, internal/adapters/inbound/daemon or internal/domain/sandbox would make the installer
// depend on the runtime it installs for, which is the cycle that makes a
// provisioner untestable without a daemon.
//
// Each subpackage has its own closed allow-list: cli is a leaf over flag/fmt/io/
// strings and the renderer; extract and partition are stdlib-only leaves; fetch
// may use the leaves but never the daemon or CLI; the root facade may use cli and
// fetch. A new subpackage or a new import is a deliberate entry here.
func TestAssetsImportsOnlyProvisioningDependencies(t *testing.T) {
	fsys := os.DirFS(dirOf(t))
	checked, imports, errs := guardAssetsTree(fsys)
	for _, e := range errs {
		t.Error(e)
	}
	if checked == 0 || imports == 0 {
		t.Fatalf("guard checked %d files and %d imports: it would pass vacuously", checked, imports)
	}
	t.Run("guard self-tests", assetsGuardSelfTests)
}

const maxAssetsProdLines = 350

var assetsAllowed = map[string]map[string]bool{
	".": {
		"fmt": true, "io": true, "os": true, "path/filepath": true,
		"aiboxd/internal/adapters/outbound/host/assets/cli":   true,
		"aiboxd/internal/adapters/outbound/host/assets/fetch": true,
	},
	"cli": {
		"flag": true, "fmt": true, "io": true, "strings": true,
		"aiboxd/internal/adapters/inbound/cli/ui": true,
	},
	"extract": {
		"archive/tar": true, "compress/gzip": true, "errors": true, "fmt": true,
		"io": true, "os": true, "path/filepath": true, "sort": true, "strings": true,
		"github.com/klauspost/compress/zstd": true,
	},
	"fetch": {
		"crypto/sha256": true, "encoding/hex": true, "errors": true, "fmt": true,
		"io": true, "net/http": true, "os": true, "path/filepath": true,
		"runtime": true, "strings": true, "sync/atomic": true, "syscall": true, "time": true,
		"aiboxd/internal/adapters/outbound/host/assets/cli":       true,
		"aiboxd/internal/adapters/outbound/host/assets/extract":   true,
		"aiboxd/internal/adapters/outbound/host/assets/partition": true,
	},
	"partition": {
		"encoding/binary": true, "fmt": true, "io": true, "os": true, "path/filepath": true,
	},
}

var assetsExpectedFiles = map[string][]string{
	".":         {"assets.go", "clean.go", "status.go", "verify.go"},
	"cli":       {"page.go", "parse.go", "verbs.go"},
	"extract":   {"archive.go", "member.go"},
	"fetch":     {"durability.go", "fetch.go", "files.go", "groups.go", "model.go", "pins.go", "progress.go"},
	"partition": {"erofs.go", "table.go"},
}

var assetsExpectedDirs = []string{".", "cli", "extract", "fetch", "partition"}

// guardAssetsTree scans each production directory under fsys, enforcing the
// closed allow-list, exact expected file names, zero test files in production
// dirs, the line cap, and non-vacuity.
func guardAssetsTree(fsys fs.FS) (checked, imports int, errs []string) {
	fset := token.NewFileSet()
	for _, dir := range assetsExpectedDirs {
		entries, err := fs.ReadDir(fsys, dir)
		if err != nil {
			errs = append(errs, "missing production directory "+dir+": "+err.Error())
			continue
		}
		var files []string
		dirImports := 0
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				if dir == "." && name == "tests" {
					continue
				}
				if _, ok := assetsAllowed[name]; !ok || dir != "." {
					errs = append(errs, "unexpected subdirectory "+filepath.Join(dir, name))
				}
				continue
			}
			if strings.HasSuffix(name, "_test.go") {
				errs = append(errs, "test file in production directory: "+filepath.Join(dir, name))
				continue
			}
			if !strings.HasSuffix(name, ".go") {
				continue
			}
			files = append(files, name)
			rel := name
			if dir != "." {
				rel = dir + "/" + name
			}
			b, rerr := fs.ReadFile(fsys, rel)
			if rerr != nil {
				errs = append(errs, rel+": read: "+rerr.Error())
				continue
			}
			if lines := countLines(b); lines > maxAssetsProdLines {
				errs = append(errs, rel+": exceeds the "+strconv.Itoa(maxAssetsProdLines)+"-line cap ("+strconv.Itoa(lines)+" lines)")
			}
			f, perr := parser.ParseFile(fset, rel, b, parser.ParseComments)
			if perr != nil {
				errs = append(errs, rel+": parse: "+perr.Error())
				continue
			}
			for _, spec := range f.Imports {
				path, uerr := strconv.Unquote(spec.Path.Value)
				if uerr != nil {
					errs = append(errs, rel+": bad import path "+spec.Path.Value)
					continue
				}
				dirImports++
				imports++
				if !assetsAllowed[dir][path] {
					errs = append(errs, rel+" imports "+path+
						", which is not on the provisioner's allow-list for "+dir)
				}
			}
		}
		checked += len(files)
		if want := assetsExpectedFiles[dir]; !sameStrings(files, want) {
			errs = append(errs, "directory "+dir+" production files = "+strings.Join(files, ",")+
				", want "+strings.Join(want, ","))
		}
		if len(files) == 0 {
			errs = append(errs, "directory "+dir+" has no production Go files: vacuous check")
		}
		if dirImports == 0 {
			errs = append(errs, "directory "+dir+" has no imports: vacuous check")
		}
	}
	if checked == 0 {
		errs = append(errs, "found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
	}
	if imports == 0 {
		errs = append(errs, "checked no imports at all: every file was empty of them, so the guard proves nothing")
	}
	return checked, imports, errs
}

func countLines(b []byte) int {
	n := bytes.Count(b, []byte("\n"))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// minimalAssetsTree builds a MapFS matching the expected layout so each guard
// mutation can be tested without touching the real tree.
func minimalAssetsTree() fstest.MapFS {
	m := fstest.MapFS{}
	add := func(dir string, names ...string) {
		for _, n := range names {
			key := n
			if dir != "." {
				key = dir + "/" + n
			}
			m[key] = &fstest.MapFile{Data: []byte("package x\nimport \"fmt\"\n")}
		}
	}
	add(".", "assets.go", "clean.go", "status.go", "verify.go")
	add("cli", "verbs.go", "parse.go", "page.go")
	add("extract", "member.go", "archive.go")
	add("fetch", "model.go", "fetch.go", "groups.go", "durability.go", "files.go", "pins.go", "progress.go")
	add("partition", "table.go", "erofs.go")
	return m
}

// assetsGuardSelfTests pins the guard itself against mutations.
func assetsGuardSelfTests(t *testing.T) {
	t.Run("allowed import passes", func(t *testing.T) {
		m := minimalAssetsTree()
		m["assets.go"] = &fstest.MapFile{Data: []byte("package assets\nimport \"aiboxd/internal/adapters/outbound/host/assets/fetch\"\n")}
		if _, _, errs := guardAssetsTree(m); len(errs) != 0 {
			t.Fatalf("errs=%v, want none", errs)
		}
	})
	t.Run("disallowed import fails", func(t *testing.T) {
		m := minimalAssetsTree()
		m["fetch/model.go"] = &fstest.MapFile{Data: []byte("package fetch\nimport \"aiboxd/internal/adapters/inbound/daemon\"\n")}
		_, _, errs := guardAssetsTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "aiboxd/internal/adapters/inbound/daemon") {
			t.Fatalf("errs=%v, want disallowed import report", errs)
		}
	})
	t.Run("missing directory fails", func(t *testing.T) {
		m := minimalAssetsTree()
		for k := range m {
			if strings.HasPrefix(k, "partition/") {
				delete(m, k)
			}
		}
		_, _, errs := guardAssetsTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "missing production directory partition") {
			t.Fatalf("errs=%v, want missing directory report", errs)
		}
	})
	t.Run("extra directory fails", func(t *testing.T) {
		m := minimalAssetsTree()
		m["extra/x.go"] = &fstest.MapFile{Data: []byte("package extra\nimport \"fmt\"\n")}
		_, _, errs := guardAssetsTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "unexpected subdirectory extra") {
			t.Fatalf("errs=%v, want unexpected subdirectory report", errs)
		}
	})
	t.Run("zero-file directory fails vacuously", func(t *testing.T) {
		m := minimalAssetsTree()
		for k := range m {
			if strings.HasPrefix(k, "cli/") {
				delete(m, k)
			}
		}
		m["cli/README"] = &fstest.MapFile{Data: []byte("nothing")}
		_, _, errs := guardAssetsTree(m)
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, "cli has no production Go files") {
			t.Fatalf("errs=%v, want zero-file vacuity report for cli", errs)
		}
	})
	t.Run("renamed production file keeps count but fails", func(t *testing.T) {
		m := minimalAssetsTree()
		delete(m, "fetch/model.go")
		m["fetch/model2.go"] = &fstest.MapFile{Data: []byte("package fetch\nimport \"fmt\"\n")}
		_, _, errs := guardAssetsTree(m)
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, "production files") || !strings.Contains(joined, "model.go") || !strings.Contains(joined, "model2.go") {
			t.Fatalf("errs=%v, want exact-file-name report naming model.go and model2.go", errs)
		}
	})
	t.Run("test file in production dir fails", func(t *testing.T) {
		m := minimalAssetsTree()
		m["fetch/extra_test.go"] = &fstest.MapFile{Data: []byte("package fetch\n")}
		_, _, errs := guardAssetsTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "test file in production directory") {
			t.Fatalf("errs=%v, want test-file report", errs)
		}
	})
	t.Run("line cap fails", func(t *testing.T) {
		m := minimalAssetsTree()
		body := "package x\nimport \"fmt\"\n" + strings.Repeat("// x\n", maxAssetsProdLines)
		m["partition/table.go"] = &fstest.MapFile{Data: []byte(body)}
		_, _, errs := guardAssetsTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "exceeds") {
			t.Fatalf("errs=%v, want line-cap report", errs)
		}
	})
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
