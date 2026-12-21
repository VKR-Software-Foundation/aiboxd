package tests

import (
	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

// The returned machine reports what the boot configured: the pid-file ref, the console logs in order and copied, the guest attachment and the host-side vsock path.

// TestBootReadsPidFromThePidFileNotTheProcessTable is the constraint-1 guard.
// The fake jailer writes provenPid, which is not its own pid and not this test
// process's pid; a process-table scan or an os.Getpid() shortcut returns
// neither. Ref() must be the pid-file value.
func TestBootReadsPidFromThePidFileNotTheProcessTable(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if got := m.Ref(); got != provenPid {
		t.Fatalf("Ref() = %v, want %v read from %s", got, provenPid, filepath.Join(h.sandboxDir, "root", "firecracker-v1.17.0-x86_64.pid"))
	}
}

// TestBootConsoleLogsAreTheCandidatesInOrder pins the copy and the order: the
// order is the caller's, so collapsing or sorting the list would change which
// file a readiness wait reads first.
func TestBootConsoleLogsAreTheCandidatesInOrder(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	// The caller's order, resolved through the adapter's bases: stderr first,
	// then the serial log inside the jail root.
	want := []string{
		r_stderrLog(h, boot.NewMachine(0, nil, "", model.Attachment{}, h.sandboxDir)),
		r_serialLog(h, boot.NewMachine(0, nil, "", model.Attachment{}, h.sandboxDir)),
	}
	if got := m.ConsoleLogs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ConsoleLogs() = %v, want %v in that order", got, want)
	}
	// The returned slice must be a copy: a caller rewriting it must not change
	// what a later call returns.
	got := m.ConsoleLogs()
	got[0] = "clobbered"
	if m.ConsoleLogs()[0] == "clobbered" {
		t.Fatal("ConsoleLogs returned an aliased slice")
	}
}

// TestGuestNetworkIsTheBootSpecAttachment pins that the attachment handed to
// the VMM config and the one reported to the caller are the same value, so the
// guest interface cannot drift from what was written into fc.json.
func TestGuestNetworkIsTheBootSpecAttachment(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if got := m.GuestNetwork(); got != h.spec.Network {
		t.Fatalf("GuestNetwork() = %+v, want %+v", got, h.spec.Network)
	}
	nic := object(t, array(t, h.config(t)["network-interfaces"], "network-interfaces")[0], "network-interfaces[0]")
	if nic["host_dev_name"] != m.GuestNetwork().TAP() || nic["guest_mac"] != m.GuestNetwork().MAC() {
		t.Fatalf("config NIC %v disagrees with GuestNetwork %+v", nic, m.GuestNetwork())
	}
}

// TestVsockPathIsTheHostSideOfTheJailedUDS pins the one path that is easy to
// get wrong: uds_path is chroot-relative, so the dialable socket is
// <jail-root>/fc.sock (run.sh's `UDS_HOST`).
func TestVsockPathIsTheHostSideOfTheJailedUDS(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	want := filepath.Join(h.sandboxDir, "root", "fc.sock")
	if got := m.VsockPath(); got != want {
		t.Fatalf("VsockPath() = %q, want %q (host side of the chroot-relative /fc.sock)", got, want)
	}
}
