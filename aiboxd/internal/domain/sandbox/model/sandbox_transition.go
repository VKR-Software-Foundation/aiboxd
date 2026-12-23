package model

import (
	"fmt"
	"time"

	"aiboxd/internal/shared/kernel"
)

// Attach records the network attachment, which CreateSandbox does after
// Network.Attach succeeds and again after Egress records the host veth. The
// value is validated by NewAttachment (the constructor that produced it) and
// re-validated here, because Attach is the aggregate's own ingress: a caller
// that assembled an Attachment by hand — a fake, a test, a future adapter —
// cannot store a shape the aggregate would refuse.
func (s *Sandbox) Attach(a Attachment) error {
	if err := a.validate(); err != nil {
		return err
	}
	return s.mutate(func() error {
		s.attach = &a
		return nil
	})
}

// NewSession claims the next boot generation. It is the FIRST step of a resume
// and is legal only from Stopped, so an id that is handed out for a boot is
// never handed out for a second, different boot: the epoch moves before the
// VM starts, and a refused boot still consumes the generation.
func (s *Sandbox) NewSession() error {
	return s.mutate(func() error {
		if s.state != StateStopped {
			return &TransitionError{From: s.state, To: StateBooting}
		}
		if err := s.advance(StateBooting); err != nil {
			return err
		}
		s.sessionEpoch++
		return nil
	})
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
	return s.mutate(func() error {
		if err := s.advance(StateReady); err != nil {
			return err
		}
		s.writablePreserved = false
		s.currentSnapshotID = ""
		s.snapshottedAt = time.Time{}
		s.stopReason = ""
		return nil
	})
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
		if err := kernel.ValidateSnapshotID(snapshotID); err != nil {
			return err
		}
	}
	return s.mutate(func() error {
		if err := s.advance(StateStopped); err != nil {
			return err
		}
		s.currentSnapshotID = snapshotID
		s.snapshottedAt = at
		s.stopReason = reason
		s.writablePreserved = preserved
		return nil
	})
}

// requireSettledState is the guard the TEARDOWN-ONLY setters share.
//
// The bookkeeping below (the preserved disk, the stop reason, the live network
// handles) describes a sandbox in the phase after a teardown has begun: a
// stopped-and-parked sandbox, one mid-teardown, or one that failed its teardown.
// Applied in any other state each of them produces an aggregate that contradicts
// itself — a Pending sandbox carrying a preserved disk, a Ready one naming a stop
// that never happened — and the callers that would do it are all reachable from a
// race. Callers hold mu.
func (s *Sandbox) requireSettledState(what string) error {
	switch s.state {
	case StateStopping, StateSnapshotting, StateStopped, StateFailed:
		return nil
	default:
		return fmt.Errorf("%w: %s on sandbox %q in state %v", ErrInvalidTransition, what, s.id, s.state)
	}
}

// requireBootedState is the guard the SNAPSHOT-REFERENCE setters share.
//
// A snapshot reference describes the captured disk a sandbox is booting from or
// booted from, which a READY sandbox also legitimately carries: a create from a
// snapshot records the source AFTER the boot, under the sandbox lock, so the
// registry's current answer decides. It is illegal while the sandbox has never
// booted (Pending, Booting) — a claim about a disk no boot produced — and the two
// transient teardown states have their own settle paths. Callers hold mu.
func (s *Sandbox) requireBootedState(what string) error {
	switch s.state {
	case StateReady, StateStopping, StateStopped, StateFailed:
		return nil
	default:
		return fmt.Errorf("%w: %s on sandbox %q in state %v", ErrInvalidTransition, what, s.id, s.state)
	}
}

// SetWritablePreserved records whether stop kept the writable rootfs. It is the
// fact a resume is gated on: without a preserved disk there is nothing to boot.
//
// It is the FAILED-path setter: a teardown that ends in Failed has already
// discarded the disk and the flag is the only bookkeeping left. The two paths
// that reach Stopped/Ready set it with the transition, in SettleStop and
// SettleResume.
//
// It is legal only where a teardown can leave a disk: Stopping, Snapshotting,
// Stopped or Failed. Anywhere else it is refused with ErrInvalidTransition and
// applies NOTHING.
func (s *Sandbox) SetWritablePreserved(preserved bool) error {
	return s.mutate(func() error {
		if err := s.requireSettledState("set the preserved disk"); err != nil {
			return err
		}
		s.writablePreserved = preserved
		return nil
	})
}

// SetCurrentSnapshot records the snapshot a resume will boot from. The id is
// validated here because it becomes a path component: a value the domain
// refuses must not overwrite the previous one.
//
// Like the other bookkeeping setters it refuses a sandbox that has not booted,
// with ErrInvalidTransition, and applies NOTHING.
func (s *Sandbox) SetCurrentSnapshot(id string) error {
	if err := kernel.ValidateSnapshotID(id); err != nil {
		return err
	}
	return s.mutate(func() error {
		if err := s.requireBootedState("record the snapshot reference"); err != nil {
			return err
		}
		s.currentSnapshotID = id
		return nil
	})
}

// SetSourceSnapshot records the snapshot a create-from-snapshot booted from AND
// its capture time, in ONE critical section.
//
// The two come from ONE registry read (ports.SnapshotAttestation), so they must
// be observable together: a reader that saw the new id with the previous capture
// time would describe a source the sandbox never had. The id is validated before
// the mutation, and the booted-state guard refuses both fields together.
//
// The capture time has no error of its own to return: the time is metadata beside
// an id recorded in the same mutation, and the create has succeeded once that
// mutation commits.
func (s *Sandbox) SetSourceSnapshot(id string, at time.Time) error {
	if err := kernel.ValidateSnapshotID(id); err != nil {
		return err
	}
	return s.mutate(func() error {
		if err := s.requireBootedState("record the source snapshot"); err != nil {
			return err
		}
		s.currentSnapshotID = id
		s.snapshottedAt = at
		return nil
	})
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
//
// It is legal wherever a sandbox has booted (Ready, Stopping, Stopped or Failed):
// a running sandbox still names the snapshot it was created from.
func (s *Sandbox) ForgetSnapshot() error {
	return s.mutate(func() error {
		if err := s.requireBootedState("forget the snapshot reference"); err != nil {
			return err
		}
		s.currentSnapshotID = ""
		s.snapshottedAt = time.Time{}
		if s.stopReason == StopReasonSnapshot {
			s.stopReason = ""
		}
		return nil
	})
}

// ClearNetwork forgets the LIVE handles of the attachment a detach destroyed —
// the namespace and the TAP — and keeps the ADDRESS metadata (guest IP, prefix,
// MAC, host peer), in one critical section.
//
// The split is the point, and it is stated once in Attachment.WithoutLiveHandles:
// the handles are what must not survive the stop, because the netns and the TAP
// are gone, so serving them would point a reader (or a later Detach) at a dead
// namespace. The address metadata is still true of a stopped, resumable sandbox,
// and `sandbox stop -json` renders its record from it, so dropping the whole
// value made a stopped sandbox report no address at all.
//
// A later Attach replaces the whole attachment, so nothing reads a stale one.
// A sandbox with no attachment is unchanged.
//
// It is legal only in a teardown state (Stopping, Snapshotting, Stopped or
// Failed): only a teardown detaches, and clearing the handles of a booting or
// running sandbox would leave a live netns nobody can name.
func (s *Sandbox) ClearNetwork() error {
	return s.mutate(func() error {
		if err := s.requireSettledState("clear the network handles"); err != nil {
			return err
		}
		if s.attach == nil {
			return nil
		}
		kept := s.attach.WithoutLiveHandles()
		s.attach = &kept
		return nil
	})
}

// SetSnapshottedAt records when the current snapshot was captured.
//
// The paths that reach Stopped or Ready record it with the transition
// (SettleStop, SettleResume), and create-from-snapshot records it with the id in
// SetSourceSnapshot; it remains as a test seam for a caller that only has the
// time, and like the other snapshot-reference setters it refuses a sandbox that
// has not booted.
func (s *Sandbox) SetSnapshottedAt(at time.Time) error {
	return s.mutate(func() error {
		if err := s.requireBootedState("record the capture time"); err != nil {
			return err
		}
		s.snapshottedAt = at
		return nil
	})
}

// SetStopReason records why the sandbox stopped, for the closed paths that end
// in Failed. Empty clears it, which is what a resume does: the disk a stop
// parked is no longer a parked stop once a boot has consumed it. The paths that
// reach Stopped record it with SettleStop, and deleting a snapshot clears it with
// ForgetSnapshot.
//
// Like the other bookkeeping setters it is legal only in a settled state
// (Stopping, Stopped or Failed): a sandbox that never stopped has no reason.
// Test seam: only the model and snapshot tests call it.
func (s *Sandbox) SetStopReason(reason string) error {
	return s.mutate(func() error {
		if err := s.requireSettledState("record the stop reason"); err != nil {
			return err
		}
		s.stopReason = reason
		return nil
	})
}
