package tests

import (
	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"path/filepath"
	"testing"
)

// The host-writable accessor: Boot carries the writable path it was handed, so
// Stop has a DESTINATION for the guest's writes when it removes the jail tree.
//
// Firecracker opens the JAIL copy of the drive read-write, so every guest write
// lands there. Without this path on the handle, Stop can only delete the tree —
// which is what lost the guest's writes on every clean stop.

// TestBootCarriesTheHostWritablePath is the end-to-end half: the path comes from
// spec.WritablePath, not from a re-derivation of the artifact layout.
func TestBootCarriesTheHostWritablePath(t *testing.T) {
	h := newHarness(t, nil)
	spec := h.withWritable(t)
	machine, err := h.rt.Boot(context.Background(), spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	// The accessor is the adapter's own detail, not a port, so the concrete
	// handle is what carries it: Stop reads it from the same type.
	m, ok := machine.(*boot.Machine)
	if !ok {
		t.Fatalf("Boot returned %T, want *boot.Machine", machine)
	}
	if got := m.HostWritable(); got != spec.WritablePath {
		t.Fatalf("HostWritable() = %q, want the boot spec's %q", got, spec.WritablePath)
	}
}

// TestBootMachineHostWritableEchoesTheConstructor pins the constructor the Stop
// tests build their handles with, and the empty case: a boot with no writable
// drive reports "" rather than inventing a path.
func TestBootMachineHostWritableEchoesTheConstructor(t *testing.T) {
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	if got := boot.NewMachineWithWritable(0, nil, "", model.Attachment{}, "/jail/sb-1", host).HostWritable(); got != host {
		t.Fatalf("HostWritable() = %q, want %q", got, host)
	}
	if got := boot.NewMachine(0, nil, "", model.Attachment{}, "/jail/sb-1").HostWritable(); got != "" {
		t.Fatalf("HostWritable() = %q, want \"\" for a machine booted without a writable drive", got)
	}
}
