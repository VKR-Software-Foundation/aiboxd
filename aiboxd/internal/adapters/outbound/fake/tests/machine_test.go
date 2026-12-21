package tests

import (
	"aiboxd/internal/domain/sandbox"
	"context"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
)

// TestMachineCarriesItsChannel pins the interface shape the agents rely on: a
// booted machine IS a VM handle plus a console plus a vsock channel plus a
// network attachment, so a bare sandbox.Machine variable is already enough to
// address the guest. Two consequences are asserted, because either alone would
// hide the defect this replaced: the concrete value must satisfy sandbox.Machine
// (no type assertion anywhere above), and the two channel facts must be the
// per-machine values the fake advertises, not zero values that would let an
// adapter dial "" and fail at the far end.
func TestMachineCarriesItsChannel(t *testing.T) {
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	rt := fake.NewRuntime(fake.NewRecorder())
	m, err := rt.Boot(context.Background(), sandbox.BootSpec{SandboxID: "sb-1", Network: att})
	if err != nil {
		t.Fatal(err)
	}

	// Boot returns sandbox.Machine; if Machine carries the channel, both of the
	// following compile and need no assertion. They are written against the
	// interface type on purpose.
	var mach sandbox.Machine = m
	gotPath := mach.VsockPath()
	if gotPath != "/run/aiboxd/sb-1/kata.sock" {
		t.Fatalf("VsockPath = %q, want the per-machine %q", gotPath, "/run/aiboxd/sb-1/kata.sock")
	}
	// The guest addressing must be the same value Boot was handed, not a
	// re-derivation: one field feeds both the FC config and UpdateInterface.
	if got := mach.GuestNetwork(); got != att {
		t.Fatalf("GuestNetwork = %+v, want the BootSpec attachment %+v", got, att)
	}

	// Distinct VMs must not share a channel; a constant path would make the
	// second sandbox talk to the first one's guest.
	m2, err := rt.Boot(context.Background(), sandbox.BootSpec{SandboxID: "sb-2", Network: att})
	if err != nil {
		t.Fatal(err)
	}
	if m2.VsockPath() == gotPath {
		t.Fatalf("two machines share VsockPath %q", gotPath)
	}
}

// TestFakeNetworkReportsTheMACItAdvertises checks the fake speaks the same
// value through Attach and through Boot: a sandbox is created by attaching
// and then booting with the returned attachment, so the two must agree or a
// test would pass while a real guest got a different address than the host
// believed it configured.
func TestFakeNetworkReportsTheMACItAdvertises(t *testing.T) {
	rec := fake.NewRecorder()
	net := fake.NewNetwork(rec)
	rt := fake.NewRuntime(rec)
	ctx := context.Background()

	att, err := net.Attach(ctx, "sb-1")
	if err != nil {
		t.Fatal(err)
	}
	if att.MAC() == "" {
		t.Fatal("Attach returned no MAC")
	}

	m, err := rt.Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1", Network: att})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.GuestNetwork().MAC(); got != att.MAC() {
		t.Fatalf("GuestNetwork().MAC = %q, want the attached %q", got, att.MAC())
	}
	// The same value must reach Boot's recorded spec.
	specs := rt.Specs()
	if len(specs) != 1 {
		t.Fatalf("specs = %d, want 1", len(specs))
	}
	if got := specs[0].Network.MAC(); got != att.MAC() {
		t.Fatalf("BootSpec.Network.MAC = %q, want the attached %q", got, att.MAC())
	}
}
