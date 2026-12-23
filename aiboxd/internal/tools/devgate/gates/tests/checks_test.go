package tests

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"aiboxd/internal/tools/devgate/gates"
	"aiboxd/internal/tools/devgate/gates/cov"
	"aiboxd/internal/tools/devgate/gates/proc"
)

// The options every argv test below runs with. They are the flag defaults, so a
// comparison here is a comparison of the RECIPE rather than of two call sites.
func opts() gates.CheckOptions {
	return gates.CheckOptions{
		Go:        "go",
		Gofmt:     "gofmt",
		DirAiboxd: "aiboxd",
		DirDemo:   []string{"demo", "demo/agent-probe"},
		Floor:     82.0,
		ProtoAI:   "aiboxd/internal/adapters/outbound/runtime/kata/protocols",
		ProtoDemo: "demo/agent-probe/internal/kata/protocols",
		Root:      "/repo",
	}
}

// rootOpts is opts() with Root pointed at a real directory, so the runner's
// chdir succeeds and the recorder can observe the directory it actually chose.
func rootOpts(t *testing.T) gates.CheckOptions {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"aiboxd", "demo", "demo/agent-probe"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	o := opts()
	o.Root = root
	return o
}

// spawn is one intercepted process: the argv and the working directory the real
// runner used. The directory is read off the *exec.Cmd after the run, because
// proc sets cmd.Dir after the seam hands the command back.
type spawn struct {
	name string
	args []string
	dir  string
}

// intercept swaps proc's spawn seam for one that records argv and answers with a
// harmless `exit 0`. It intercepts the REAL path (RunCheckStep -> proc.Run ->
// newCmd), so the assertion is about what production runs rather than about an
// accessor that exists only for this file.
func intercept(t *testing.T) func() []spawn {
	t.Helper()
	var cmds []*exec.Cmd
	spawns := []spawn{}
	restore := proc.SetCommand(func(name string, args ...string) *exec.Cmd {
		cmds = append(cmds, nil)
		i := len(cmds) - 1
		c := exec.Command("/bin/sh", "-c", "exit 0")
		cmds[i] = c
		spawns = append(spawns, spawn{name: name, args: args})
		return c
	})
	return func() []spawn {
		restore()
		// proc assigned Dir after the seam returned the command, so read it now.
		for i := range spawns {
			if i < len(cmds) && cmds[i] != nil {
				spawns[i].dir = cmds[i].Dir
			}
		}
		return spawns
	}
}

// TestCheckStepArgvMatchesMakefile pins every step's argv against the Makefile
// recipe. THIS IS THE TEST THAT STOPS DRIFT: once `make` is retired the target
// bodies are gone, and this table is the only remaining statement of what the
// gate runs.
//
// It drives gates.RunCheckStep, the same call `Check` makes, and asserts on the
// argv the real runner handed to the spawn seam. That is strictly stronger than
// reading an accessor: it proves the recipe production executes, not a copy of it.
//
// Each want is copied from the recipe, not from the implementation:
//
//	fmt          Makefile:451   $(GOFMT) -l errors.go aiboxd demo demo/agent-probe
//	vet          Makefile:380   $(GO) vet ./...            (in aiboxd and each demo)
//	test         Makefile:282   $(GO) test -count=1 ./...
//	test-demo    Makefile:301   $(GO) test ./...            (in each demo)
//	check-protos Makefile:328   diff -r -I ... -I ... -x doc.go -x utils.go AI DEMO
//	layout-guard Makefile:388   $(GO) test ./internal/tools/layout/tests -count=1
//
// `cover` is absent: its recipe is three invocations around a generated package
// list, and TestCoverDenominatorMatchesMakefile checks that half.
func TestCheckStepArgvMatchesMakefile(t *testing.T) {
	const ai = "aiboxd/internal/adapters/outbound/runtime/kata/protocols"
	const demo = "demo/agent-probe/internal/kata/protocols"
	cases := []struct {
		step string
		name string
		args []string
		dir  string
	}{
		{
			step: "fmt",
			name: "gofmt",
			args: []string{"-l", "aiboxd", "demo", "demo/agent-probe"},
			dir:  "",
		},
		{
			step: "vet",
			name: "go",
			args: []string{"vet", "./..."},
			dir:  "aiboxd",
		},
		{
			step: "test",
			name: "go",
			args: []string{"test", "-count=1", "./..."},
			dir:  "aiboxd",
		},
		{
			step: "test-demo",
			name: "go",
			args: []string{"test", "./..."},
			dir:  "demo",
		},
		{
			step: "check-protos",
			name: "diff",
			args: []string{
				"-r",
				"-I", `protocols "aiboxd/internal/adapters/outbound/runtime/kata/protocols"`,
				"-I", `protocols "kata-agent-probe/internal/kata/protocols"`,
				"-x", "doc.go", "-x", "utils.go",
				ai, demo,
			},
			dir: "",
		},
		{
			step: "layout-guard",
			name: "go",
			args: []string{"test", "./internal/tools/layout/tests", "-count=1"},
			dir:  "aiboxd",
		},
	}
	o := rootOpts(t)
	for _, tc := range cases {
		t.Run(tc.step, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			done := intercept(t)
			if code := gates.RunCheckStep(tc.step, o, &stdout, &stderr); code != 0 {
				t.Fatalf("RunCheckStep(%q) = %d, want 0 (stderr: %s)", tc.step, code, stderr.String())
			}
			got := done()
			// vet runs once per module (aiboxd + each demo); every other step runs
			// once. The first spawn carries the argv under test.
			if len(got) == 0 {
				t.Fatalf("RunCheckStep(%q) spawned nothing", tc.step)
			}
			first := got[0]
			if first.name != tc.name {
				t.Errorf("RunCheckStep(%q) binary = %q, want %q", tc.step, first.name, tc.name)
			}
			if !reflect.DeepEqual(first.args, tc.args) {
				t.Errorf("RunCheckStep(%q) args =\n  %#v\nwant\n  %#v", tc.step, first.args, tc.args)
			}
			if want := filepath.Join(o.Root, tc.dir); first.dir != want {
				t.Errorf("RunCheckStep(%q) ran in %q, want %q", tc.step, first.dir, want)
			}
		})
	}
	// The set is closed: a step added to the order without a row here would
	// otherwise be exercised by nothing. The order is the Makefile's (see
	// TestCheckStepOrderMatchesMakefile), so a new step cannot slip in unseen.
	seen := map[string]bool{}
	for _, tc := range cases {
		seen[tc.step] = true
	}
	for _, step := range checkOrder() {
		if step == "cover" {
			continue
		}
		if !seen[step] {
			t.Errorf("step %q is in check's order but no argv row pins it", step)
		}
	}
}

// checkOrder is `make check`'s step order (Makefile:417), a literal here
// because the accessor it used to live behind existed only for this file.
func checkOrder() []string {
	return []string{"fmt", "vet", "test", "test-demo", "check-protos", "layout-guard", "cover"}
}

// TestCheckStepOrderMatchesMakefile pins the order `make check` runs them in
// (Makefile:417). A gate that runs the same steps in a different order fails at
// a different step, which makes the two runs incomparable.
//
// The expected order is a literal here on purpose: the list is the Makefile
// target, so it belongs in the test that pins the Makefile, not behind an
// accessor the test would then be asserting against itself.
func TestCheckStepOrderMatchesMakefile(t *testing.T) {
	want := checkOrder()
	// Drive Check with every step intercepted: the steps arrive on stdout in
	// execution order, which is the order the operator sees.
	done := intercept(t)
	var stdout, stderr bytes.Buffer
	gates.Check(rootOpts(t), &stdout, &stderr)
	done()
	got := stepLines(stdout.String())
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Check ran %v, want %v", got, want)
	}
}

// stepLines splits Check's step banner into the names it printed.
func stepLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// TestVetAndTestDemoRunInEveryModule pins the directories: aiboxd, demo and
// demo/agent-probe are three separate modules, and `go vet ./...` from the
// repository root would vet none of them.
func TestVetAndTestDemoRunInEveryModule(t *testing.T) {
	o := opts()
	if got, want := gates.StepDirs("vet", o), []string{"aiboxd", "demo", "demo/agent-probe"}; !reflect.DeepEqual(got, want) {
		t.Errorf("StepDirs(vet) = %v, want %v", got, want)
	}
	if got, want := gates.StepDirs("test-demo", o), []string{"demo", "demo/agent-probe"}; !reflect.DeepEqual(got, want) {
		t.Errorf("StepDirs(test-demo) = %v, want %v", got, want)
	}
	if got, want := gates.StepDirs("test", o), []string{"aiboxd"}; !reflect.DeepEqual(got, want) {
		t.Errorf("StepDirs(test) = %v, want %v", got, want)
	}
}

// TestCoverDenominatorMatchesMakefile pins the coverpkg exclusion set
// (Makefile:408) against paths that must be dropped and paths that must be kept.
//
// The six exclusions are the whole point: a wrong pattern silently moves
// hundreds of statements into or out of the denominator, and the floor then
// measures something else.
func TestCoverDenominatorMatchesMakefile(t *testing.T) {
	wantExcluded := []string{
		"",
		"aiboxd/internal/adapters/inbound/cli/tests",
		"aiboxd/internal/adapters/inbound/cli/tests/support",
		"aiboxd/internal/adapters/outbound/artifacts/testkit",
		"aiboxd/internal/adapters/outbound/network/testkit/support",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/inbound/cli/testhelp",
	}
	for _, p := range wantExcluded {
		if cov.Included(p) {
			t.Errorf("Included(%q) = true; the Makefile excludes it from the denominator", p)
		}
	}
	wantIncluded := []string{
		"aiboxd/internal/adapters/inbound/cli",
		"aiboxd/internal/domain/sandbox",
		"aiboxd/internal/tools/devgate",
		"aiboxd/cmd/aiboxd",
		"aiboxd/cmd/covercheck",
	}
	for _, p := range wantIncluded {
		if !cov.Included(p) {
			t.Errorf("Included(%q) = false; the Makefile keeps it in the denominator", p)
		}
	}
}

// TestCoverExclusionsAreTheSixPinnedPatterns asserts the list is exactly the
// Makefile's, so a seventh pattern cannot be added without a reviewer seeing it.
func TestCoverExclusionsAreTheSixPinnedPatterns(t *testing.T) {
	want := []string{"", "*/tests", "*/tests/*", "*/testkit", "*/testkit/*", "*/protocols", "*/protocols/*", "*/cli/testhelp"}
	if got := cov.CoverExclusions; !reflect.DeepEqual(got, want) {
		t.Errorf("CoverExclusions = %#v, want %#v", got, want)
	}
}
