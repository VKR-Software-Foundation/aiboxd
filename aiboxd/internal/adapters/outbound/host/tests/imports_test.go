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

// TestHostImportsOnlyStandardDependencies is the architectural guard for the
// host prerequisite slice.
//
// internal/adapters/outbound/host answers "can this host run N sandboxes?" from syscalls and /proc.
// It is deliberately NOT part of the daemon's request path and must never reach
// back into the runtime it gates: an import of internal/domain/sandbox or
// internal/adapters/outbound/runtime/kata would make the prerequisite depend on the thing it is
// supposed to check before construction.
//
// The allow-list is CLOSED: a new dependency is a deliberate entry here.
func TestHostImportsOnlyStandardDependencies(t *testing.T) {
	fsys := os.DirFS(dirOf(t))
	checked, imports, errs := guardHostTree(fsys)
	for _, e := range errs {
		t.Error(e)
	}
	if checked == 0 || imports == 0 {
		t.Fatalf("guard checked %d files and %d imports: it would pass vacuously", checked, imports)
	}
	t.Run("guard self-tests", hostGuardSelfTests)
}

const maxHostProdLines = 350

var hostAllowed = map[string]bool{
	"errors": true, "fmt": true, "os": true, "path/filepath": true,
	"strconv": true, "strings": true, "syscall": true,
}

var hostExpectedFiles = []string{"limits.go", "neighbours.go", "preflight.go", "reflink.go"}
var hostExpectedDirs = []string{"assets", "install", "tests"}
var hostExpectedTestFiles = []string{"host_test.go", "imports_test.go", "neighbours_test.go", "reflink_test.go"}

// guardHostTree scans the root of fsys: production Go files must import only the
// allow-list, sit under the line cap, and the expected file and subdirectory sets
// must match exactly. Test files belong under tests/ as package tests, never in
// the slice root.
func guardHostTree(fsys fs.FS) (checked, imports int, errs []string) {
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
			if !containsString(hostExpectedDirs, name) {
				errs = append(errs, "unexpected subdirectory "+name)
				continue
			}
			seenDirs[name] = true
			continue
		}
		if strings.HasSuffix(name, "_test.go") {
			errs = append(errs, "root test file "+name+" must live under tests/ as package tests")
			continue
		}
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		files = append(files, name)
		b, rerr := fs.ReadFile(fsys, name)
		if rerr != nil {
			errs = append(errs, name+": read: "+rerr.Error())
			continue
		}
		if lines := countLines(b); lines > maxHostProdLines {
			errs = append(errs, name+": exceeds the "+strconv.Itoa(maxHostProdLines)+"-line cap ("+strconv.Itoa(lines)+" lines)")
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
			if !hostAllowed[path] {
				errs = append(errs, name+" imports "+path+", which is not on the host allow-list")
			}
		}
	}
	for _, dir := range hostExpectedDirs {
		if !seenDirs[dir] {
			errs = append(errs, "missing subdirectory "+dir)
		}
	}
	if testEntries, terr := fs.ReadDir(fsys, "tests"); terr != nil {
		errs = append(errs, "read tests/: "+terr.Error())
	} else {
		var testFiles []string
		for _, e := range testEntries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
				testFiles = append(testFiles, e.Name())
			}
		}
		if !sameStrings(testFiles, hostExpectedTestFiles) {
			errs = append(errs, "test files = "+strings.Join(testFiles, ",")+", want "+strings.Join(hostExpectedTestFiles, ","))
		}
	}
	if !sameStrings(files, hostExpectedFiles) {
		errs = append(errs, "production files = "+strings.Join(files, ",")+", want "+strings.Join(hostExpectedFiles, ","))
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

func minimalHostTree() fstest.MapFS {
	return fstest.MapFS{
		"limits.go":                {Data: []byte("package host\nimport \"fmt\"\n")},
		"neighbours.go":            {Data: []byte("package host\nimport \"fmt\"\n")},
		"preflight.go":             {Data: []byte("package host\nimport \"fmt\"\n")},
		"reflink.go":               {Data: []byte("package host\nimport \"fmt\"\n")},
		"assets/x.go":              {Data: []byte("package assets\n")},
		"install/x.go":             {Data: []byte("package install\n")},
		"tests/host_test.go":       {Data: []byte("package tests\n")},
		"tests/imports_test.go":    {Data: []byte("package tests\n")},
		"tests/neighbours_test.go": {Data: []byte("package tests\n")},
		"tests/reflink_test.go":    {Data: []byte("package tests\n")},
	}
}

// hostGuardSelfTests pins the guard itself against mutations, using
// fstest.MapFS so the self-tests never touch the real tree.
func hostGuardSelfTests(t *testing.T) {
	t.Run("allowed import passes", func(t *testing.T) {
		m := minimalHostTree()
		if _, _, errs := guardHostTree(m); len(errs) != 0 {
			t.Fatalf("errs=%v, want none", errs)
		}
	})
	t.Run("disallowed import fails", func(t *testing.T) {
		m := minimalHostTree()
		m["limits.go"] = &fstest.MapFile{Data: []byte("package host\nimport \"aiboxd/internal/domain/sandbox\"\n")}
		_, _, errs := guardHostTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "aiboxd/internal/domain/sandbox") {
			t.Fatalf("errs=%v, want disallowed import report", errs)
		}
	})
	t.Run("missing directory fails", func(t *testing.T) {
		m := minimalHostTree()
		delete(m, "assets/x.go")
		_, _, errs := guardHostTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "missing subdirectory assets") {
			t.Fatalf("errs=%v, want missing directory report", errs)
		}
	})
	t.Run("root test file fails", func(t *testing.T) {
		m := minimalHostTree()
		m["stray_test.go"] = &fstest.MapFile{Data: []byte("package host\n")}
		_, _, errs := guardHostTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "root test file stray_test.go") {
			t.Fatalf("errs=%v, want root test report", errs)
		}
	})
	t.Run("extra directory fails", func(t *testing.T) {
		m := minimalHostTree()
		m["extra/x.go"] = &fstest.MapFile{Data: []byte("package extra\n")}
		_, _, errs := guardHostTree(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "unexpected subdirectory extra") {
			t.Fatalf("errs=%v, want unexpected subdirectory report", errs)
		}
	})
	t.Run("zero-file vacuity fails", func(t *testing.T) {
		m := fstest.MapFS{
			"assets/x.go":  {Data: []byte("package assets\n")},
			"install/x.go": {Data: []byte("package install\n")},
			"tests/x.go":   {Data: []byte("package tests\n")},
		}
		_, _, errs := guardHostTree(m)
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, "found no non-test Go files") {
			t.Fatalf("errs=%v, want vacuity report", errs)
		}
	})
	t.Run("line cap fails", func(t *testing.T) {
		m := minimalHostTree()
		body := "package host\nimport \"fmt\"\n" + strings.Repeat("// x\n", maxHostProdLines)
		m["limits.go"] = &fstest.MapFile{Data: []byte(body)}
		_, _, errs := guardHostTree(m)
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
