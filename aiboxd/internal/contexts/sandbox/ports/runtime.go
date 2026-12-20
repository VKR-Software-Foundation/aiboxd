package ports

import (
	"context"

	"aiboxd/internal/contexts/sandbox/model"
)

// BootSpec is everything the runtime needs to start one microVM. It is
// deliberately transport-shaped rather than VMM-shaped: a Firecracker
// adapter, a Kata adapter and a test double all receive the same fields.
type BootSpec struct {
	SandboxID string
	VCPUs     model.VCPUs
	MemoryMiB model.MemoryMiB
	// KernelPath and RootFSPath are host paths to the boot artifacts, taken
	// from the image's Artifact entry rather than built from convention, so
	// the adapter never guesses a directory layout. RootFSPath is the guest OS
	// (vda), not the OCI image's filesystem: that one is the writable below.
	KernelPath string
	RootFSPath string
	// WritablePath is the per-sandbox writable filesystem (the ext4 packed from
	// the OCI image, cloned per sandbox). Empty means the sandbox boots with no
	// writable drive — which, in the proven setup, leaves the guest nothing to
	// mount as the container rootfs.
	WritablePath string
	// Network is the attachment this VM must bind. The TAP named here is
	// created owned by the uid the VMM runs as (README constraint 3).
	Network model.Attachment
	// ConsoleLogPaths are candidate host paths for the guest console. More
	// than one is allowed on purpose: the console may land in the VMM's own
	// stderr rather than the configured serial file, so boot-marker scanning
	// must not assume a single file (README constraint 4). Console markers are
	// how VM boot is observed; agent readiness is GuestAgent.WaitReady's job, not
	// a console scan's.
	ConsoleLogPaths []string
}

// Machine is the handle to one booted VM.
//
// A machine in this system IS a VM handle plus a console plus a vsock channel
// plus a network attachment, so all four are declared together. They were once
// split, with the last three on a separate ChannelMachine interface that
// embedded Machine; that was the wrong hedge, because it only moved the
// problem. GuestAgent.Exec receives a Machine, and the channel is exactly what it
// must not receive a Machine without, so the split forced every caller to type
// assert back to ChannelMachine at the point of use — a runtime failure where
// a compile error belongs, and a port whose declared signature did not match
// what its own contract required. Declaring the channel here makes an
// unconvincing Machine unwritable instead of merely discouraged.
type Machine interface {
	// Ref is the host-side identity recorded in the aggregate.
	//
	// For a jailed VMM this pid MUST come from the jailer's pid file
	// (<chroot-root>/<exec-file-basename>.pid), never from process-table
	// pattern matching: the jailer parent's argv contains every argument the
	// child received, so a pattern match returns the parent too (README
	// constraint 1).
	Ref() model.MachineRef
	// ConsoleLogs returns the candidate console paths, in the order given to
	// Boot, so a readiness wait can scan all of them.
	//
	// These are how VM BOOT is observed, not how agent readiness is: a marker in
	// a console file says the kernel got far enough to print, while GuestAgent's
	// WaitReady asks the guest agent whether it is serving. Boot and agent
	// readiness are separate facts and are deliberately observed separately.
	ConsoleLogs() []string
	// VsockPath is the host-side UDS the guest agent is exposed on, i.e. the
	// path handed to transport.NewVsock. It is a property of the booted VM,
	// not of the boot request, so only the adapter that booted it can report
	// it (the fake derives a per-VM path that binds to nothing).
	VsockPath() string
	// GuestNetwork is the addressing actually handed to the guest, which
	// UpdateInterface must repeat. It is the same value Boot received, so the
	// VMM config and the guest interface cannot drift into disagreeing.
	GuestNetwork() model.Attachment
}

// Runtime boots and stops microVMs.
type Runtime interface {
	// Boot starts a VM for spec and returns a handle to it.
	Boot(ctx context.Context, spec BootSpec) (Machine, error)
	// Stop terminates the VM behind m. It must be safe to call for a VM that
	// has already exited.
	//
	// It takes the HANDLE, not the ref, because a machine's identity on the
	// host is more than a pid. A jailed VMM also owns a directory — the jail
	// tree at <chroot-base>/<exec-file-basename>/<id>/ — that holds the staged
	// kernel and rootfs copies and must be removed after the process is gone.
	// A signature carrying only the ref could signal the pid and nothing else,
	// so every stopped sandbox leaked its tree; a handle is what lets the
	// adapter that staged a directory be the one that removes it.
	//
	// The Machine interface gains no accessor for this: the directory is an
	// implementation detail of the adapter, so the concrete handle carries it
	// and Stop type-asserts its own type. An adapter that stages nothing simply
	// ignores the handle beyond Ref.
	//
	// An adapter asserting that the VM is confined must do so functionally —
	// that the jail's config is visible through the process root and the host
	// tree is not — and never by comparing a readlink /proc/<pid>/root string
	// (README constraint 2).
	Stop(ctx context.Context, m Machine) error
}

// Diagnoser is an OPTIONAL capability of Runtime: a runtime that can describe a
// machine that has just failed.
//
// It is a separate, optional interface rather than a method on Runtime because
// most runtimes have nothing to add, and forcing every one of them — including the
// fake — to declare an empty method would be ceremony that hides the one adapter
// that can answer. Create and resume assert for it and degrade to no diagnostics.
type Diagnoser interface {
	// Diagnose returns a best-effort report of m: whether its process is still
	// alive and the bounded tail of what it wrote. It must not signal, kill or
	// modify anything, and must be safe to call for a machine that is already
	// gone.
	Diagnose(m Machine) string
}
