package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/devcmd"
)

// TestFloorDefaultMatchesConstraints pins -floor's default to the `Floor:` line
// in CONSTRAINTS.md §8.
//
// WHY THIS TEST EXISTS: the number lives in three places today — the Makefile's
// COVER_FLOOR, that section of CONSTRAINTS.md, and this default. The Makefile
// citation is the one Phase 2 removes, so the document becomes the surviving
// statement and the default must be read back from it rather than trusted.
func TestFloorDefaultMatchesConstraints(t *testing.T) {
	dir := moduleDir(t)
	path := filepath.Join(filepath.Dir(dir), "CONSTRAINTS.md")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	re := regexp.MustCompile(`(?m)^\*\*Floor:\*\*\s*([0-9]+(?:\.[0-9]+)?)%`)
	m := re.FindSubmatch(body)
	if m == nil {
		t.Fatalf("no `**Floor:** <n>%%` line in %s; the parser and the document disagree", path)
	}
	want, err := strconv.ParseFloat(string(m[1]), 64)
	if err != nil {
		t.Fatalf("parse the Floor number %q: %v", m[1], err)
	}
	if devcmd.DefaultFloor != want {
		t.Errorf("devcmd.DefaultFloor = %v, CONSTRAINTS.md §8 Floor = %v; raise both together", devcmd.DefaultFloor, want)
	}
}

// moduleDir is the aiboxd module directory, found from THIS file.
func moduleDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed: cannot locate this test")
	}
	dir := file
	for {
		dir = filepath.Dir(dir)
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if parent := filepath.Dir(dir); parent == dir {
			t.Fatal("no go.mod above this test file")
		}
	}
}
