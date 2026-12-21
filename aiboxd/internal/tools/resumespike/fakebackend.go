package resumespike

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain/sandbox"
)

// This file is the fake backend: the FLOW's doubles. It has no KVM, no netns and
// no root, which is what lets the command prove the loop, its ordering and its
// assertions on any host.
//
// WHAT IT DOES PROVE: that runProbe mints a writable, discards it exactly once
// and only after both boot cycles, stops and re-attaches, provisions twice on two
// different machines, and fails on any of the assertions.
//
// WHAT IT DOES NOT PROVE: anything about kata-agent. The guest here is a map.
// The CreateContainer-on-an-existing-rootfs question can only be answered on a
// real guest, which is why the operator run exists.

// fakeMode is mode over the fake guest and an in-memory VMM counter. It records
// the event order so a test can assert the stop happened BEFORE the second boot
// and the discard happened LAST.
type FakeMode struct {
	guest    *FakeGuest
	store    *FakeStore
	nextID   uint64
	refs     map[uint64]*FakeMachine
	writable string

	events []string
}

// FakeMachine is one booted VM. The second boot gets a NEW one with a new ref,
// which is what makes the boot id change.
type FakeMachine struct {
	ref  uint64
	att  Attachment
	spec sandbox.BootSpec
}

// NewFakeMachine returns a fake machine with the given ref.
func NewFakeMachine(ref uint64) *FakeMachine { return &FakeMachine{ref: ref} }

func (m *FakeMachine) Ref() sandbox.MachineRef { return sandbox.MachineRef(m.ref) }

func (m *FakeMachine) ConsoleLogs() []string { return m.spec.ConsoleLogPaths }

func (m *FakeMachine) VsockPath() string { return "" }

func (m *FakeMachine) GuestNetwork() Attachment { return m.spec.Network }

// refOf is the numeric identity behind a Machine handle. The fake keys its maps
// by it, and the fake guest answers a boot id from it.
func refOf(m Machine) uint64 {
	if fm, ok := m.(*FakeMachine); ok {
		return fm.ref
	}
	return uint64(m.Ref())
}

func NewFakeMode(guest *FakeGuest, store *FakeStore) *FakeMode {
	m := &FakeMode{guest: guest, store: store, nextID: 9100, refs: map[uint64]*FakeMachine{}}
	// One ledger for the whole run: the guest appends to it too, so a test can
	// read attach/boot/marker-write/sync/stop as a single ordered sequence.
	guest.ledger = &m.events
	return m
}

// Events returns a copy of the shared event ledger.
func (f *FakeMode) Events() []string { return append([]string(nil), f.events...) }

// SetWritable records the disk both boot cycles must boot from. A path that
// changed between them would make the "kept the disk" claim vacuous.
func (f *FakeMode) SetWritable(path string) { f.writable = path }

func (f *FakeMode) Attach(_ context.Context, id string) (Attachment, error) {
	f.events = append(f.events, "attach")
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-" + id,
		TAP:       "tap-" + id,
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "02:fc:00:00:00:01",
	})
	if err != nil {
		return sandbox.Attachment{}, fmt.Errorf("fake attach: %w", err)
	}
	return att, nil
}

// Start is the create order: Boot → Carrier → Egress → WaitReady → Provision,
// the same sequence internal/domain/sandbox/usecase/create.go's provision runs.
func (f *FakeMode) Start(ctx context.Context, id string, att Attachment, art Artifact, dns []string,
	policy UserGroupPolicy) (Machine, Attachment, error) {
	if f.writable == "" {
		return nil, att, errors.New("fakeMode: setWritable was not called")
	}
	m := &FakeMachine{ref: f.nextID, att: att, spec: sandbox.BootSpec{
		SandboxID: id, KernelPath: art.KernelPath, RootFSPath: art.RootFSPath,
		WritablePath:    f.writable,
		Network:         att,
		ConsoleLogPaths: []string{"fc-stderr.log", "serial.log"},
	}}
	f.nextID++
	f.refs[m.ref] = m
	f.events = append(f.events, "boot")
	f.guest.boot(m.ref)

	// Carrier and Egress are the network's, and the fake has none to wire; their
	// absence here is stated rather than hidden.
	if err := f.guest.WaitReady(ctx, m); err != nil {
		return nil, att, fmt.Errorf("wait ready: %w", err)
	}
	if err := f.guest.Provision(ctx, m, GuestSpec{
		SandboxID: id, Hostname: id, Network: att, GIDPolicy: policy, DNS: dns,
	}); err != nil {
		return nil, att, fmt.Errorf("provision: %w", err)
	}
	return m, att, nil
}

// Stop records the teardown. A nil machine (a start that failed before Boot) is
// still a detach, so the namespace does not leak.
func (f *FakeMode) Stop(_ context.Context, m Machine, _ Attachment) error {
	if m == nil {
		f.events = append(f.events, "detach")
		return nil
	}
	f.events = append(f.events, "stop")
	return nil
}

func (f *FakeMode) Exec(ctx context.Context, m Machine, cmd Command) (ExecResult, error) {
	return f.guest.Exec(ctx, m, cmd)
}

var _ Mode = (*FakeMode)(nil)
