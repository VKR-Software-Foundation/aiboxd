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

// TestResumeSpikeImportsOnlyItsDeclaredDependencies is the architectural guard for
// the resume spike.
//
// The spike is a standalone gate that boots real VMs through the production
// adapters. It must never grow a dependency on internal/adapters/inbound/cli or internal/adapters/inbound/daemon —
// it is a spike, not a second entry point into the product — and its allow-list is
// CLOSED: a new dependency is a deliberate entry here.
func TestResumeSpikeImportsOnlyItsDeclaredDependencies(t *testing.T) {
	fsys := os.DirFS(dirOf(t))
	checked, imports, errs := guardResumeSpikeTree(fsys)
	for _, e := range errs {
		t.Error(e)
	}
	if checked == 0 || imports == 0 {
		t.Fatalf("guard checked %d files and %d imports: it would pass vacuously", checked, imports)
	}
	t.Run("guard self-tests", resumeSpikeGuardSelfTests)
}

const maxResumeSpikeProdLines = 350

var resumeSpikeAllowed = map[string]bool{
	"context": true, "crypto/rand": true, "encoding/hex": true, "errors": true,
	"flag": true, "fmt": true, "io": true, "os": true, "strings": true,
	"sync": true, "time": true,
	"aiboxd/internal/adapters/outbound/artifacts": true, "aiboxd/internal/domain/command": true,
	"aiboxd/internal/domain/guestfs": true, "aiboxd/internal/adapters/outbound/host": true,
	"aiboxd/internal/shared/image": true, "aiboxd/internal/shared/kernel": true,
	"aiboxd/internal/domain/sandbox": true, "aiboxd/internal/composition/wiring": true,
	"aiboxd/internal/adapters/outbound/host/assets/fetch": true,
}

var resumeSpikeExpectedFiles = []string{
	"fakebackend.go", "flags.go", "guest.go", "probe.go",
	"realbackend.go", "spike.go", "state.go", "store.go",
}
var resumeSpikeExpectedDirs = []string{"tests"}

// guardResumeSpikeTree scans the root of fsys: production Go files must import
// only the allow-list, sit under the line cap, and the expected file and
// subdirectory sets must match exactly.
func guardResumeSpikeTree(fsys fs.FS) (checked, imports int, errs []string) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return 0, 0, []string{"read package dir: " + err.Error()}
	}
	fset := token.NewFileSet()
	var files []string
	seenDirs := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if !containsString(resumeSpikeExpectedDirs, name) {
				errs = append(errs, "unexpected subdirectory "+name)
				continue
			}
			seenDirs[name] = true
			continue
		}
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		if strings.HasSuffix(name, "_test.go") {
			errs = append(errs, name+": test file in a production directory; move it to tests/ as package tests")
			continue
		}
		files = append(files, name)
		b, rerr := fs.ReadFile(fsys, name)
		if rerr != nil {
			errs = append(errs, name+": read: "+rerr.Error())
			continue
		}
		if lines := countLines(b); lines > maxResumeSpikeProdLines {
			errs = append(errs, name+": exceeds the "+strconv.Itoa(maxResumeSpikeProdLines)+"-line cap ("+strconv.Itoa(lines)+" lines)")
		}
		f, perr := parser.ParseFile(fset, name, b, 0)
		if perr != nil {
			errs = append(errs, name+": parse: "+perr.Error())
			continue
		}
		for _, spec := range f.Imports {
			path, uerr := strconv.Unquote(spec.Path.Value)
			if uerr != nil {
				errs = append(errs, name+": bad import path "+spec.Path.Value)
				continue
			}
			imports++
			if !resumeSpikeAllowed[path] {
				errs = append(errs, name+" imports "+path+", which is not on the resume spike allow-list")
			}
		}
	}
	for _, dir := range resumeSpikeExpectedDirs {
		if !seenDirs[dir] {
			errs = append(errs, "missing subdirectory "+dir)
		}
	}
	if !sameStrings(files, resumeSpikeExpectedFiles) {
		errs = append(errs, "production files = "+strings.Join(files, ",")+", want "+strings.Join(resumeSpikeExpectedFiles, ","))
	}
	checked = len(files)
	if checked == 0 {
		errs = append(errs, "found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
	}
	if imports == 0 {
		errs = append(errs, "checked no imports at all: every file was empty of them, so the guard proves nothing")
	}
	return checked, imports, errs
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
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

func countLines(b []byte) int {
	n := bytes.Count(b, []byte("\n"))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func minimalResumeSpikeTree() fstest.MapFS {
	m := fstest.MapFS{
		"tests/x_test.go": {Data: []byte("package tests\n")},
	}
	for _, f := range resumeSpikeExpectedFiles {
		m[f] = &fstest.MapFile{Data: []byte("package resumespike\nimport \"fmt\"\n")}
	}
	return m
}

// resumeSpikeGuardSelfTests pins the guard itself against mutations, using
// fstest.MapFS so the self-tests never touch the real tree.
func resumeSpikeGuardSelfTests(t *testing.T) {
	t.Run("allowed import passes", func(t *testing.T) {
		m := minimalResumeSpikeTree()
		if _, _, errs := guardResumeSpikeTree(m); len(errs) != 0 {
			t.Fatalf("errs=%v, want none", errs)
		}
	})
	t.Run("disallowed import fails", func(t *testing.T) {
		m := minimalResumeSpikeTree()
		m["spike.go"] = &fstest.MapFile{Data: []byte("package resumespike\nimport \"aiboxd/internal/adapters/inbound/cli\"\n")}
		_, _, errs := guardResumeSpikeTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "aiboxd/internal/adapters/inbound/cli") {
			t.Fatalf("errs=%v, want disallowed import report", errs)
		}
	})
	t.Run("missing directory fails", func(t *testing.T) {
		m := minimalResumeSpikeTree()
		delete(m, "tests/x_test.go")
		_, _, errs := guardResumeSpikeTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "missing subdirectory tests") {
			t.Fatalf("errs=%v, want missing directory report", errs)
		}
	})
	t.Run("extra directory fails", func(t *testing.T) {
		m := minimalResumeSpikeTree()
		m["extra/x.go"] = &fstest.MapFile{Data: []byte("package extra\n")}
		_, _, errs := guardResumeSpikeTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "unexpected subdirectory extra") {
			t.Fatalf("errs=%v, want unexpected subdirectory report", errs)
		}
	})
	t.Run("zero-file vacuity fails", func(t *testing.T) {
		m := fstest.MapFS{"tests/x.go": {Data: []byte("package tests\n")}}
		_, _, errs := guardResumeSpikeTree(m)
		if !strings.Contains(strings.Join(errs, "\n"), "found no non-test Go files") {
			t.Fatalf("errs=%v, want vacuity report", errs)
		}
	})
	t.Run("line cap fails", func(t *testing.T) {
		m := minimalResumeSpikeTree()
		body := "package resumespike\nimport \"fmt\"\n" + strings.Repeat("// x\n", maxResumeSpikeProdLines)
		m["spike.go"] = &fstest.MapFile{Data: []byte(body)}
		_, _, errs := guardResumeSpikeTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "exceeds") {
			t.Fatalf("errs=%v, want line-cap report", errs)
		}
	})
	t.Run("root test file fails", func(t *testing.T) {
		m := minimalResumeSpikeTree()
		m["spike_test.go"] = &fstest.MapFile{Data: []byte("package resumespike\n")}
		_, _, errs := guardResumeSpikeTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "move it to tests/") {
			t.Fatalf("errs=%v, want root test report", errs)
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
