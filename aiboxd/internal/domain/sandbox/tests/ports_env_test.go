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
	sb.SetEnv(map[string]string{"FOO": "bar"})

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
