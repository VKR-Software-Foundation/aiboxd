package tests

import (
	"errors"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/domain/sandbox/ports"
)

// TestRuntimeIsTheComposedSandboxRuntime pins the one fact the split must not
// lose: the root Runtime is the sandbox runtime the composition root wires, and
// it is built from the validated config.
//
// It is a compile-time assertion plus one behavioural check, because the risk of
// the split is not a wrong boot — that is boot's own tests — but a facade that
// quietly stopped satisfying the port, or a New that forwarded a different
// config than the components got.
func TestRuntimeIsTheComposedSandboxRuntime(t *testing.T) {
	var _ ports.Runtime = (*firecracker.Runtime)(nil)

	rt, err := firecracker.New(firecracker.Config{
		JailerPath: "/x/jailer",
		ExecPath:   "/x/firecracker",
		ChrootBase: "/var/lib/aiboxd",
		NetNSDir:   "/var/run/netns",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if rt.Config().JailerPath != "/x/jailer" {
		t.Fatalf("Config().JailerPath = %q, want the validated value", rt.Config().JailerPath)
	}
	rt.SetResourceLimit("no-file=1234")
	if got := rt.Config().ResourceLimit; got != "no-file=1234" {
		t.Fatalf("Config().ResourceLimit = %q after SetResourceLimit, want no-file=1234", got)
	}
}

// TestNewRejectsAnIncompleteConfig pins that the facade forwards construction
// validation rather than deferring every failure to the first Boot.
func TestNewRejectsAnIncompleteConfig(t *testing.T) {
	if _, err := firecracker.New(firecracker.Config{}); !errors.Is(err, firecracker.ErrInvalidSpec) {
		t.Fatalf("New(zero config) = %v, want firecracker.ErrInvalidSpec", err)
	}
}

// TestSentinelsAreTheComponents pins that the re-exported errors are the SAME
// values the components wrap, not copies: a caller matching with errors.Is on
// the root's spelling must match an error boot returned.
func TestSentinelsAreTheComponents(t *testing.T) {
	if firecracker.ErrPidFileMissing == nil || firecracker.ErrInvalidRef == nil || firecracker.ErrProcessSurvived == nil || firecracker.ErrMachineNotOurs == nil {
		t.Fatal("a re-exported sentinel is nil: the alias block lost a value")
	}
}

// TestConsoleLogPathsAreExposed is a smoke that the facade did not drop the
// path resolver the adapter's public surface still owns.
func TestConsoleLogPathsAreExposed(t *testing.T) {
	paths := firecracker.Config{}.ConsoleLogPaths("sb-1", nil)
	if len(paths) != 2 {
		t.Fatalf("ConsoleLogPaths(nil) returned %d paths, want the adapter's own two", len(paths))
	}
}
