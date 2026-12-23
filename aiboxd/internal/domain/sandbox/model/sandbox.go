package model

import (
	"fmt"
	"sync"
	"time"

	"aiboxd/internal/shared/image"
)

// Sandbox is the aggregate root. Its state may only move through Advance,
// which enforces the transition table, so no caller can observe a state the
// machine does not permit.
//
// Every method takes the pointer and reads or writes under mu: the aggregate is
// shared by the HTTP handlers, the stop use case and (from resume on) a boot
// running concurrently with a status read, so "one reader, one writer" cannot
// be assumed anywhere. There is deliberately no value form — a copy of a
// Sandbox would carry a copy of the mutex.
type Sandbox struct {
	mu sync.RWMutex

	id        string
	image     image.ImageRef
	memoryMiB MemoryMiB
	vcpus     VCPUs
	state     State
	attach    *Attachment
	machine   MachineRef
	ports     []int
	env       map[string]string

	// sessionEpoch is the boot generation this sandbox is serving: 1 for the
	// first boot, incremented by each resume. The wire session id is derived
	// from it (SessionID), so an id names one boot and not one name.
	sessionEpoch int
	// currentSnapshotID identifies the preserved writable rootfs a resume
	// boots from. Empty means "no snapshot": either nothing has been captured
	// yet, or the sandbox never stopped.
	currentSnapshotID string
	// writablePreserved reports whether stop kept the writable rootfs instead
	// of discarding it, i.e. whether a resume can happen at all.
	writablePreserved bool
	// snapshottedAt is when currentSnapshotID was captured, for diagnostics
	// and for a TTL sweep to decide what is stale.
	snapshottedAt time.Time
	// stopReason is WHY the sandbox stopped, as the wire reports it
	// (session.stopReason): StopReasonSnapshot when the stop captured an
	// explicit snapshot, empty otherwise. It is not a state and gates nothing —
	// it describes the transition that produced Stopped, which a reader of the
	// state alone cannot tell from a plain stop.
	stopReason string

	// onChange is the persistence hook, invoked after the write lock is
	// released on every successful mutation. It is never called under mu.
	onChange func()
}

// The wire values of Sandbox.StopReason. They are the strings the SDK's zod
// schema and the session body carry, so they are stated once here rather than
// spelled at the one call site.
const (
	// StopReasonSnapshot is a stop whose disk was captured as an explicit
	// snapshot: the session ended BECAUSE the client asked for a snapshot.
	StopReasonSnapshot = "snapshot"
)

func NewSandbox(id string, ref image.ImageRef, memory MemoryMiB, vcpus VCPUs) (*Sandbox, error) {
	if err := validateID(id); err != nil {
		return nil, err
	}
	if !ref.Valid() {
		return nil, fmt.Errorf("%w: image reference is unset", image.ErrInvalidImageRef)
	}
	if !memory.Valid() {
		return nil, fmt.Errorf("%w: memory %v is invalid", ErrInvalidMemory, memory)
	}
	if !vcpus.Valid() {
		return nil, fmt.Errorf("%w: %d vcpus is invalid", ErrInvalidVCPUs, vcpus)
	}
	return &Sandbox{
		id:           id,
		image:        ref,
		memoryMiB:    memory,
		vcpus:        vcpus,
		state:        StatePending,
		sessionEpoch: 1,
	}, nil
}

func (s *Sandbox) ID() string { return s.id }

func (s *Sandbox) Image() image.ImageRef { return s.image }

func (s *Sandbox) MemoryMiB() MemoryMiB { return s.memoryMiB }

func (s *Sandbox) VCPUs() VCPUs { return s.vcpus }

func (s *Sandbox) State() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

// Attachment returns a copy of the current attachment, or nil.
func (s *Sandbox) Attachment() *Attachment {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.attach == nil {
		return nil
	}
	c := *s.attach
	return &c
}

func (s *Sandbox) MachineRef() MachineRef {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.machine
}

// SetOnChange installs the hook run after every successful mutation. It is
// called outside the aggregate lock.
func (s *Sandbox) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

// mutate runs fn under the write lock and fires the change hook after releasing
// it on success. A refused call applies nothing and fires nothing.
func (s *Sandbox) mutate(fn func() error) error {
	s.mu.Lock()
	if err := fn(); err != nil {
		s.mu.Unlock()
		return err
	}
	hook := s.onChange
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// Advance moves to the next state iff the transition table allows it. An
// illegal move returns *TransitionError and leaves the sandbox untouched.
func (s *Sandbox) Advance(to State) error {
	return s.mutate(func() error { return s.advance(to) })
}

// advance is the lock-free body; callers already hold mu for writing.
func (s *Sandbox) advance(to State) error {
	if !CanTransition(s.state, to) {
		return &TransitionError{From: s.state, To: to}
	}
	s.state = to
	return nil
}

// SetMachineRef records the pid the runtime reported for the booted VM. It is
// the BOOT half of the machine lifecycle: a machine ref describes a process, so
// it is legal only in the two states a Boot can start in (Booting, Ready) and is
// refused with ErrInvalidTransition anywhere else, applying NOTHING. The teardown
// half is ForgetMachine.
func (s *Sandbox) SetMachineRef(ref MachineRef) error {
	return s.mutate(func() error {
		if s.state != StateBooting && s.state != StateReady {
			return fmt.Errorf("%w: record a machine on sandbox %q in state %v", ErrInvalidTransition, s.id, s.state)
		}
		s.machine = ref
		return nil
	})
}

// ForgetMachine drops the machine ref after the VMM it names has been stopped.
//
// It is the TEARDOWN half of the machine lifecycle and the only clear: it
// describes the state a teardown leaves behind (Stopping, Snapshotting, Stopped,
// Failed), and is refused with ErrInvalidTransition elsewhere. A refused clear
// leaves the ref in place, because a later stop must still be able to kill the
// process it names.
func (s *Sandbox) ForgetMachine() error {
	return s.mutate(func() error {
		if err := s.requireSettledState("forget the machine"); err != nil {
			return err
		}
		s.machine = 0
		return nil
	})
}

// RequireReady refuses unless the sandbox is Ready. Test seam: only the model
// tests call it.
func (s *Sandbox) RequireReady() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state != StateReady {
		return fmt.Errorf("%w: sandbox %q is %v", ErrNotReady, s.id, s.state)
	}
	return nil
}

// CurrentSessionEpoch is the boot generation in progress. The first boot is 1.
func (s *Sandbox) CurrentSessionEpoch() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sessionEpoch
}

// CurrentSessionID is the wire session id of the current epoch.
func (s *Sandbox) CurrentSessionID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return SessionID(s.id, s.sessionEpoch)
}

// CurrentSnapshotID is the snapshot of the preserved writable rootfs, or "".
func (s *Sandbox) CurrentSnapshotID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentSnapshotID
}

// WritablePreserved reports whether the writable rootfs outlived the last stop.
func (s *Sandbox) WritablePreserved() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.writablePreserved
}

// SnapshottedAt is when the current snapshot was captured; zero if none.
func (s *Sandbox) SnapshottedAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshottedAt
}

// StopReason is the wire reason the sandbox last stopped for, or "".
func (s *Sandbox) StopReason() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stopReason
}
