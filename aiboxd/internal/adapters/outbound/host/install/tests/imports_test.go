package tests

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

// TestInstallWritesOnlyThroughItsFilesystemSeam is the architectural guard for
// this slice.
//
// `aiboxd install` is the ONE command that writes outside a staged tree, and its
// whole promise is that a failed install leaves nothing behind. That promise is
// only testable because every write goes through FS — a fake filesystem a
// test can make fail at any of the steps. A write that bypasses the seam
// (os.WriteFile, os.Rename straight to the destination) is a write no test can
// observe, so this reads the package's own non-test source and refuses the calls
// that would route around it.
//
// The rule: outside the file that DECLARES the seam, the os calls whose
// PLACEMENT is the durability promise are refused. Removal and stat are allowed:
// uninstall deletes exactly what install wrote, and a missing path is a no-op
// rather than a durability question.
func TestInstallWritesOnlyThroughItsFilesystemSeam(t *testing.T) {
	fsys := os.DirFS(dirOf(t))
	checked, skipped, errs := guardInstallFS(fsys)
	for _, e := range errs {
		t.Error(e)
	}
	for _, e := range checkExpectedInstallFiles(checked, skipped) {
		t.Error(e)
	}
	for _, dir := range expectedInstallTestDirs {
		t.Run("tests directory "+dir+" is closed and non-empty", func(t *testing.T) {
			assertTestDir(t, dir)
		})
	}
	t.Run("guard self-tests", installGuardSelfTests)
}

const maxProdLines = 350

var forbiddenInstallCalls = map[string]string{
	"os.WriteFile": "write through FS.CreateTemp + Rename so a test can fail it",
	"os.Create":    "write through FS.CreateTemp so a test can fail it",
	"os.OpenFile":  "write through FS.CreateTemp so a test can fail it",
	"os.MkdirTemp": "use FS.CreateTemp in the destination directory",
	"os.MkdirAll":  "call FS.MkdirAll so a test can fail directory creation",
	"os.Rename":    "call FS.Rename",
	"os.Symlink":   "call FS.Symlink",
	"os.RemoveAll": "uninstall removes exactly what install wrote, one path at a time",
	"os.Chown":     "call FS.Chown so a test can fail the chown",
	"os.Chmod":     "call FS.Chmod/ChmodPath so a test can fail the chmod",
}

// forbiddenInstallMethods are direct method calls on a file handle that would
// bypass the seam's WriteFile/Chmod hooks, making those failure paths
// untestable.
var forbiddenInstallMethods = map[string]string{
	"WriteString": "call FS.WriteFile so a test can fail the write",
	"Write":       "call FS.WriteFile so a test can fail the write",
	"Chmod":       "call FS.Chmod so a test can fail the chmod",
}

var expectedInstallProd = []string{
	"config/config.go",
	"config/example.go",
	"config/firewall.go",
	"identity/identity.go",
	"install.go",
	"jailer_nofile.go",
	"layout.go",
	"options/layout.go",
	"preflight/preflight.go",
	"preflight/runtime.go",
	"preflight/validate.go",
	"systemd/systemd.go",
	"systemd/unit.go",
	"uninstall.go",
	"write/remove.go",
	"write/runtime.go",
	"write/write.go",
}
var expectedInstallSkipped = []string{"options/fs.go"}

// expectedInstallTestFiles is empty: the durability test moved to tests/ as
// package tests, and no test file may sit beside the production code.
var expectedInstallTestFiles = []string{}
var expectedInstallDirs = []string{"config", "identity", "options", "preflight", "systemd", "tests", "write"}
var expectedInstallSubdirs = []string{"config", "identity", "options", "preflight", "systemd", "write"}
var expectedInstallTestDirs = []string{
	"tests",
	"config/tests",
	"identity/tests",
	"options/tests",
	"preflight/tests",
	"systemd/tests",
	"write/tests",
}
var expectedInstallTests = map[string][]string{
	"tests": {
		"imports_test.go",
		"install_assets_prefix_test.go",
		"install_assets_record_test.go",
		"install_cmd_test.go",
		"install_durability_test.go",
		"install_firewall_detect_test.go",
		"install_group_test.go",
		"install_hardening_test.go",
		"install_progress_test.go",
		"install_runtime_test.go",
		"install_systemd_test.go",
		"jailer_nofile_test.go",
	},
	"config/tests":    {"config_test.go"},
	"identity/tests":  {"identity_test.go"},
	"options/tests":   {"options_test.go"},
	"preflight/tests": {"preflight_test.go"},
	"systemd/tests":   {"systemd_test.go"},
	"write/tests":     {"write_test.go"},
}

func assertTestDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dirOf(t), filepath.FromSlash(dir)))
	if err != nil {
		t.Fatalf("read %s dir: %v", dir, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			files = append(files, e.Name())
		}
	}
	want := expectedInstallTests[dir]
	if !sameStrings(files, want) {
		t.Errorf("%s/ Go files = %v, want %v", dir, files, want)
	}
}

func allowedInstallDir(p string) bool {
	if !strings.Contains(p, "/") {
		return containsString(expectedInstallDirs, p)
	}
	for _, sub := range expectedInstallSubdirs {
		if p == sub+"/tests" {
			return true
		}
	}
	return false
}

func expectedInstallTestFile(p string) bool {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return false
	}
	want, ok := expectedInstallTests[p[:i]]
	if !ok {
		return false
	}
	return containsString(want, p[i+1:])
}

// guardInstallFS scans fsys, returning the non-test Go files checked, the
// exact seam file skipped, and every violation found. Expected entries are
// enumerated: any other subdirectory or file is reported rather than silently
// skipped.
func guardInstallFS(fsys fs.FS) (checked, skipped []string, errs []string) {
	fset := token.NewFileSet()
	walkErr := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, "walk "+p+": "+err.Error())
			return nil
		}
		if p == "." {
			return nil
		}
		if d.IsDir() {
			if allowedInstallDir(p) {
				return nil
			}
			errs = append(errs, "unexpected subdirectory "+p)
			return fs.SkipDir
		}
		name := d.Name()
		if strings.HasSuffix(name, "_test.go") {
			if !expectedInstallTestFile(p) {
				errs = append(errs, "unexpected file "+p)
			}
			return nil
		}
		if !containsString(expectedInstallProd, p) &&
			!containsString(expectedInstallSkipped, p) &&
			!containsString(expectedInstallTestFiles, p) {
			errs = append(errs, "unexpected file "+p)
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		if p == "options/fs.go" {
			skipped = append(skipped, p)
			return nil
		}
		checked = append(checked, p)
		b, rerr := fs.ReadFile(fsys, p)
		if rerr != nil {
			errs = append(errs, p+": read: "+rerr.Error())
			return nil
		}
		if lines := countLines(b); lines > maxProdLines {
			errs = append(errs, p+": exceeds the "+itoa(maxProdLines)+"-line cap ("+itoa(lines)+" lines)")
		}
		f, perr := parser.ParseFile(fset, p, b, 0)
		if perr != nil {
			errs = append(errs, p+": parse: "+perr.Error())
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if callExpr, ok := n.(*ast.CallExpr); ok {
				if sel, ok := callExpr.Fun.(*ast.SelectorExpr); ok {
					if why, bad := forbiddenInstallMethods[sel.Sel.Name]; bad {
						errs = append(errs, p+": direct ."+sel.Sel.Name+" bypasses the filesystem seam: "+why)
					}
				}
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != "os" {
				return true
			}
			call := "os." + sel.Sel.Name
			if why, bad := forbiddenInstallCalls[call]; bad {
				errs = append(errs, p+": "+call+" bypasses the filesystem seam: "+why)
			}
			return true
		})
		return nil
	})
	if walkErr != nil {
		errs = append(errs, "read package dir: "+walkErr.Error())
	}
	sort.Strings(checked)
	sort.Strings(skipped)
	if len(checked) == 0 {
		errs = append(errs, "found no non-test Go files: the walk is looking in the wrong directory, so it would pass vacuously")
	}
	return checked, skipped, errs
}

func checkExpectedInstallFiles(checked, skipped []string) []string {
	var errs []string
	if !sameStrings(checked, expectedInstallProd) {
		errs = append(errs, "checked files = "+strings.Join(checked, ",")+", want "+strings.Join(expectedInstallProd, ","))
	}
	if !sameStrings(skipped, expectedInstallSkipped) {
		errs = append(errs, "skipped files = "+strings.Join(skipped, ",")+", want "+strings.Join(expectedInstallSkipped, ","))
	}
	return errs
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

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// installGuardSelfTests pins the guard itself against mutations, using
// fstest.MapFS so the self-tests never touch the real tree.
func installGuardSelfTests(t *testing.T) {
	t.Run("allowed import passes", func(t *testing.T) {
		m := fstest.MapFS{"install.go": {Data: []byte("package install\nimport \"os\"\nfunc f() { _ = os.Remove(\"x\") }\n")}}
		checked, _, errs := guardInstallFS(m)
		if len(checked) != 1 || len(errs) != 0 {
			t.Fatalf("checked=%v errs=%v, want 1 file and no errors", checked, errs)
		}
	})
	t.Run("disallowed call fails", func(t *testing.T) {
		m := fstest.MapFS{"install.go": {Data: []byte("package install\nimport \"os\"\nfunc f() { _ = os.WriteFile(\"x\", nil, 0) }\n")}}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(errs[0], "install.go: os.WriteFile") {
			t.Fatalf("errs=%v, want an install.go os.WriteFile violation", errs)
		}
	})
	t.Run("os.MkdirAll is disallowed", func(t *testing.T) {
		m := fstest.MapFS{"install.go": {Data: []byte("package install\nimport \"os\"\nfunc f() { _ = os.MkdirAll(\"x\", 0o755) }\n")}}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(errs[0], "install.go: os.MkdirAll") {
			t.Fatalf("errs=%v, want an install.go os.MkdirAll violation", errs)
		}
	})
	t.Run("direct WriteString is disallowed", func(t *testing.T) {
		m := fstest.MapFS{"install.go": {Data: []byte("package install\nimport \"os\"\nfunc f(tmp *os.File) { _, _ = tmp.WriteString(\"x\") }\n")}}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(errs[0], "install.go: direct .WriteString") {
			t.Fatalf("errs=%v, want an install.go direct .WriteString violation", errs)
		}
	})
	t.Run("direct Chmod is disallowed", func(t *testing.T) {
		m := fstest.MapFS{"install.go": {Data: []byte("package install\nimport \"os\"\nfunc f(tmp *os.File) { _ = tmp.Chmod(0o644) }\n")}}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(errs[0], "install.go: direct .Chmod") {
			t.Fatalf("errs=%v, want an install.go direct .Chmod violation", errs)
		}
	})
	t.Run("only exact fs.go is skipped", func(t *testing.T) {
		body := []byte("package options\nimport \"os\"\nfunc f() { _ = os.Rename(\"a\", \"b\") }\n")
		m := fstest.MapFS{
			"options/fs.go":      {Data: body},
			"options/otherfs.go": {Data: body},
		}
		checked, skipped, errs := guardInstallFS(m)
		if !sameStrings(checked, []string{"options/otherfs.go"}) || !sameStrings(skipped, []string{"options/fs.go"}) {
			t.Fatalf("checked=%v skipped=%v, want options/otherfs.go checked and options/fs.go skipped", checked, skipped)
		}
		if !strings.Contains(strings.Join(errs, "\n"), "options/otherfs.go: os.Rename") {
			t.Fatalf("errs=%v, want options/otherfs.go os.Rename violation", errs)
		}
	})
	t.Run("unexpected subdirectory fails", func(t *testing.T) {
		m := fstest.MapFS{
			"install.go": {Data: []byte("package install\n")},
			"sub/x.go":   {Data: []byte("package sub\n")},
		}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "unexpected subdirectory sub") {
			t.Fatalf("errs=%v, want unexpected subdirectory report", errs)
		}
	})
	t.Run("unexpected file fails", func(t *testing.T) {
		m := fstest.MapFS{
			"install.go": {Data: []byte("package install\n")},
			"notes.txt":  {Data: []byte("stray")},
		}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "unexpected file notes.txt") {
			t.Fatalf("errs=%v, want unexpected file report", errs)
		}
	})
	t.Run("root test file fails", func(t *testing.T) {
		m := fstest.MapFS{
			"install.go":    {Data: []byte("package install\n")},
			"stray_test.go": {Data: []byte("package install\n")},
		}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "unexpected file stray_test.go") {
			t.Fatalf("errs=%v, want root test file report", errs)
		}
	})
	t.Run("zero prod files fails vacuously", func(t *testing.T) {
		m := fstest.MapFS{"README": {Data: []byte("nothing here")}}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "no non-test Go files") {
			t.Fatalf("errs=%v, want vacuity failure", errs)
		}
	})
	t.Run("missing and extra files fail", func(t *testing.T) {
		errs := checkExpectedInstallFiles([]string{"install.go", "extra.go"}, []string{})
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, "jailer_nofile.go") || !strings.Contains(joined, "uninstall.go") ||
			!strings.Contains(joined, "extra.go") || !strings.Contains(joined, "fs.go") {
			t.Fatalf("errs=%v, want missing/extra file reports", errs)
		}
	})
	t.Run("line cap fails", func(t *testing.T) {
		body := "package install\n" + strings.Repeat("// x\n", maxProdLines)
		m := fstest.MapFS{"install.go": {Data: []byte(body)}}
		_, _, errs := guardInstallFS(m)
		if len(errs) == 0 || !strings.Contains(errs[0], "exceeds") {
			t.Fatalf("errs=%v, want line-cap violation", errs)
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
