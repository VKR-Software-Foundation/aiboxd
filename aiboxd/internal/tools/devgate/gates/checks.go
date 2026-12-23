package gates

import (
	"fmt"
	"io"
	"path/filepath"

	"aiboxd/internal/tools/devgate/gates/cov"
	"aiboxd/internal/tools/devgate/gates/proc"
)

// run is proc's process runner under this package's name: the gate logic drives
// processes, and the spawn seam lives one level down so a test can intercept it.
func run(dir string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	return proc.Run(dir, stdout, stderr, name, args...)
}

// CheckOptions is the inputs one `aiboxd dev check` run needs. Every field is a
// plain value so this package never learns the CLI's flag types.
type CheckOptions struct {
	// Go is the toolchain binary (go, or an absolute path).
	Go string
	// Gofmt is the formatter binary.
	Gofmt string
	// DirAiboxd is the module directory, relative to Root.
	DirAiboxd string
	// DirDemo is every demo module directory, relative to Root.
	DirDemo []string
	// Floor is the coverage floor passed to cmd/covercheck.
	Floor float64
	// ProtoAI and ProtoDemo are the two vendored protocol trees, relative to
	// Root, whose drift `check-protos` detects.
	ProtoAI   string
	ProtoDemo string
	// Root is the repository root the relative directories above resolve
	// against.
	Root string
}

// The 7 steps of `make check`, in the order the target names them: fmt vet test
// test-demo check-protos layout-guard cover (Makefile:417). The order is data
// because `make` stops at the first failure and an operator comparing the two
// gates needs to see them fail at the same step.
var checkStepOrder = []string{"fmt", "vet", "test", "test-demo", "check-protos", "layout-guard", "cover"}

// Check runs the fast local gate and returns the first failing step's exit code,
// or 0 when every step passed. It is `make check` without make.
func Check(opts CheckOptions, stdout, stderr io.Writer) int {
	for _, step := range checkStepOrder {
		fmt.Fprintf(stdout, "%s\n", step)
		code := 0
		if step == "cover" {
			code = cov.Run(cov.Options{
				Go:    opts.Go,
				Dir:   filepath.Join(opts.Root, opts.DirAiboxd),
				Floor: opts.Floor,
			}, stdout, stderr)
		} else {
			code = RunCheckStep(step, opts, stdout, stderr)
		}
		if code != 0 {
			fmt.Fprintf(stderr, "FAILED: %s exited %d\n", step, code)
			return code
		}
	}
	return 0
}

// checkStep builds one step as a process invocation. Every argv here is the
// Makefile's, verbatim; devgate/tests/checks_test.go pins each one so the two
// gates cannot drift apart after the Makefile is retired.
//
// `cover` is absent on purpose: its recipe is three invocations with a
// generated package list between them, which is a function (runCover) rather
// than an argv.
func checkStep(step string, opts CheckOptions) (string, []string) {
	switch step {
	case "fmt":
		dirs := append([]string{opts.DirAiboxd}, opts.DirDemo...)
		return opts.Gofmt, append([]string{"-l"}, dirs...)
	case "vet":
		return opts.Go, []string{"vet", "./..."}
	case "test":
		return opts.Go, []string{"test", "-count=1", "./..."}
	case "test-demo":
		return opts.Go, []string{"test", "./..."}
	case "check-protos":
		return "diff", []string{
			"-r",
			"-I", `protocols "aiboxd/internal/adapters/outbound/runtime/kata/protocols"`,
			"-I", `protocols "kata-agent-probe/internal/kata/protocols"`,
			"-x", "doc.go", "-x", "utils.go",
			opts.ProtoAI, opts.ProtoDemo,
		}
	case "layout-guard":
		return opts.Go, []string{"test", "./internal/tools/layout/tests", "-count=1"}
	}
	return opts.Go, nil
}

// StepDirs reports the directory each step runs in, relative to Root.
//
// THE DIRECTORY IS PART OF THE RECIPE. `make vet` runs `go vet ./...` in
// aiboxd AND in each demo module because they are three separate modules;
// running all of them from the repository root would vet nothing at all, since
// the root is not a Go module.
func StepDirs(step string, opts CheckOptions) []string {
	switch step {
	case "fmt", "check-protos":
		return []string{""}
	case "vet":
		return append([]string{opts.DirAiboxd}, opts.DirDemo...)
	case "test", "layout-guard", "cover":
		return []string{opts.DirAiboxd}
	case "test-demo":
		return opts.DirDemo
	}
	return []string{opts.DirAiboxd}
}

// RunCheckStep runs one named step in its first directory and returns its exit
// code. It exists so a caller can drive a step the way `make` does, and so the
// tests can exercise the directory wiring the table above describes.
func RunCheckStep(step string, opts CheckOptions, stdout, stderr io.Writer) int {
	name, args := checkStep(step, opts)
	for _, dir := range StepDirs(step, opts) {
		code, err := run(filepath.Join(opts.Root, dir), stdout, stderr, name, args...)
		if err != nil {
			fmt.Fprintf(stderr, "FAILED: %s: %v\n", step, err)
			return 1
		}
		if code != 0 {
			return code
		}
	}
	return 0
}
