package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A root-level help token before a group name must reach the group as a help
// request, not be discarded: `aiboxd -h assets clean -all` must print a page and
// delete nothing, never execute `assets clean -all`.

// TestRootHelpBeforeAssetsCleanDoesNotClean pins that the help token is
// forwarded so `-h assets clean -all` prints clean's page and leaves the tree
// untouched.
func TestRootHelpBeforeAssetsCleanDoesNotClean(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "kata", "p1.erofs")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatalf("mkdir sentinel dir: %v", err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	code, stdout, stderr := cli(t, nil, "-h", "assets", "clean", "-all", "-dir", dir)
	if code != 0 {
		t.Fatalf("-h assets clean -all exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd assets clean") || !strings.Contains(stdout, "OPTIONS") {
		t.Errorf("output is not clean's help page:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("-h assets clean -all wrote to stderr: %q", stderr)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("assets clean -all executed and removed %s: %v", sentinel, err)
	}
}

// TestRootHelpBeforeAssetsFetchDoesNotFetch pins that `-h assets fetch` prints
// fetch's page and runs no fetch (dry-run would print a plan if it dispatched).
func TestRootHelpBeforeAssetsFetchDoesNotFetch(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := cli(t, nil, "-h", "assets", "fetch", "-dry-run", "-dir", dir)
	if code != 0 {
		t.Fatalf("-h assets fetch exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd assets fetch") || !strings.Contains(stdout, "OPTIONS") {
		t.Errorf("output is not fetch's help page:\n%s", stdout)
	}
	if strings.Contains(stdout, "dry run:") {
		t.Errorf("fetch was dispatched despite -h:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("-h assets fetch wrote to stderr: %q", stderr)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("fetch wrote into %s despite -h: %v", dir, entries)
	}
}

// TestRootHelpBeforeSandboxCreateDoesNotDispatch pins that `-h sandbox create`
// prints create's page and never dispatches the verb: with -backend=real a
// dispatch would refuse with exit 1, while help wins and exits 0.
func TestRootHelpBeforeSandboxCreateDoesNotDispatch(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "-h", "sandbox", "create", "-backend=real")
	if code != 0 {
		t.Fatalf("-h sandbox create exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd sandbox create") || !strings.Contains(stdout, "OPTIONS") {
		t.Errorf("output is not create's help page:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("-h sandbox create wrote to stderr: %q", stderr)
	}
}

// TestRootHelpBeforeGroupNameMatchesGroupHelp keeps the existing group-page
// behavior for `-h <group>` and `<group> -h`.
func TestRootHelpBeforeGroupNameMatchesGroupHelp(t *testing.T) {
	for _, group := range []string{"sandbox", "assets", "fs", "sdk"} {
		t.Run(group, func(t *testing.T) {
			codeA, stdoutA, stderrA := cli(t, nil, "-h", group)
			if codeA != 0 || stderrA != "" {
				t.Fatalf("-h %s exited %d with stderr %q, want 0 and empty", group, codeA, stderrA)
			}
			codeB, stdoutB, stderrB := cli(t, nil, group, "-h")
			if codeB != 0 || stderrB != "" {
				t.Fatalf("%s -h exited %d with stderr %q, want 0 and empty", group, codeB, stderrB)
			}
			if stdoutA != stdoutB {
				t.Errorf("-h %s and %s -h printed different pages", group, group)
			}
			if !strings.Contains(stdoutA, "aiboxd "+group) {
				t.Errorf("group page does not name aiboxd %s:\n%s", group, stdoutA)
			}
		})
	}
}
