package boot

import (
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
)

// Machine is the handle to one booted VM. It implements ports.Machine.
//
// JailDir is the adapter's own detail, not a port accessor: the directory is
// where this adapter staged the kernel and rootfs copies, so it is only
// meaningful to this adapter, and Stop reads it from the handle. Adding it to
// ports.Machine instead would push a jailer layout convention into every other
// runtime, where it would be a field no implementation could honour.
type Machine struct {
	ref          model.MachineRef
	consolePaths []string
	vsock        string
	network      model.Attachment
	// jailDir is <ChrootBase>/<exec-basename>/<id>: the tree to remove once the
	// process is gone. Empty means nothing was staged.
	jailDir string
	// cgroupRoot is the hierarchy root of the per-VM cgroup the jailer created,
	// or "" when cgroups were disabled for this boot. Stop removes only the
	// leaf under it, never the shared parent.
	cgroupRoot string
	// hostWritable is the HOST artifact path the boot staged INTO the jail, or
	// "" when the boot spec had no writable drive. Firecracker opens the jail
	// COPY read-write, so this is the destination Stop must copy the jail copy
	// back to before it removes the tree: it is where the guest's writes belong.
	hostWritable string
}

// NewMachine is the handle Boot returns and the Stop tests construct: a
// MachineRef, the console candidates, the host-side vsock path, the attachment
// the config was generated from, and the directory this adapter staged.
func NewMachine(ref model.MachineRef, consolePaths []string, vsock string, network model.Attachment, jailDir string) *Machine {
	return &Machine{ref: ref, consolePaths: consolePaths, vsock: vsock, network: network, jailDir: jailDir}
}

// NewMachineWithCgroup is NewMachine plus the per-VM cgroup hierarchy root the
// boot created, so Stop knows there is a leaf to remove.
func NewMachineWithCgroup(ref model.MachineRef, consolePaths []string, vsock string, network model.Attachment, jailDir, cgroupRoot string) *Machine {
	m := NewMachine(ref, consolePaths, vsock, network, jailDir)
	m.cgroupRoot = cgroupRoot
	return m
}

// NewMachineWithWritable is NewMachine plus the HOST writable path the boot
// staged into the jail, so Stop has a destination for the guest's writes.
func NewMachineWithWritable(ref model.MachineRef, consolePaths []string, vsock string, network model.Attachment, jailDir, hostWritable string) *Machine {
	m := NewMachine(ref, consolePaths, vsock, network, jailDir)
	m.hostWritable = hostWritable
	return m
}

// Ref implements ports.Machine.
func (m *Machine) Ref() model.MachineRef { return m.ref }

// ConsoleLogs returns the candidates in the order Boot received them, as a
// copy, so a readiness wait can be handed the list without a caller being able
// to rewrite what this machine reports.
func (m *Machine) ConsoleLogs() []string {
	out := make([]string, len(m.consolePaths))
	copy(out, m.consolePaths)
	return out
}

// VsockPath implements ports.Machine.
func (m *Machine) VsockPath() string { return m.vsock }

// GuestNetwork is the attachment the config was generated from, not a
// re-derivation, so the VMM config and the guest interface cannot drift.
func (m *Machine) GuestNetwork() model.Attachment { return m.network }

// JailDir is the per-sandbox directory this adapter staged, or "" when nothing
// was staged. It is what Stop removes once the process is gone.
func (m *Machine) JailDir() string { return m.jailDir }

// CgroupRoot is the hierarchy root of the per-VM cgroup created for this boot,
// or "" when cgroups were disabled. Stop uses it to decide whether there is a
// leaf cgroup to remove.
func (m *Machine) CgroupRoot() string { return m.cgroupRoot }

// HostWritable is the HOST path of the writable drive this boot staged into the
// jail, or "" when the boot spec had no writable drive.
//
// It exists because the guest's writes are NOT at this path while the VM runs:
// staging copies the drive into the jail (a full copy, deliberately) and the
// VMM opens the jail copy read-write, so the jail copy is the live disk. Stop
// reads this as the destination to copy that copy back to. Like JailDir it is
// the adapter's own detail rather than a ports.Machine accessor: no other
// runtime stages a second copy, so the field would be meaningless there.
func (m *Machine) HostWritable() string { return m.hostWritable }

var _ ports.Machine = (*Machine)(nil)
