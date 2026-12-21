package tests

import (
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestGitignoreDoesNotShadowThisPackage: `.gitignore` carried a bare `assets/`,
// and a pattern with no slash matches at ANY depth — so this whole package
// (aiboxd/internal/adapters/outbound/host/assets/) was ignored, absent from a fresh clone, and `make
// assets` failed with "no Go files". Anchoring the pattern to `/assets/` fixed
// it.
//
// The three assertions are the defect and both directions of the fix:
//   - the repo-root assets tree stays ignored (the anchor did not widen);
//   - this package's own assets.go is NOT ignored;
//   - node_modules under demo/ is still ignored (unrelated rule, unchanged).
//
// Mutation that makes it red: restoring the bare `assets/` in .gitignore — the
// main.go case then reports ignore rule .gitignore:14 and fails.
func TestGitignoreDoesNotShadowThisPackage(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not in PATH: cannot evaluate ignore rules")
	}
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	// checkIgnore returns the matching rule, or "" when the path is not
	// ignored. check-ignore exits 1 for "not ignored", which is a result.
	checkIgnore := func(t *testing.T, rel string) string {
		t.Helper()
		cmd := exec.Command(git, "-C", root, "check-ignore", "-v", "--", rel)
		out, err := cmd.Output()
		if err != nil {
			if _, ok := err.(*exec.ExitError); ok && len(out) == 0 {
				return ""
			}
			t.Fatalf("git check-ignore %s: %v", rel, err)
		}
		return strings.TrimSpace(string(out))
	}

	if rule := checkIgnore(t, "assets/kata/p1.erofs"); rule == "" {
		t.Errorf("assets/kata/p1.erofs is NOT ignored: the repo-root assets tree must stay ignored")
	}
	if rule := checkIgnore(t, "aiboxd/internal/adapters/outbound/host/assets/assets.go"); rule != "" {
		t.Errorf("aiboxd/internal/adapters/outbound/host/assets/assets.go is IGNORED by %q: this package would be absent from a fresh clone", rule)
	}
	if rule := checkIgnore(t, "demo/agent-loop/node_modules"); rule == "" {
		t.Errorf("demo/agent-loop/node_modules is NOT ignored: the node_modules rule changed")
	}
}

// repoRoot is the repository this package lives in, resolved from THIS SOURCE
// FILE's path rather than from the working directory.
//
// It has to be CWD-independent because TestMain moves the test binary into a
// throwaway directory: a test that measured `.gitignore` from the process's
// working directory would measure a different, empty one and fail for a reason
// that has nothing to do with the rule it is pinning.
func repoRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("resolve this test file's path")
	}
	// .../aiboxd/internal/adapters/outbound/host/assets/tests/gitignore_test.go -> .../  (seven levels up)
	return filepath.Abs(filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..", "..", ".."))
}
