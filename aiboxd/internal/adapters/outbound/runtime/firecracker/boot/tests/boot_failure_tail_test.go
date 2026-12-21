package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// chownCall is one recorded Chown invocation.

// A boot failure explains itself: the bounded VMM stderr and serial tails are quoted, and diagnose reports liveness plus the same bounded tails.

// ---- merged boot / stage / stop / diagnose / dump suite ----
// TestBootFailureCarriesTheVMMStderrTail is the §3 requirement: a boot failure
// must explain itself.
//
// The first real boot failed with the VMM exiting on EACCES for vdb, but Boot
// returned nil (the jailer writes its pid file before exec), the create
// compensator then removed the whole sandbox directory (domain/sandbox/usecase/create_compensate.go),
// and fc-stderr.log went with it. The operator had no host artifact to read at
// all; the cause had to be derived from source.
//
// A bounded tail of the VMM's stderr in the error prevents that: the next
// failure names the file and quotes the lines that explain it.
//
// Mutation that must turn this red: drop the tail from JailerExitError.Error()
// (or stop reading fc-stderr.log when the jailer exits).
func TestBootFailureCarriesTheVMMStderrTail(t *testing.T) {
	const line = "ERROR: invalid block device: failed to open /artifact.ext4: Permission denied (os error 13)"
	h := newHarness(t, map[string]string{"FAKE_EXIT": "1", "FAKE_STDERR": line})

	_, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil, want an error when the VMM exits non-zero")
	}
	if !strings.Contains(err.Error(), line) {
		t.Fatalf("Boot error does not quote the VMM's stderr:\n%v\nwant it to contain:\n%s", err, line)
	}
	// It must also name the file, so the operator can read past the tail rather
	// than guess where the log went.
	wantPath := filepath.Join(h.sandboxDir, "fc-stderr.log")
	if !strings.Contains(err.Error(), wantPath) {
		t.Fatalf("Boot error does not name %s:\n%v", wantPath, err)
	}
}

// TestBootFailureTailIsBounded: the tail is the LAST 40 lines. A VMM that
// printed a hundred lines of progress before dying must report the end of them,
// not the beginning.
func TestBootFailureTailIsBounded(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "noise line %d\n", i)
	}
	b.WriteString("FATAL: could not open /artifact.ext4\n")
	h := newHarness(t, map[string]string{"FAKE_EXIT": "2", "FAKE_STDERR": b.String()})

	_, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil, want an error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "FATAL: could not open /artifact.ext4") {
		t.Fatalf("the tail dropped the last line, which is the one that matters:\n%v", msg)
	}
	for _, early := range []string{"noise line 0\n", "noise line 60\n"} {
		if strings.Contains(msg, early) {
			t.Fatalf("the tail is not bounded to the last 40 lines; it includes %q:\n%v", early, msg)
		}
	}
	// 100 noise lines + the FATAL line = 101; the last 40 start at noise 61.
	if !strings.Contains(msg, "noise line 61\n") {
		t.Fatalf("the tail should start at line 61 of 101 (last 40):\n%v", msg)
	}
}

// TestBootFailureCarriesTheSerialTailToo: Firecracker's own diagnostics can land
// on the serial console rather than stderr (README constraint 4 -- that is why
// there are two candidates at all), so a kernel panic must be quoted too.
func TestBootFailureCarriesTheSerialTailToo(t *testing.T) {
	const panicLine = "[    0.412345] Kernel panic - not syncing: VFS: Unable to mount root fs"
	h := newHarness(t, map[string]string{
		"FAKE_EXIT":   "1",
		"FAKE_STDERR": "exiting",
		// FAKE_CONSOLE_EXIT makes the stub write the console BEFORE it exits,
		// the way a VMM that panicked while booting would.
		"FAKE_CONSOLE_EXIT": "1",
		"FAKE_CONSOLE_TEXT": panicLine,
	})

	_, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil, want an error")
	}
	if !strings.Contains(err.Error(), panicLine) {
		t.Fatalf("Boot error does not quote the serial log:\n%v\nwant it to contain:\n%s", err, panicLine)
	}
}

// TestDiagnoseReportsLivenessAndTail is the post-Boot half of §3: Boot returned a
// machine, then the carrier or WaitReady wait failed, by which time the VMM may
// already have died. Whatever reports that failure must be able to say whether
// the process is still alive and what it last wrote.
//
// Liveness is read from /proc/<pid>/status -- the same rule Stop uses, never a
// process-table match (README constraint 1).
//
// Mutation that must turn this red: make diagnose() return only the log tails,
// or report every machine as running.
func TestDiagnoseReportsLivenessAndTail(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	mm := m.(*boot.Machine)
	rt := diagnoseRuntime(t, h)

	// Alive: this test process's own pid is certainly running. diagnose never
	// signals anything, it only reads status.
	alive := boot.NewMachine(model.MachineRef(os.Getpid()), nil, "", model.Attachment{}, mm.JailDir())
	if got := rt.Diagnose(alive); !strings.Contains(got, "is still running") {
		t.Fatalf("diagnose(live) = %q, want it to say the process is still running", got)
	}

	// Dead: above any configured pid_max.
	dead := boot.NewMachine(1<<22, nil, "", model.Attachment{}, mm.JailDir())
	got := rt.Diagnose(dead)
	if !strings.Contains(got, "is no longer running") {
		t.Fatalf("diagnose(dead) = %q, want it to say the process is gone", got)
	}
	// Both the stderr log and the serial log are NAMED when they have content;
	// here the stub jailer exited 0 and wrote nothing to stderr, so only the
	// serial log has a tail. What must hold in both cases is that the serial
	// log is named and quoted.
	if !strings.Contains(got, r_serialLog(h, mm)) {
		t.Fatalf("diagnose() does not name the serial log:\n%s", got)
	}
	if !strings.Contains(got, "Reached target kata-containers.target") {
		t.Fatalf("diagnose() does not quote the serial log the fake VMM wrote:\n%s", got)
	}
	// With stderr content present, the stderr path is named too.
	if err := os.WriteFile(r_stderrLog(h, mm), []byte("ERROR: EACCES on /artifact.ext4"), 0o644); err != nil {
		t.Fatal(err)
	}
	got = rt.Diagnose(dead)
	if !strings.Contains(got, r_stderrLog(h, mm)) {
		t.Fatalf("diagnose() does not name the stderr log after it has content:\n%s", got)
	}
	if !strings.Contains(got, "EACCES on /artifact.ext4") {
		t.Fatalf("diagnose() does not quote the stderr log:\n%s", got)
	}
}

// diagnoseRuntime builds the composed runtime whose Diagnose is the live
// implementation.
func diagnoseRuntime(t *testing.T, h *harness) *firecracker.Runtime {
	t.Helper()
	rt, err := firecracker.New(h.rt.Config())
	if err != nil {
		t.Fatalf("firecracker.New: %v", err)
	}
	return rt
}

// TestBooterHasNoDiagnoseMethod pins that the boot slice no longer carries a
// second, dead Diagnose implementation beside the live Runtime.Diagnose.
func TestBooterHasNoDiagnoseMethod(t *testing.T) {
	if _, ok := reflect.TypeOf((*boot.Booter)(nil)).MethodByName("Diagnose"); ok {
		t.Error("*boot.Booter still exposes Diagnose; the live implementation belongs to the runtime's process controller")
	}
	if _, ok := reflect.TypeOf((*firecracker.Runtime)(nil)).MethodByName("Diagnose"); !ok {
		t.Error("*firecracker.Runtime does not expose Diagnose; the live implementation disappeared")
	}
}

// r_stderrLog / r_serialLog name the two files from the adapter's own layout
// helpers, so the test asserts the mapping the adapter uses rather than
// rebuilding it.
func r_stderrLog(h *harness, m *boot.Machine) string {
	return h.rt.Config().StderrLogPath(filepath.Base(m.JailDir()))
}

func r_serialLog(h *harness, m *boot.Machine) string {
	return h.rt.Config().SerialLogPath(filepath.Base(m.JailDir()))
}

// TestDiagnoseIsBounded: a helper that quotes a log must not quote all of it.
//
// Mutation that must turn this red: read the whole file instead of the tail.
func TestDiagnoseIsBounded(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	mm := m.(*boot.Machine)
	var b strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "stderr noise %d\n", i)
	}
	if err := os.WriteFile(filepath.Join(mm.JailDir(), "fc-stderr.log"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := diagnoseRuntime(t, h).Diagnose(m); strings.Contains(got, "stderr noise 0\n") {
		t.Fatalf("diagnose() included the first line of a 200-line log:\n%s", got)
	}
}
