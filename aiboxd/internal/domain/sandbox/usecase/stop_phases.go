package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aiboxd/internal/domain/sandbox/model"
)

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
//     the kill are lost, and those were never durable in the guest either.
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
func (u *StopSandbox) stopReady(ctx context.Context, sb *model.Sandbox) (*model.Sandbox, error) {
	sandboxID := sb.ID()
	if err := sb.Advance(model.StateStopping); err != nil {
		return nil, err
	}
	tctx, cancel := teardown(ctx)
	defer cancel()

	// tearDown flushes, stops the VMM and detaches the network.
	errs, fatal := u.TearDown(tctx, sb)
	if fatal != nil {
		return u.settleFailed(sb, []error{fatal})
	}

	if _, err := u.deps.Artifacts.Preserve(tctx, sandboxID); err != nil {
		errs = append(errs, fmt.Errorf("preserve writable for %q: %w", sandboxID, err))
		_ = sb.SetWritablePreserved(false)
		return u.settleFailed(sb, errs)
	}
	_ = sb.SetWritablePreserved(true)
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
		return u.settleFailed(sb, []error{err})
	}
	return sb, nil
}

// stopBooting stops a sandbox that never reached Ready.
//
// No sync: the guest has no agent to flush, and a half-booted filesystem has
// nothing consistent to keep. So the writable is DISCARDED — not preserved — and
// the sandbox is a terminal Stopped with WritablePreserved false, which is exactly
// what a resume refuses with ErrSandboxNotResumable.
func (u *StopSandbox) stopBooting(ctx context.Context, sb *model.Sandbox) (*model.Sandbox, error) {
	sandboxID := sb.ID()
	if err := sb.Advance(model.StateStopping); err != nil {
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
		_ = sb.ForgetMachine()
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
	_ = sb.SetWritablePreserved(false)

	if len(errs) > 0 {
		return u.settleFailed(sb, errs)
	}
	if err := sb.Advance(model.StateStopped); err != nil {
		return sb, err
	}
	return sb, nil
}

// stopFailed is a CLEANUP RETRY on a sandbox whose teardown did not finish.
//
// Failed is terminal for RESUME: the aggregate has no edge out of it, so a resumed
// boot would start from a disk nobody vouches for. It is NOT terminal for cleanup,
// and treating it that way is what bricks a sandbox after one transient detach
// error: the netns and TAP stay allocated, the preserved disk is swept at the next
// restart with nothing able to address it, and a surviving VMM — the
// ErrProcessSurvived case, whose handle was deliberately kept — can never be
// stopped in-process.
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
// state-typed error — never a refusal — so the caller can retry.
func (u *StopSandbox) stopFailed(ctx context.Context, sb *model.Sandbox) (*model.Sandbox, error) {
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
			_ = sb.ForgetMachine()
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
			_ = sb.SetWritablePreserved(false)
		} else {
			_ = sb.SetWritablePreserved(true)
		}
	}

	if len(errs) > 0 {
		return sb, errors.Join(errs...)
	}
	return sb, nil
}
