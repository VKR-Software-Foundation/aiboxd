package tests

import (
	"context"
	"path/filepath"
	"testing"
)

// TestCreateSandboxNamesConsoleLogsJailRelative pins §2 from the caller's side.
//
// The defect: create.go passed []string{"serial.log", "fc-stderr.log"} as HOST
// paths, but those two files live under two different bases inside the jail
// (serial.log inside root/, fc-stderr.log beside it) so no relative name could
// resolve to either, and the daemon's CWD was never a base at all.
//
// The adapter now owns the mapping: sandbox.BootSpec.ConsoleLogPaths carries
// JAIL-RELATIVE names, and the adapter roots each one. What the caller must
// therefore NOT do is pass an absolute host path, which would name a file the
// adapter does not write.
func TestCreateSandboxNamesConsoleLogsJailRelative(t *testing.T) {
	h := newSupport()

	if _, err := h.creater().CreateSandbox(context.Background(), validCreateCommand()); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}
	specs := h.runtime.Specs()
	if len(specs) != 1 {
		t.Fatalf("boot specs = %d, want 1", len(specs))
	}
	paths := specs[0].ConsoleLogPaths
	// Readiness must not assume one console file (README constraint 4).
	if len(paths) < 2 {
		t.Fatalf("spec.ConsoleLogPaths = %v, want at least two candidate paths", paths)
	}
	for _, p := range paths {
		if filepath.IsAbs(p) {
			t.Fatalf("spec.ConsoleLogPaths contains the host path %q; the adapter roots "+
				"jail-relative names, so an absolute path names a file it never writes", p)
		}
		if filepath.Dir(p) != "." {
			t.Fatalf("spec.ConsoleLogPaths contains %q, which nests a base the adapter "+
				"already owns; the caller names the file, the adapter names the base", p)
		}
	}
	// The two files the VMM actually writes, by their jail-relative names.
	want := []string{"fc-stderr.log", "serial.log"}
	if len(paths) != len(want) || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("spec.ConsoleLogPaths = %v, want %v", paths, want)
	}
}
