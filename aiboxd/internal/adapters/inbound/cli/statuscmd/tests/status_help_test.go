package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// TestStatusHelpShowsOnlyConnectionOptions pins that `status -h` documents the
// daemon-client surface — the connection flags plus its own -quiet — under
// OPTIONS, not the daemon's run flags.
func TestStatusHelpShowsOnlyConnectionOptions(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "status", "-h")
	if code != options.ExitOK {
		t.Fatalf("status -h exited %d, want 0 (stderr %q)", code, stderr)
	}
	for _, want := range []string{"-config", "-http", "-quiet", "\nOPTIONS\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("status -h output is missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "\nRUN OPTIONS\n") {
		t.Errorf("status -h uses RUN OPTIONS instead of OPTIONS:\n%s", stdout)
	}
	if strings.Contains(stdout, "(required)") {
		t.Errorf("status -h should not mark any flag (required):\n%s", stdout)
	}
	optionsBody := stdout
	if i := strings.Index(optionsBody, "\nOPTIONS\n"); i >= 0 {
		optionsBody = optionsBody[i+len("\nOPTIONS\n"):]
		if j := strings.Index(optionsBody, "\nCHECKS\n"); j >= 0 {
			optionsBody = optionsBody[:j]
		}
	}
	for _, unwanted := range []string{"-backend", "-chroot-base", "-cache-dir"} {
		if strings.Contains(optionsBody, unwanted) {
			t.Errorf("status -h OPTIONS should not document %q:\n%s", unwanted, optionsBody)
		}
	}
}
