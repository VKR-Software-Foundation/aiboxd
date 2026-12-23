package model

import (
	"fmt"
	"time"

	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// SandboxRecord is the persistent projection of a Sandbox aggregate: every
// field needed to rebuild the aggregate after a daemon restart, and nothing
// that names a live host resource beyond the identity the runtime reported.
//
// It is a VALUE: Record returns a copy and NewSandboxFromRecord validates and
// restores one without replaying transitions.
type SandboxRecord struct {
	ID                string
	Image             image.ImageRef
	MemoryMiB         MemoryMiB
	VCPUs             VCPUs
	State             State
	Attachment        *AttachmentSpec
	MachineRef        MachineRef
	SessionEpoch      int
	CurrentSnapshotID string
	WritablePreserved bool
	SnapshottedAt     time.Time
	StopReason        string
	Ports             []int
	Env               map[string]string
}

// Record is the short spelling used by the repo and persistence adapter.
type Record = SandboxRecord

// Record returns a snapshot of the aggregate under its read lock.
func (s *Sandbox) Record() SandboxRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := SandboxRecord{
		ID:                s.id,
		Image:             s.image,
		MemoryMiB:         s.memoryMiB,
		VCPUs:             s.vcpus,
		State:             s.state,
		MachineRef:        s.machine,
		SessionEpoch:      s.sessionEpoch,
		CurrentSnapshotID: s.currentSnapshotID,
		WritablePreserved: s.writablePreserved,
		SnapshottedAt:     s.snapshottedAt,
		StopReason:        s.stopReason,
		Env:               cloneEnv(s.env),
	}
	if len(s.ports) > 0 {
		rec.Ports = make([]int, len(s.ports))
		copy(rec.Ports, s.ports)
	}
	if s.attach != nil {
		spec := AttachmentSpec{
			NetworkID:  s.attach.networkID,
			TAP:        s.attach.tap,
			IP:         s.attach.ip,
			PrefixLen:  s.attach.prefixLen,
			MAC:        s.attach.mac,
			HostPeer:   s.attach.hostPeer,
			HostPeerIP: s.attach.hostPeerIP,
			Uplink:     s.attach.uplink,
		}
		rec.Attachment = &spec
	}
	return rec
}

// NewSandboxFromRecord validates rec and restores the aggregate directly. It
// never replays transitions: the record is the state the aggregate had.
func NewSandboxFromRecord(rec SandboxRecord) (*Sandbox, error) {
	if err := validateID(rec.ID); err != nil {
		return nil, err
	}
	if !rec.Image.Valid() {
		return nil, fmt.Errorf("%w: image reference is unset", image.ErrInvalidImageRef)
	}
	if !rec.MemoryMiB.Valid() {
		return nil, fmt.Errorf("%w: memory %v is invalid", ErrInvalidMemory, rec.MemoryMiB)
	}
	if !rec.VCPUs.Valid() {
		return nil, fmt.Errorf("%w: %d vcpus is invalid", ErrInvalidVCPUs, rec.VCPUs)
	}
	if !rec.State.Valid() {
		return nil, fmt.Errorf("%w: %v", ErrInvalidState, rec.State)
	}
	if rec.SessionEpoch < 1 {
		return nil, fmt.Errorf("sandbox record %q has invalid session epoch %d", rec.ID, rec.SessionEpoch)
	}
	if rec.CurrentSnapshotID != "" {
		if err := kernel.ValidateSnapshotID(rec.CurrentSnapshotID); err != nil {
			return nil, fmt.Errorf("sandbox record %q: %w", rec.ID, err)
		}
	}
	if err := ValidatePorts(rec.Ports); err != nil {
		return nil, fmt.Errorf("sandbox record %q: %w", rec.ID, err)
	}
	var ports []int
	if len(rec.Ports) > 0 {
		ports = make([]int, len(rec.Ports))
		copy(ports, rec.Ports)
	}
	var attach *Attachment
	if rec.Attachment != nil {
		a, err := attachmentFromSpec(*rec.Attachment)
		if err != nil {
			return nil, err
		}
		attach = &a
	}
	return &Sandbox{
		id:                rec.ID,
		image:             rec.Image,
		memoryMiB:         rec.MemoryMiB,
		vcpus:             rec.VCPUs,
		state:             rec.State,
		attach:            attach,
		machine:           rec.MachineRef,
		sessionEpoch:      rec.SessionEpoch,
		currentSnapshotID: rec.CurrentSnapshotID,
		writablePreserved: rec.WritablePreserved,
		snapshottedAt:     rec.SnapshottedAt,
		stopReason:        rec.StopReason,
		ports:             ports,
		env:               cloneEnv(rec.Env),
	}, nil
}

// attachmentFromSpec restores an attachment from a record. The cleared form a
// stop or restart reconciliation leaves (both live handles empty, address
// metadata kept) is valid even though NewAttachment refuses it as a fresh
// attachment; it is validated through NewAttachment with a probe handle pair
// and then cleared again.
func attachmentFromSpec(spec AttachmentSpec) (Attachment, error) {
	if spec.NetworkID == "" && spec.TAP == "" {
		probe := spec
		probe.NetworkID = "cleared"
		probe.TAP = "cleared"
		a, err := NewAttachment(probe)
		if err != nil {
			return Attachment{}, err
		}
		return a.WithoutLiveHandles(), nil
	}
	return NewAttachment(spec)
}

// ReconcileAfterRestart folds the state a previous process left into what is
// true now: a sandbox that was not already settled (Pending, Booting, Ready,
// Stopping, Snapshotting) cannot still be running, so it becomes Failed; the
// machine ref and the live network handles (namespace, TAP) named resources of
// that dead process and are cleared; the address metadata and every snapshot
// field are kept. Stopped and Failed are left as they were. It is idempotent
// and fires the change hook only when something changed.
func (s *Sandbox) ReconcileAfterRestart() error {
	s.mu.Lock()
	changed := false
	if s.state != StateStopped && s.state != StateFailed {
		s.state = StateFailed
		changed = true
	}
	if s.machine != 0 {
		s.machine = 0
		changed = true
	}
	if s.attach != nil {
		kept := s.attach.WithoutLiveHandles()
		if kept != *s.attach {
			s.attach = &kept
			changed = true
		}
	}
	hook := s.onChange
	s.mu.Unlock()
	if changed && hook != nil {
		hook()
	}
	return nil
}
