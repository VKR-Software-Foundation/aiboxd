package tests

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// TestPortsAndEnvSurviveRecordRoundTrip: the record is the persistent
// projection, so a port declaration and environment must survive it.
func TestPortsAndEnvSurviveRecordRoundTrip(t *testing.T) {
	sb := newTestSandbox(t)
	if err := sb.SetPorts([]int{3000, 8080}); err != nil {
		t.Fatalf("SetPorts: %v", err)
	}
	if err := sb.SetEnv(map[string]string{"FOO": "bar"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}

	restored, err := sandbox.NewSandboxFromRecord(sb.Record())
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	if !reflect.DeepEqual(restored.Ports(), []int{3000, 8080}) {
		t.Fatalf("restored ports = %v, want [3000 8080]", restored.Ports())
	}
	if !reflect.DeepEqual(restored.Env(), map[string]string{"FOO": "bar"}) {
		t.Fatalf("restored env = %v, want FOO=bar", restored.Env())
	}
}

// TestSetEnvReturnsTheMutationError: SetEnv returns the mutate error instead
// of dropping it, and a refused env applies nothing and fires no observer.
func TestSetEnvReturnsTheMutationError(t *testing.T) {
	sb := newTestSandbox(t)
	calls := 0
	sb.SetOnChange(func() { calls++ })

	if err := sb.SetEnv(map[string]string{"A B": "v"}); !errors.Is(err, sandbox.ErrInvalidEnv) {
		t.Fatalf("SetEnv(invalid key) = %v, want ErrInvalidEnv", err)
	}
	if calls != 0 {
		t.Fatalf("refused SetEnv fired onChange %d time(s), want 0", calls)
	}
	if env := sb.Env(); len(env) != 0 {
		t.Fatalf("refused SetEnv applied env %v, want empty", env)
	}
	if err := sb.SetEnv(map[string]string{"FOO": "bar"}); err != nil {
		t.Fatalf("SetEnv(valid) = %v, want nil", err)
	}
	if calls != 1 {
		t.Fatalf("valid SetEnv fired onChange %d time(s), want 1", calls)
	}
}

// TestValidateEnvRejectsInvalidKey: the key rule is
// [A-Za-z_][A-Za-z0-9_]*; values are unrestricted.
func TestValidateEnvRejectsInvalidKey(t *testing.T) {
	for _, key := range []string{"", "A B", "A\tB", "A\nB", "A\x00B", "A=B", "A-B", "1A"} {
		if err := sandbox.ValidateEnv(map[string]string{key: "v"}); !errors.Is(err, sandbox.ErrInvalidEnv) {
			t.Errorf("ValidateEnv(%q) = %v, want ErrInvalidEnv", key, err)
		}
	}
	ok := map[string]string{
		"FOO":       "bar",
		"_X1":       "B=C",
		"SPACED":    "hello world",
		"MULTILINE": "line1\nline2",
	}
	if err := sandbox.ValidateEnv(ok); err != nil {
		t.Errorf("ValidateEnv(valid) = %v, want nil", err)
	}
}

// TestValidatePortsRejectsOutOfRange: a port outside 1..65535 is refused and
// the error names the offending value.
func TestPortsValidateRejectsOutOfRange(t *testing.T) {
	for _, p := range []int{0, 70000, -1} {
		err := sandbox.ValidatePorts([]int{p})
		if !errors.Is(err, sandbox.ErrInvalidPort) {
			t.Fatalf("ValidatePorts(%d) error = %v, want ErrInvalidPort", p, err)
		}
		if !strings.Contains(err.Error(), strconv.Itoa(p)) {
			t.Errorf("error %q does not name %d", err, p)
		}
	}
}

// TestMergeEnvRequestWins: request overrides win over the sandbox env and the
// result is sorted KEY=VALUE entries.
func TestEnvMergeRequestWins(t *testing.T) {
	got := sandbox.MergeEnv(map[string]string{"FOO": "bar", "BAZ": "base"},
		[]string{"BAZ=req", "EXTRA=1"})
	want := []string{"BAZ=req", "EXTRA=1", "FOO=bar"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MergeEnv = %v, want %v", got, want)
	}
}
