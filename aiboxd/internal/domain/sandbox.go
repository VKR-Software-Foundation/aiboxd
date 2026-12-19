package domain

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// State is the lifecycle of a sandbox. The table in transitions is the only
// authority on which moves are legal; nothing may mutate State directly.
type State int

const (
	StatePending State = iota
	StateBooting
	StateReady
	StateStopping
	StateStopped
	StateFailed
	// StateSnapshotting is the step between Stopping and Stopped in which the
	// writable rootfs is captured so the sandbox can be resumed later. It is
	// a state and not a flag because it is observable: a client that asks
	// while it runs gets 422 sandbox_snapshotting and retries, rather than
	// racing a boot against a half-copied disk.
	StateSnapshotting
)

func (s State) String() string {
	switch s {
	case StatePending:
		return "pending"
	case StateBooting:
		return "booting"
	case StateReady:
		return "ready"
	case StateStopping:
		return "stopping"
	case StateStopped:
		return "stopped"
	case StateFailed:
		return "failed"
	case StateSnapshotting:
		return "snapshotting"
	default:
		return "unknown"
	}
}

// transitions is the legal-move table:
//
//	Pending     → Booting | Failed
//	Booting     → Ready | Stopping | Failed
//	Ready       → Stopping | Snapshotting | Failed
//	Stopping    → Stopped | Failed
//	Snapshotting→ Stopped | Failed
//	Stopped     → Booting
//	Failed      → nil
//
// Stopped → Booting is the RESUME move, and it is what replaced the old rule
// that a stopped sandbox is terminal: a stopped route now answers 410/422 so
// the SDK's withResume retries, which turned "the SDK retries 410" from a wall
// into the contract. Each Stopped → Booting move
// advances the sandbox's session epoch (NewSession), so the wire session id
// describes one boot rather than one name.
//
// Failed is the only terminal state.
var transitions = map[State][]State{
	StatePending:      {StateBooting, StateFailed},
	StateBooting:      {StateReady, StateStopping, StateFailed},
	StateReady:        {StateStopping, StateSnapshotting, StateFailed},
	StateStopping:     {StateStopped, StateFailed},
	StateSnapshotting: {StateStopped, StateFailed},
	StateStopped:      {StateBooting},
	StateFailed:       nil,
}

// CanTransition reports whether from → to is a legal move.
func CanTransition(from, to State) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// TransitionError is returned for an illegal move and carries both ends so a
// caller can log or retry without re-reading the aggregate.
type TransitionError struct {
	From State
	To   State
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("%v: %v → %v", ErrInvalidTransition, e.From, e.To)
}

func (e *TransitionError) Unwrap() error { return ErrInvalidTransition }

// Attachment is the network side of a sandbox: the netns/namespace identity,
// the TAP the VMM binds, the guest address that TAP serves, and the hardware
// address the guest interface carries.
type Attachment struct {
	NetworkID string
	TAP       string
	IP        string
	PrefixLen int
	// MAC is the guest interface's hardware address in colon-separated,
	// lower-case, six-octet form (aa:fc:00:00:00:01). It is a required field,
	// not an optional one: the Firecracker config and the kata-agent
	// UpdateInterface payload both consume this single value, so a zero value
	// would be written to both and fail in the guest rather than here.
	MAC string
	// HostPeer is the host end of the veth pair that carries the sandbox's
	// egress, and HostPeerIP the address on it. Both are empty for an
	// attachment that never got egress (a create that failed before the
	// network was wired, and every attachment recorded before egress existed).
	//
	// They are recorded ON the attachment because Detach receives only the
	// stored copy: it has no other way to find the veth it must delete, and a
	// veth that outlives its namespace leaks a host device and a NAT rule for
	// the life of the host.
	HostPeer   string
	HostPeerIP string
}

func (a Attachment) validate() error {
	if a.NetworkID == "" {
		return fmt.Errorf("%w: attachment has no network id", ErrInvalidAttachment)
	}
	if a.TAP == "" {
		return fmt.Errorf("%w: attachment has no TAP device", ErrInvalidAttachment)
	}
	if a.IP == "" {
		return fmt.Errorf("%w: attachment has no guest IP", ErrInvalidAttachment)
	}
	if a.PrefixLen < 0 || a.PrefixLen > 32 {
		return fmt.Errorf("%w: prefix length %d out of range", ErrInvalidAttachment, a.PrefixLen)
	}
	if err := validateMAC(a.MAC); err != nil {
		return err
	}
	return nil
}

// validateMAC checks the six-octet colon form without importing net: the
// domain keeps a stdlib-and-parser-only import set (imports_test.go), and
// net.ParseMAC would also accept hyphen and dot separators that the VMM
// config and the agent both reject.
//
// Accepted: exactly 17 bytes, ':' at indexes 2, 5, 8, 11, 14, and hex
// digits elsewhere. Both cases are accepted here; Attach stores the canonical
// lower-case form, so the value the VMM config and the agent receive can only
// differ from this one in case, never in content.
func validateMAC(mac string) error {
	if mac == "" {
		return fmt.Errorf("%w: attachment has no MAC address", ErrInvalidAttachment)
	}
	if len(mac) != 17 {
		return fmt.Errorf("%w: MAC %q is %d bytes, want 17 as six colon-separated octets", ErrInvalidAttachment, mac, len(mac))
	}
	for i := 0; i < len(mac); i++ {
		c := mac[i]
		if i%3 == 2 {
			if c != ':' {
				return fmt.Errorf("%w: MAC %q has %q at index %d, want ':'", ErrInvalidAttachment, mac, string(c), i)
			}
			continue
		}
		if !isHexDigit(c) {
			return fmt.Errorf("%w: MAC %q has %q at index %d, want a hex digit", ErrInvalidAttachment, mac, string(c), i)
		}
	}
	return nil
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// MachineRef is the host-side identity of a booted microVM.
//
// The number is the pid recorded by the VMM's pid file, which for a jailed
// VMM is written by the jailer as <chroot-root>/<exec-file-basename>.pid — not
// discovered by matching process-table command lines (see README constraint
// 1). It is opaque to the domain beyond being an identity.
type MachineRef int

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
	image     ImageRef
	memoryMiB MemoryMiB
	vcpus     VCPUs
	state     State
	attach    *Attachment
	machine   MachineRef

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
}

// The wire values of Sandbox.StopReason. They are the strings the SDK's zod
// schema and the session body carry, so they are stated once here rather than
// spelled at the one call site.
const (
	// StopReasonSnapshot is a stop whose disk was captured as an explicit
	// snapshot: the session ended BECAUSE the client asked for a snapshot.
	StopReasonSnapshot = "snapshot"
)

func NewSandbox(id string, image ImageRef, memory MemoryMiB, vcpus VCPUs) (*Sandbox, error) {
	if err := validateID(id); err != nil {
		return nil, err
	}
	if !image.Valid() {
		return nil, fmt.Errorf("%w: image reference is unset", ErrInvalidImageRef)
	}
	if !memory.Valid() {
		return nil, fmt.Errorf("%w: memory %v is invalid", ErrInvalidMemory, memory)
	}
	if !vcpus.Valid() {
		return nil, fmt.Errorf("%w: %d vcpus is invalid", ErrInvalidVCPUs, vcpus)
	}
	return &Sandbox{
		id:           id,
		image:        image,
		memoryMiB:    memory,
		vcpus:        vcpus,
		state:        StatePending,
		sessionEpoch: 1,
	}, nil
}

// SandboxIDCharset is the alphabet a sandbox id may use, and it is NOT ours to
// widen: it is what the firecracker jailer accepts.
//
// The jailer's own rule is the tighter one — [A-Za-z0-9.-], with no '_' — and it
// re-checks the id AFTER create has returned, so an id it refuses would have
// been accepted by the API, built (network, artifacts, a boot attempt) and then
// failed with a 500 once the jailer exited. That is exactly what a live run did
// with the name "alpine_3.20":
//
//	boot "alpine_3.20": firecracker: jailer exited with code 1 before writing
//	its pid file; ... Invalid instance ID: Invalid char (_) at position 6
//
// So the domain keeps the intersection: every accepted id is bootable. If a
// future jailer accepts more, widen THIS constant and the adapter picks it up
// through domain.ValidateSandboxID — do not add a second copy in the adapter,
// which is how the original two rules drifted apart.
//
// Note this governs SANDBOX IDS only. Host names derived from an id, such as the
// TAP/netns names the network adapter builds, are a different alphabet and may
// contain anything their kernel interface accepts (network fitName uses '_').
//
// The constant is for READERS of this package. The validation MESSAGE must not
// quote it as an internal name: it is a wire-visible string, so it states the
// alphabet itself and leaves the jailer rationale here.
const SandboxIDCharset = "[A-Za-z0-9.-]"

// MaxSandboxIDLen bounds a sandbox id in bytes.
//
// An id is copied into a directory name, a jail directory, a netns name, a TAP
// name and the jailer's --id. The tightest fixed limit on that path is
// IFNAMSIZ: a TAP name is 15 bytes including its prefix, so a longer id forces
// the network adapter's fitName to cut the human-readable part before it ends.
// 32 is also the length of the jail session id the operator already uses.
const MaxSandboxIDLen = 32

// validateID enforces SandboxIDCharset and MaxSandboxIDLen, and refuses the two
// names that are path components rather than names. The adapter validates
// through ValidateSandboxID, so this table is the only one there is.
//
// The message names the rule, not the reason: a client can act on "ids are
// [A-Za-z0-9.-]" and can do nothing with the jailer's diagnostics. The reason
// lives on SandboxIDCharset, where the next reader of this code needs it.
func validateID(id string) error {
	if id == "" || strings.TrimSpace(id) != id {
		return fmt.Errorf("%w: %q is empty or padded", ErrInvalidID, id)
	}
	if id == "." || id == ".." {
		// Legal characters, but every path built from one of them resolves
		// somewhere else: "." is the directory itself and ".." is its parent.
		return fmt.Errorf("%w: %q is a path component, not a name; ids are %s",
			ErrInvalidID, id, SandboxIDCharset)
	}
	if len(id) > MaxSandboxIDLen {
		return fmt.Errorf("%w: %q is %d characters; ids are at most %d characters of %s",
			ErrInvalidID, id, len(id), MaxSandboxIDLen, SandboxIDCharset)
	}
	for j := 0; j < len(id); j++ {
		c := id[j]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' || c == '.':
		// '_' is deliberately absent: it is rejected here because the VMM's
		// jailer refuses it (see SandboxIDCharset). Adding it back reintroduces
		// a 500 at boot for a name create accepted.
		default:
			return fmt.Errorf("%w: %q contains %q; ids are %s", ErrInvalidID, id, string(c), SandboxIDCharset)
		}
	}
	return nil
}

// ValidateSandboxID is validateID for a caller outside the domain — the
// firecracker adapter, which must refuse an un-bootable id before it stages a
// jail. It exists so that adapter does not carry its own copy of the alphabet:
// a second copy is what let "alpine_3.20" past create and fail at boot.
func ValidateSandboxID(id string) error { return validateID(id) }

func (s *Sandbox) ID() string { return s.id }

func (s *Sandbox) Image() ImageRef { return s.image }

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

// Advance moves to the next state iff the transition table allows it. An
// illegal move returns *TransitionError and leaves the sandbox untouched.
func (s *Sandbox) Advance(to State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.advance(to)
}

// advance is the lock-free body; callers already hold mu for writing.
func (s *Sandbox) advance(to State) error {
	if !CanTransition(s.state, to) {
		return &TransitionError{From: s.state, To: to}
	}
	s.state = to
	return nil
}

// Attach records the network attachment, which CreateSandbox does after
// Network.Attach succeeds. The MAC is stored in its canonical lower-case form.
func (s *Sandbox) Attach(a Attachment) error {
	if err := a.validate(); err != nil {
		return err
	}
	c := a
	c.MAC = strings.ToLower(c.MAC)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attach = &c
	return nil
}

// SetMachineRef records the pid the runtime reported for the booted VM.
func (s *Sandbox) SetMachineRef(ref MachineRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.machine = ref
}

// RequireReady is the guard a use case applies before anything that needs a
// booted guest.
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

// NewSession claims the next boot generation. It is the FIRST step of a resume
// and is legal only from Stopped, so an id that is handed out for a boot is
// never handed out for a second, different boot: the epoch moves before the
// VM starts, and a refused boot still consumes the generation.
func (s *Sandbox) NewSession() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateStopped {
		return &TransitionError{From: s.state, To: StateBooting}
	}
	s.sessionEpoch++
	return nil
}

// SettleResume closes a resume: Booting → Ready AND the bookkeeping that a
// running sandbox must not carry, in ONE critical section.
//
// The fields are part of the transition, not a follow-up call. The boot
// re-provisioned the guest, so the disk has diverged from whatever it was
// captured as and the sandbox is no longer parked:
//
//   - writablePreserved=false: the preserved disk was consumed into a writable,
//   - currentSnapshotID="" and snapshottedAt=zero: the source snapshot id
//     describes a disk this sandbox no longer carries,
//   - stopReason="": the sandbox is running, and a stop reason describes why it
//     is not.
//
// Applied apart, each was a window in which a concurrent GET or list rendered a
// Ready sandbox with the previous boot's snapshot, capture time, stop reason or
// preserved flag. The epoch is deliberately not advanced here: NewSession
// claimed it, and incrementing twice would skip an id for a boot that happened.
//
// An illegal move applies NOTHING and returns the *TransitionError.
func (s *Sandbox) SettleResume() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.advance(StateReady); err != nil {
		return err
	}
	s.writablePreserved = false
	s.currentSnapshotID = ""
	s.snapshottedAt = time.Time{}
	s.stopReason = ""
	return nil
}

// SettleStop closes a stop that reached Stopped AND records why, in ONE critical
// section.
//
// The capture path must not be observable half-written: a sandbox that became
// Stopped and only then gained its currentSnapshotId, capture time and stop
// reason was, for that window, a stopped sandbox a client reads as
// "no snapshot, no reason".
//
// snapshotID is validated BEFORE the transition, so a value the domain refuses
// cannot stop a sandbox onto a reference it will not store. An empty snapshotID
// is the capture-FAILED shape: the sandbox is parked and resumable, and the
// reason is whatever the caller states ("" for "nothing was captured", which is
// what a failed copy must report rather than the reason of the previous stop).
//
// An illegal move applies NOTHING.
func (s *Sandbox) SettleStop(snapshotID string, at time.Time, reason string, preserved bool) error {
	if snapshotID != "" {
		if err := ValidateSnapshotID(snapshotID); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.advance(StateStopped); err != nil {
		return err
	}
	s.currentSnapshotID = snapshotID
	s.snapshottedAt = at
	s.stopReason = reason
	s.writablePreserved = preserved
	return nil
}

// SetWritablePreserved records whether stop kept the writable rootfs. It is the
// fact a resume is gated on: without a preserved disk there is nothing to boot.
//
// It is the FAILED-path setter: a teardown that ends in Failed has already
// discarded the disk and the flag is the only bookkeeping left. The two paths
// that reach Stopped/Ready set it with the transition, in SettleStop and
// SettleResume.
func (s *Sandbox) SetWritablePreserved(preserved bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writablePreserved = preserved
}

// WritablePreserved reports whether the writable rootfs outlived the last stop.
func (s *Sandbox) WritablePreserved() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.writablePreserved
}

// SetCurrentSnapshot records the snapshot a resume will boot from. The id is
// validated here because it becomes a path component: a value the domain
// refuses must not overwrite the previous one.
func (s *Sandbox) SetCurrentSnapshot(id string) error {
	if err := ValidateSnapshotID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentSnapshotID = id
	return nil
}

// ForgetSnapshot clears the snapshot reference, its capture time AND the stop
// reason when that reason is the snapshot's, in one critical section.
//
// It is what DELETING a snapshot applies, and the reason belongs with the
// reference: a session whose snapshot was deleted still rendered
// stopReason:"snapshot" with a stoppedAt and no snapshot id, which describes a
// capture that no longer exists. A stop reason for some other reason is left
// alone — this method knows one fact, the snapshot.
//
// The sandbox stays resumable: only the reference goes, never the preserved disk.
//
// The snapshot RECORD is untouched: this only forgets which captured disk the
// sandbox's own writable corresponds to.
func (s *Sandbox) ForgetSnapshot() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentSnapshotID = ""
	s.snapshottedAt = time.Time{}
	if s.stopReason == StopReasonSnapshot {
		s.stopReason = ""
	}
}

// ClearNetwork forgets the LIVE handles of the attachment a detach destroyed —
// the namespace and the TAP — and keeps the ADDRESS metadata (guest IP, prefix,
// MAC, host peer), in one critical section.
//
// The split is the point. The handles are what must not survive the stop: the
// netns and the TAP are gone, so serving them would point a reader (or a later
// Detach) at a dead namespace. The address metadata is still true of a stopped,
// resumable sandbox, and it is read from here: `sandbox stop -json` renders its
// record from the attachment (cmd/aiboxd/sandbox.go:recordOf), so dropping the
// whole value made a stopped sandbox report no address at all.
//
// A later Attach replaces the whole attachment, so nothing reads a stale one.
// A sandbox with no attachment is unchanged.
func (s *Sandbox) ClearNetwork() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attach == nil {
		return
	}
	kept := *s.attach
	kept.NetworkID = ""
	kept.TAP = ""
	s.attach = &kept
}

// CurrentSnapshotID is the snapshot of the preserved writable rootfs, or "".
func (s *Sandbox) CurrentSnapshotID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentSnapshotID
}

// SetSnapshottedAt records when the current snapshot was captured.
//
// The paths that reach Stopped or Ready record it with the transition
// (SettleStop, SettleResume); it remains for a caller that only has the time.
func (s *Sandbox) SetSnapshottedAt(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshottedAt = at
}

// SnapshottedAt is when the current snapshot was captured; zero if none.
func (s *Sandbox) SnapshottedAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshottedAt
}

// SetStopReason records why the sandbox stopped, for the closed paths that end
// in Failed. Empty clears it, which is what a resume does: the disk a stop
// parked is no longer a parked stop once a boot has consumed it. The paths that
// reach Stopped record it with SettleStop, and deleting a snapshot clears it with
// ForgetSnapshot.
func (s *Sandbox) SetStopReason(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopReason = reason
}

// StopReason is the wire reason the sandbox last stopped for, or "".
func (s *Sandbox) StopReason() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stopReason
}
