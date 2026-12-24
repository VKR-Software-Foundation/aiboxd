package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The Makefile is the repository's gate surface and the Gitea workflow is what
// actually runs it. Neither is importable, so these guards read them as text:
// a target that is removed, or a workflow step that stops calling it, would
// otherwise leave a green pipeline that no longer checks the dimension.

func TestMakefileDefinesVerificationGates(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..", "..", "..")
	mk := string(readFileTest(t, filepath.Join(root, "Makefile")))

	for _, name := range []string{"vet", "layout-guard", "cover", "check", "check-full"} {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + `\s*:`).MatchString(mk) {
			t.Errorf("the Makefile does not define a %q target", name)
		}
	}

	phony := ""
	for _, line := range strings.Split(mk, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ".PHONY:") {
			phony += " " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), ".PHONY:"))
		}
	}
	for _, name := range []string{"vet", "layout-guard", "cover", "check", "check-full"} {
		if !containsToken(phony, name) {
			t.Errorf(".PHONY does not list %q; a stale file named %s would satisfy make", name, name)
		}
	}

	vet := makeTargetBlock(mk, "vet")
	if !strings.Contains(vet, "vet ./...") {
		t.Errorf("vet target does not run `go vet ./...`:\n%s", vet)
	}
	layout := makeTargetBlock(mk, "layout-guard")
	if !strings.Contains(layout, "./internal/tools/layout/tests") || !strings.Contains(layout, "-count=1") {
		t.Errorf("layout-guard target does not run the layout tests with -count=1:\n%s", layout)
	}
	cover := makeTargetBlock(mk, "cover")
	for _, want := range []string{"-coverpkg=", "-coverprofile=", "covercheck", "-floor"} {
		if !strings.Contains(cover, want) {
			t.Errorf("cover target does not contain %q; it must measure production packages "+
				"with -coverpkg and enforce the floor through covercheck:\n%s", want, cover)
		}
	}
	testTarget := makeTargetBlock(mk, "test")
	if !strings.Contains(testTarget, "-count=1") {
		t.Errorf("test target does not pass -count=1; cached results cannot prove the tree passes now:\n%s", testTarget)
	}

	// The gate steps are composed by check-full. The fast gate that used to
	// compose a subset, `check`, is retired in favour of `aiboxd dev check`, so
	// the composition assertion follows the surface that still performs it
	// rather than being dropped with the target.
	full := makeTargetBlock(mk, "check-full")
	for _, want := range []string{
		"fmt", "vet", "test", "test-demo", "check-protos",
		"layout-guard", "cover", "race", "test-userns",
	} {
		if !containsToken(full, want) {
			t.Errorf("check-full target does not include %q:\n%s", want, full)
		}
	}
}

// TestMakefileUninstallPurgeTarget: the separate uninstall-purge target must
// reuse the shared install layout variables and pass -purge, without changing
// the plain uninstall target.
func TestMakefileUninstallPurgeTarget(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..", "..", "..")
	mk := string(readFileTest(t, filepath.Join(root, "Makefile")))

	phony := ""
	for _, line := range strings.Split(mk, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ".PHONY:") {
			phony += " " + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), ".PHONY:"))
		}
	}
	if !containsToken(phony, "uninstall-purge") {
		t.Errorf(".PHONY does not list \"uninstall-purge\"; a stale file named uninstall-purge would satisfy make")
	}

	help := makeTargetBlock(mk, "help")
	if !strings.Contains(help, "uninstall-purge") {
		t.Errorf("help does not list the uninstall-purge target:\n%s", help)
	}

	recipe := makeTargetBlock(mk, "uninstall-purge")
	for _, want := range []string{
		"uninstall", "-purge",
		`-prefix "$(PREFIX)"`,
		`-destdir "$(DESTDIR)"`,
		`-assets-prefix "$(ASSETS_PREFIX)"`,
		`-unitdir "$(UNITDIR)"`,
		`-configdir "$(CONFIGDIR)"`,
	} {
		if !strings.Contains(recipe, want) {
			t.Errorf("uninstall-purge recipe does not contain %q:\n%s", want, recipe)
		}
	}

	uninstall := makeTargetBlock(mk, "uninstall")
	if strings.Contains(uninstall, "-purge") {
		t.Errorf("plain uninstall target must not pass -purge:\n%s", uninstall)
	}
}

func TestGiteaWorkflowRunsVerificationGates(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..", "..", "..")
	path := filepath.Join(root, ".gitea", "workflows", "ci.yml")
	// The workflow lives with the private pipeline, so trees that do not build
	// .gitea have no assertion to make here. Skip rather than fail: the gate is
	// absent, not broken, and the branch that does carry the workflow still runs
	// every check below.
	if _, err := os.Stat(path); err != nil {
		if !os.IsNotExist(err) {
			t.Fatalf("stat %s: %v", path, err)
		}
		t.Skip("no .gitea/workflows/ci.yml in this tree; the pipeline assertion applies where the workflow is present")
	}
	wf := string(readFileTest(t, path))

	for _, want := range []string{
		"make test", "make test-demo", "make fmt", "make check-protos", "make conformance",
		"make vet", "make cover", "make race", "make test-userns", "make layout-guard",
	} {
		if !strings.Contains(wf, want) {
			t.Errorf("the Gitea workflow does not run %q", want)
		}
	}
}

// makeTargetBlock returns a target's prerequisite line plus its tab-indented
// recipe, stopping at the next column-0 rule/assignment. Blank lines and
// comments between recipe lines do not end the block, matching make.
func makeTargetBlock(mk, name string) string {
	var (
		out    []string
		inRule bool
	)
	target := regexp.MustCompile(`^` + regexp.QuoteMeta(name) + `\s*:`)
	for _, line := range strings.Split(mk, "\n") {
		if !inRule {
			if target.MatchString(line) {
				inRule = true
				out = append(out, line)
			}
			continue
		}
		if strings.HasPrefix(line, "\t") {
			out = append(out, line)
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, " ") {
			continue
		}
		inRule = false
	}
	return strings.Join(out, "\n")
}

// containsToken reports whether token appears as a whitespace-delimited word.
func containsToken(text, token string) bool {
	for _, f := range strings.Fields(text) {
		if f == token {
			return true
		}
	}
	return false
}
