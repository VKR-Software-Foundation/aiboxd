package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// syncTimeout bounds the guest flush stop runs before killing the VM.
//
// It is short because the flush is a sync(2) inside a healthy guest, not a
// backup: a guest that cannot complete one in five seconds is stuck, and waiting
// longer only delays the stop that is going to kill it anyway. The flush's
// failure is NON-FATAL (see stopReady), so a hung guest costs the stop five
// seconds and nothing else.
const syncTimeout = 5 * time.Second

// StopSandbox tears a sandbox down: the guest is flushed, the runtime stopped,
// the network detached, and a Ready sandbox's writable rootfs PRESERVED so it can
// be resumed.
//
// It is idempotent: stopping a sandbox that is already Stopped is a no-op that
// returns nil and touches nothing, because a caller retrying a stop must not
// resurrect side effects or fail on the second attempt.
//
// Every stop runs under the per-sandbox lock, held for the WHOLE operation, so a
// resume (or a second stop) of the same sandbox cannot interleave with the
// teardown: the lock is what makes "the snapshot the stop left" and "the disk the
// resume boots" the same instant.
type StopSandbox struct {
	deps Deps
	repo *Repo
}

// NewStopSandbox wires the use case against deps and repo.
//
// It panics when deps.validate() fails. An invalid Deps is a programmer error
// at composition-root wiring time, not a runtime condition a caller can act on,
// so it is reported at startup rather than on the first command.
// Deps.validate() rejects any Deps with a nil port or a nil Machines map:
// Runtime, Network, Agent, Artifacts, IDs, Machines, Sandboxes and Locks must all
// be non-nil.
func NewStopSandbox(deps Deps, repo *Repo) *StopSandbox {
	if err := deps.validate(); err != nil {
		panic(err)
	}
	return &StopSandbox{deps: deps, repo: repo}
}

func (u *StopSandbox) StopSandbox(ctx context.Context, sandboxID string) error {
	_, err := u.stop(ctx, sandboxID, 0)
	return err
}

// StopSession is StopSandbox addressed by WIRE SESSION ID, for the HTTP route,
// which has only the derived "sess_<name>[_<epoch>]" value to work with. It
// returns the stopped aggregate so the handler can render the session body from
// the same state it just produced rather than re-reading after a racy second
// lookup.
//
// The id is parsed STRICTLY by domain.ParseSessionID. An id it refuses names no
// sandbox, so it is the same ErrSandboxNotFound a never-created name is — the
// handler answers the named 404 either way.
//
// An id that parses but names an epoch the sandbox has already left is the RESUME
// SIGNAL (ErrSandboxStopped, 410): the session ended, and stopping the sandbox
// serving the CURRENT epoch because a client held a stale id would kill a running
// sandbox nobody asked to stop. The epoch is not touched and no lock is taken —
// the check reads the aggregate only.
func (u *StopSandbox) StopSession(ctx context.Context, sessionID string) (*domain.Sandbox, error) {
	sandboxID, epoch, ok := domain.ParseSessionID(sessionID)
	if !ok {
		return nil, fmt.Errorf("%w: %q is not a session id", domain.ErrSandboxNotFound, sessionID)
	}
	// The epoch may move between this check and the lock (a concurrent resume),
	// so stop() re-checks it under the lock; this read exists so a stale id is
	// refused without waiting for a stop to finish.
	sb, err := u.repo.Get(sandboxID)
	if err != nil {
		return nil, err
	}
	if sb.CurrentSessionEpoch() != epoch {
		return nil, fmt.Errorf("%w: session %q ended; sandbox %q is serving %q",
			ErrSandboxStopped, sessionID, sandboxID, sb.CurrentSessionID())
	}
	return u.stop(ctx, sandboxID, epoch)
}

// stop is the shared body: lock, re-read, transition, tear down, preserve, settle.
//
// epoch is the session the caller addressed (0 for StopSandbox, which names the
// sandbox rather than a boot). It is re-checked under the lock, because a resume
// that completed while this waited on the lock has moved the sandbox to a NEW
// epoch: stopping it then would be the stale-id bug arriving one lock later.
//
// A stop WAITS for the lock, then re-reads. Two stops of the same sandbox
// serialize: the second finds Stopped and is the idempotent no-op, rather than a
// conflict the SDK's withResume would never retry. A stop that waited behind a
// snapshot or another stop sees the state that verb left and answers it
// (422 sandbox_snapshotting / sandbox_stopping), and one that waited behind a
// resume stops the Ready sandbox the resume produced.
func (u *StopSandbox) stop(ctx context.Context, sandboxID string, epoch int) (*domain.Sandbox, error) {
	release, err := u.deps.Locks.Acquire(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	defer release()

	// RE-READ under the lock. Everything before the lock was a hint: the state,
	// the epoch and the machine ref may all have moved while this wait was
	// parked, and acting on the pre-lock copy is how a stop tears down a sandbox
	// a resume just booted.
	sb, err := u.repo.Get(sandboxID)
	if err != nil {
		return nil, err
	}
	if epoch != 0 && sb.CurrentSessionEpoch() != epoch {
		return nil, fmt.Errorf("%w: session %q ended while the stop waited for the sandbox",
			ErrSandboxStopped, domain.SessionID(sandboxID, epoch))
	}

	switch sb.State() {
	case domain.StateStopped:
		// Idempotent: a second stop of a stopped sandbox is a nil no-op. It is
		// NOT re-preserved — the disk was already preserved (or deliberately
		// discarded) by the stop that produced this state.
		return sb, nil
	case domain.StateReady:
		return u.stopReady(ctx, sb)
	case domain.StateBooting:
		return u.stopBooting(ctx, sb)
	case domain.StateStopping:
		return nil, fmt.Errorf("%w: sandbox %q is stopping", ErrSandboxStopping, sandboxID)
	case domain.StateSnapshotting:
		return nil, fmt.Errorf("%w: sandbox %q is snapshotting", ErrSandboxSnapshotting, sandboxID)
	case domain.StateFailed:
		return u.stopFailed(ctx, sb)
	default:
		// Pending and Failed: there is nothing legal to do. Failed is terminal,
		// and a Pending aggregate has no side effect to unwind.
		return nil, fmt.Errorf("%w: cannot stop sandbox %q in state %v", domain.ErrInvalidTransition, sandboxID, sb.State())
	}
}

// stopReady stops a sandbox that served a session: flush it, kill it, unwind the
// network, and PRESERVE its writable rootfs so a resume can boot from it.
//
// The rules, in the order they matter:
//
//  1. Sync is best effort and BOUNDED. A VMM kill is not a guest shutdown: a
//     page-cache write the guest has not flushed is lost when the VMM dies, so the
//     guest is asked to sync first. A failure (or the 5s timeout) is LOGGED and
//     non-fatal: the stop proceeds and preserves anyway. Crash consistency is why
//     that is safe to choose — the disk is an ext4 filesystem, so a VMM killed
//     after the flush started replays its journal on the next boot and recovers
//     every committed transaction; only writes still in the guest's page cache at
//     the kill are lost, and those were never durable in the guest either. The
//     alternative — refusing to stop because the guest could not be flushed —
//     would strand a sandbox the operator asked to stop.
//  2. Preserve only after Runtime.Stop returned nil. A rename while the VMM holds
//     the disk snapshots a filesystem that is still being written.
//  3. A failed Runtime.Stop preserves NOTHING and discards NOTHING: the VMM may
//     still be writing the disk, so the file is left for the startup sweep and the
//     error names the surviving process (ErrProcessSurvived).
//  4. A Detach or a Preserve that FAILED after the VM is dead leaves the disk
//     preserved (or preserved-where-it-is) and the sandbox Failed: the VMM is
//     gone, so the disk is still the sandbox's state, and a teardown that failed
//     on the network is a reason to retry, not a reason to delete the data.
//  5. Every step after the decision to tear down runs on teardown(ctx): a client
//     that hung up does not cancel work the host must still do.
func (u *StopSandbox) stopReady(ctx context.Context, sb *domain.Sandbox) (*domain.Sandbox, error) {
	sandboxID := sb.ID()
	if err := sb.Advance(domain.StateStopping); err != nil {
		return nil, err
	}
	tctx, cancel := teardown(ctx)
	defer cancel()

	// The machine handle, if one is resident. A ref with no handle is a wiring
	// fault: the aggregate recorded a VM, so saying "stopped and preserved" would
	// be a claim about a disk a missing VMM may still hold.
	machine, mErr := u.machineOf(sb)
	if mErr != nil {
		// Nothing was stopped, so nothing may be preserved or discarded. The netns
		// still goes; the sandbox is Failed.
		u.detach(tctx, sb)
		return u.settleFailed(sb, []error{fmt.Errorf("stop machine for %q: %w", sandboxID, mErr)})
	}

	u.sync(ctx, sandboxID, machine)

	var errs []error
	if machine != nil {
		if err := u.deps.Runtime.Stop(tctx, machine); err != nil {
			// RULE 3: the VMM may still hold the disk. Do not Preserve, do not
			// Discard, do not drop the handle — the process is alive and the
			// sweep must be able to tell.
			u.detach(tctx, sb)
			return u.settleFailed(sb, []error{
				fmt.Errorf("stop machine for %q: %w: %w", sandboxID, err, ErrProcessSurvived),
			})
		}
		// The VMM is dead: the handle can go.
		u.deps.Machines.Drop(machine.Ref())
		sb.SetMachineRef(0)
	}

	// RULE 2: the rename happens only now, with no VMM holding the disk. The
	// network is unwound FIRST so a sandbox whose detach failed is never
	// reported as a clean stop; but the detach's failure does not decide the
	// disk's fate any more (RULE 4).
	if att := sb.Attachment(); att != nil {
		if err := u.deps.Network.Detach(tctx, *att); err != nil {
			errs = append(errs, fmt.Errorf("detach network for %q: %w", sandboxID, err))
		} else {
			u.clearAttachment(sb)
		}
	}

	if _, err := u.deps.Artifacts.Preserve(tctx, sandboxID); err != nil {
		errs = append(errs, fmt.Errorf("preserve writable for %q: %w", sandboxID, err))
		sb.SetWritablePreserved(false)
		return u.settleFailed(sb, errs)
	}
	sb.SetWritablePreserved(true)
	if len(errs) > 0 {
		return u.settleFailed(sb, errs)
	}
	// STOP CLEARS THE SNAPSHOT REFERENCE. A plain stop changes the disk a
	// previous snapshot captured — the sandbox ran, wrote, and is preserved
	// again — so currentSnapshotId would name a snapshot whose content is no
	// longer this sandbox's disk. A client is never told that. The explicit
	// snapshot itself is untouched: it is immutable and still restorable.
	//
	// It is part of the SAME update as the transition (SettleStop with an empty
	// snapshot id, a zero capture time and no reason), so the aggregate is
	// consistent the moment it is observable as Stopped. It runs AFTER the
	// preserve, because until the disk is preserved the reference is still the
	// only description of it.
	if err := sb.SettleStop("", time.Time{}, "", true); err != nil {
		return sb, err
	}
	return sb, nil
}

// stopBooting stops a sandbox that never reached Ready.
//
// No sync: the guest has no agent to flush, and a half-booted filesystem has
// nothing consistent to keep. So the writable is DISCARDED — not preserved — and
// the sandbox is a terminal Stopped with WritablePreserved false, which is exactly
// what a resume refuses with ErrSandboxNotResumable.
func (u *StopSandbox) stopBooting(ctx context.Context, sb *domain.Sandbox) (*domain.Sandbox, error) {
	sandboxID := sb.ID()
	if err := sb.Advance(domain.StateStopping); err != nil {
		return nil, err
	}
	tctx, cancel := teardown(ctx)
	defer cancel()

	var errs []error
	machine, mErr := u.machineOf(sb)
	switch {
	case mErr != nil:
		errs = append(errs, fmt.Errorf("stop machine for %q: %w", sandboxID, mErr))
	case machine != nil:
		if err := u.deps.Runtime.Stop(tctx, machine); err != nil {
			// Same rule as the Ready path: a live VMM's disk is not touched, and
			// the handle stays so the process is not forgotten.
			u.detach(tctx, sb)
			return u.settleFailed(sb, []error{
				fmt.Errorf("stop machine for %q: %w: %w", sandboxID, err, ErrProcessSurvived),
			})
		}
		u.deps.Machines.Drop(machine.Ref())
		sb.SetMachineRef(0)
	}

	if att := sb.Attachment(); att != nil {
		if err := u.deps.Network.Detach(tctx, *att); err != nil {
			errs = append(errs, fmt.Errorf("detach network for %q: %w", sandboxID, err))
		} else {
			u.clearAttachment(sb)
		}
	}
	// The per-sandbox writable is removed on the non-resumable path: nothing
	// consistent exists to keep, and leaving it behind would be a disk no operation
	// will ever address again (the sweep would collect it on the next start).
	if err := u.deps.Artifacts.Discard(tctx, sandboxID); err != nil {
		errs = append(errs, fmt.Errorf("discard writable for %q: %w", sandboxID, err))
	}
	sb.SetWritablePreserved(false)

	if len(errs) > 0 {
		return u.settleFailed(sb, errs)
	}
	if err := sb.Advance(domain.StateStopped); err != nil {
		return sb, err
	}
	return sb, nil
}

// stopFailed is a CLEANUP RETRY on a sandbox whose teardown did not finish.
//
// Failed is terminal for RESUME: the domain has no edge out of it, so a resumed
// boot would start from a disk nobody vouches for. It is NOT terminal for cleanup,
// and treating it that way is what bricks a sandbox after one transient detach
// error: the netns and TAP stay allocated, the preserved disk is swept at the next
// restart with nothing able to address it, and a surviving VMM — the ErrProcessSurvived
// case, whose handle was deliberately kept — can never be stopped in-process.
//
// So every step here is IDEMPOTENT and only the ones that can still apply run:
//
//   - a resident machine handle is stopped; the handle is dropped only on success;
//   - a remaining attachment is detached; it is cleared only on success;
//   - the writable is preserved if it is not already, and NEVER discarded: a
//     Failed sandbox may hold the only copy of its data, and "clean up the VMM"
//     is not "throw the disk away".
//
// The state is deliberately NOT advanced: the sandbox stays Failed, because
// cleanup repairs the host, it does not make the disk bootable, and resume must
// keep answering the terminal 409. A step that fails again returns the joined
// state-typed error — never a refusal — so the caller can retry, which is the
// whole point of the route on this state.
func (u *StopSandbox) stopFailed(ctx context.Context, sb *domain.Sandbox) (*domain.Sandbox, error) {
	sandboxID := sb.ID()
	tctx, cancel := teardown(ctx)
	defer cancel()

	var errs []error

	machine, mErr := u.machineOf(sb)
	if mErr != nil {
		// A ref with no handle: the process was already reaped, but the aggregate
		// still names it. The network can still go; the ref is left as the record
		// of what the sweep must check.
		errs = append(errs, fmt.Errorf("stop machine for %q: %w", sandboxID, mErr))
	} else if machine != nil {
		if err := u.deps.Runtime.Stop(tctx, machine); err != nil {
			errs = append(errs, fmt.Errorf("stop machine for %q: %w: %w", sandboxID, err, ErrProcessSurvived))
		} else {
			u.deps.Machines.Drop(machine.Ref())
			sb.SetMachineRef(0)
		}
	}

	if att := sb.Attachment(); att != nil {
		if err := u.deps.Network.Detach(tctx, *att); err != nil {
			errs = append(errs, fmt.Errorf("detach network for %q: %w", sandboxID, err))
		} else {
			u.clearAttachment(sb)
		}
	}

	if !sb.WritablePreserved() {
		if _, err := u.deps.Artifacts.Preserve(tctx, sandboxID); err != nil {
			errs = append(errs, fmt.Errorf("preserve writable for %q: %w", sandboxID, err))
			sb.SetWritablePreserved(false)
		} else {
			sb.SetWritablePreserved(true)
		}
	}

	if len(errs) > 0 {
		return sb, errors.Join(errs...)
	}
	return sb, nil
}

// machineOf resolves the aggregate's recorded ref to its resident handle.
//
// (nil, nil) means the sandbox never booted — the Booting-with-no-machine case,
// where there is nothing to stop and the detach still must run. A non-nil error
// means a ref was recorded but its handle is gone, which is a wiring fault: the
// caller must not claim the disk is free.
func (u *StopSandbox) machineOf(sb *domain.Sandbox) (machine ports.Machine, err error) {
	ref := sb.MachineRef()
	if ref == 0 {
		return nil, nil
	}
	return u.deps.Machines.Get(ref)
}

// sync asks the guest to flush, bounded, and LOGS a failure without failing the
// stop. A nil machine (nothing booted) is skipped: there is no agent to ask.
func (u *StopSandbox) sync(ctx context.Context, sandboxID string, machine ports.Machine) {
	if machine == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	if err := u.deps.Agent.Sync(sctx, machine); err != nil {
		if u.deps.Logf != nil {
			u.deps.Logf("stop %q: the guest did not flush before the kill (%v); the writable "+
				"is preserved anyway and the filesystem's journal replays on the next boot, "+
				"so writes still in the guest's page cache at the kill are lost", sandboxID, err)
		}
	}
}

// detach unwinds the network, ignoring the error: the caller is already on a
// failure path and the detach's own error would be a second reason for the same
// outcome.
//
// The attachment is cleared only when the Detach SUCCEEDED: a failed detach
// leaves the netns and TAP in place, and a retried stop must be able to name
// them again.
func (u *StopSandbox) detach(ctx context.Context, sb *domain.Sandbox) {
	if att := sb.Attachment(); att != nil {
		if err := u.deps.Network.Detach(ctx, *att); err == nil {
			u.clearAttachment(sb)
		}
	}
}

// clearAttachment forgets the namespace and TAP a successful detach destroyed.
//
// It is a domain call, not a no-op: the stored value names a netns and a TAP that
// no longer exist, and a reader — or a later Detach — that received them would act
// on a dead namespace. The address stays (domain.Sandbox.ClearNetwork), because a
// stopped, resumable sandbox still has one and the CLI's `stop -json` record
// renders from it.
//
// A FAILED detach leaves the value alone: the namespace may still be there, and a
// retried stop must be able to name it again.
func (u *StopSandbox) clearAttachment(sb *domain.Sandbox) { sb.ClearNetwork() }

// settleFailed marks the sandbox Failed and joins every reason. Failed is legal
// from Stopping, and it is the honest answer: the teardown did not complete, so
// the sandbox is not one to resume — but it IS one to clean up, which is why the
// error carries ErrSandboxFailed and a later stop retries the teardown.
func (u *StopSandbox) settleFailed(sb *domain.Sandbox, errs []error) (*domain.Sandbox, error) {
	errs = append(errs, fmt.Errorf("%w: %q will be cleaned up by stopping it again", ErrSandboxFailed, sb.ID()))
	if err := sb.Advance(domain.StateFailed); err != nil {
		errs = append(errs, err)
	}
	return sb, errors.Join(errs...)
}
