package firecracker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/ports"
)

// TestConsoleLogPathsNameTheFilesTheVMMWrites is the §2 invariant, stated as one
// sentence: the file the VMM writes is the file the console scanner reads.
//
// The defect it pins: app/create.go passed []string{"serial.log",
// "fc-stderr.log"} -- RELATIVE. But the serial log is written INSIDE the jail
// root (config serial_out_path is chroot-relative, boot.go), while fc-stderr.log
// is the jailer's own stderr and sits OUTSIDE root/, in the sandbox directory
// (boot.go:338). Two different bases, so no single relative name resolves to
// either, and the daemon's CWD is not a base at all. The scanner therefore read
// two files that never existed while the VMM wrote two other files.
//
// The adapter owns the paths outright: BootSpec.ConsoleLogPaths carries
// JAIL-RELATIVE names (the same namespace as serial_out_path), and the adapter
// roots them. A caller cannot name a host path the adapter does not use,
// because a host path is not a jail-relative name and is rejected at validate.
//
// Mutation that must turn this red: return the caller's relative names
// unchanged from machine.ConsoleLogs() (or root them under the sandbox dir
// instead of the jail, or under the jail for the stderr file).
func TestConsoleLogPathsNameTheFilesTheVMMWrites(t *testing.T) {
	h := newHarness(t, nil)
	spec := h.spec
	// The real caller's names, verbatim from app/create.go.
	spec.ConsoleLogPaths = []string{"serial.log", "fc-stderr.log"}

	m, err := h.rt.Boot(context.Background(), spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}

	serialWant := r_serialLog(h, &machine{jailDir: h.sandboxDir})
	stderrWant := r_stderrLog(h, &machine{jailDir: h.sandboxDir})
	want := []string{stderrWant, serialWant}

	got := m.ConsoleLogs()
	// The caller named serial.log first here, but the adapter's own default is
	// stderr-first; what this test pins is the RESOLUTION, so compare as a set
	// and then check each resolves to the file the VMM writes.
	if len(got) != len(want) {
		t.Fatalf("ConsoleLogs() = %v, want %v", got, want)
	}
	seen := map[string]bool{}
	for _, p := range got {
		seen[p] = true
	}
	for _, w := range want {
		if !seen[w] {
			t.Fatalf("ConsoleLogs() = %v, missing %q", got, w)
		}
	}

	// The invariant, measured rather than assumed: the serial path the console
	// scanner is handed is the path the VMM config actually names, and the
	// stderr path is the file launch() actually opened.
	cfg := h.config(t)
	serialRel := object(t, cfg["serial"], "serial")["serial_out_path"]
	if serialRel != "/serial.log" {
		t.Fatalf("serial.serial_out_path = %v, want /serial.log", serialRel)
	}
	wantSerial := filepath.Join(h.sandboxDir, "root", strings.TrimPrefix(serialRel.(string), "/"))
	// The serial path the scanner is handed must be the one the VMM writes.
	scannerSerial := ""
	for _, p := range got {
		if filepath.Base(p) == "serial.log" {
			scannerSerial = p
		}
	}
	if scannerSerial != wantSerial {
		t.Fatalf("scanner reads %q but the VMM writes %q (serial_out_path %v, chroot-relative)",
			scannerSerial, wantSerial, serialRel)
	}
	// The fake jailer wrote the console to that exact path (FAKE_CONSOLE_PATH),
	// so it must be readable there now.
	if _, err := os.Stat(scannerSerial); err != nil {
		t.Fatalf("the serial file the scanner is told to read does not exist: %v", err)
	}
	if _, err := os.Stat(stderrWant); err != nil {
		t.Fatalf("the stderr file the scanner is told to read does not exist: %v", err)
	}
}

// TestConsoleLogPathsRejectHostPaths: a caller naming an absolute host path is
// asking the adapter to use a file it does not write. The adapter owns the
// paths, so that is an invalid spec, not a silently ignored candidate.
func TestConsoleLogPathsRejectHostPaths(t *testing.T) {
	for name, paths := range map[string][]string{
		"absolute":     {"/var/log/serial.log"},
		"escapes jail": {"../../etc/passwd"},
		"rooted":       {"root/serial.log"},
		"empty name":   {""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			spec := h.spec
			spec.ConsoleLogPaths = paths
			if _, err := h.rt.Boot(context.Background(), spec); err == nil {
				t.Fatalf("Boot with ConsoleLogPaths = %v = nil, want a validation error", paths)
			}
			if _, err := os.Stat(h.argvFile); err == nil {
				t.Fatal("Boot rejected the spec but still launched the jailer")
			}
		})
	}
}

// TestConsoleLogPathsDefaultsWhenTheCallerNamesNone: the VMM always writes both
// files, so a caller that names nothing still gets the two real paths rather
// than a scanner with nothing to read.
func TestConsoleLogPathsDefaultsWhenTheCallerNamesNone(t *testing.T) {
	h := newHarness(t, nil)
	var spec ports.BootSpec = h.spec
	spec.ConsoleLogPaths = nil

	m, err := h.rt.Boot(context.Background(), spec)
	if err != nil {
		t.Fatalf("Boot with no console paths: %v", err)
	}
	want := []string{
		r_stderrLog(h, &machine{jailDir: h.sandboxDir}),
		r_serialLog(h, &machine{jailDir: h.sandboxDir}),
	}
	got := m.ConsoleLogs()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ConsoleLogs() = %v, want the adapter's own default %v", got, want)
	}
}
