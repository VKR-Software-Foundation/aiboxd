package usecase

import (
	"context"
	"fmt"
	"time"

	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
)

// SyncTimeout bounds the guest flush stop runs before killing the VM.
//
// It is short because the flush is a sync(2) inside a healthy guest, not a
// backup: a guest that cannot complete one in five seconds is stuck, and waiting
// longer only delays the stop that is going to kill it anyway. The flush's
// failure is NON-FATAL (see stopReady), so a hung guest costs the stop five
// seconds and nothing else.
//
// It is EXPORTED because it is a contract a caller can observe: a test asserting
// that the flush is bounded, and any client reasoning about how long a stop may
// take before the kill, both need the number rather than a copy of it.
const SyncTimeout = 5 * time.Second

// TearDown is the SHARED teardown prefix: flush the guest, stop the VMM, detach
// the network. It is exported because the snapshot service runs exactly it before
// capturing, and a second copy would be the copy that drifts.
//
// It returns the errors of the steps that failed WITHOUT deciding the disk's fate
// — currently only a failed Detach — and a fatal error for the one that does: a
// failed Runtime.Stop is RULE 3, and the caller must abandon the disk, so it is
// returned as its own error with the process-survived sentinel and the caller
// returns immediately.
//
// Every step runs on tctx, the teardown context: a client that hung up does not
// cancel work the host must still do.
func (u *StopSandbox) TearDown(tctx context.Context, sb *model.Sandbox) ([]error, error) {
	sandboxID := sb.ID()
	machine, mErr := u.machineOf(sb)
	if mErr != nil {
		// Nothing was stopped, so nothing may be preserved or discarded.
		u.detach(tctx, sb)
		return nil, fmt.Errorf("stop machine for %q: %w", sandboxID, mErr)
	}

	u.sync(tctx, sandboxID, machine)

	if machine != nil {
		if err := u.deps.Runtime.Stop(tctx, machine); err != nil {
			// RULE 3: the VMM may still hold the disk. Do not Preserve, do not
			// Discard, do not drop the handle — the process is alive and the
			// sweep must be able to tell.
			u.detach(tctx, sb)
			return nil, fmt.Errorf("stop machine for %q: %w: %w", sandboxID, err, ErrProcessSurvived)
		}
		// The VMM is dead: the handle can go.
		u.deps.Machines.Drop(machine.Ref())
		_ = sb.ForgetMachine()
	}

	var errs []error
	if att := sb.Attachment(); att != nil {
		if err := u.deps.Network.Detach(tctx, *att); err != nil {
			errs = append(errs, fmt.Errorf("detach network for %q: %w", sandboxID, err))
		} else {
			u.clearAttachment(sb)
		}
	}
	return errs, nil
}

// machineOf resolves the aggregate's recorded ref to its resident handle.
//
// (nil, nil) means the sandbox never booted — the Booting-with-no-machine case,
// where there is nothing to stop and the detach still must run. A non-nil error
// means a ref was recorded but its handle is gone, which is a wiring fault: the
// caller must not claim the disk is free.
func (u *StopSandbox) machineOf(sb *model.Sandbox) (machine ports.Machine, err error) {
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
	sctx, cancel := context.WithTimeout(ctx, SyncTimeout)
	defer cancel()
	if err := u.deps.GuestAgent.Sync(sctx, machine); err != nil {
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
func (u *StopSandbox) detach(ctx context.Context, sb *model.Sandbox) {
	if att := sb.Attachment(); att != nil {
		if err := u.deps.Network.Detach(ctx, *att); err == nil {
			u.clearAttachment(sb)
		}
	}
}

// clearAttachment forgets the namespace and TAP a successful detach destroyed.
//
// It is an aggregate call, not a no-op: the stored value names a netns and a TAP
// that no longer exist, and a reader — or a later Detach — that received them
// would act on a dead namespace. The address stays (Sandbox.ClearNetwork),
// because a stopped, resumable sandbox still has one and the CLI's `stop -json`
// record renders from it.
//
// A FAILED detach leaves the value alone: the namespace may still be there, and a
// retried stop must be able to name it again.
//
// The aggregate call refuses a state that has no detach to record, which cannot
// happen on this path: every caller is a teardown in Stopping, Snapshotting,
// Stopped or Failed. The error is ignored DELIBERATELY, because the detach it
// follows already succeeded — the handles are gone on the host either way, and
// failing the stop over stale bookkeeping would report a leak that does not exist.
func (u *StopSandbox) clearAttachment(sb *model.Sandbox) {
	_ = sb.ClearNetwork()
}
