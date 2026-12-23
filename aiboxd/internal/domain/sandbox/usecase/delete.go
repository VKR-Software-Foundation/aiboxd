package usecase

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/domain/sandbox/store"
)

// DeleteSandbox removes a sandbox entirely: the VMM is torn down if one is
// still running, the sandbox's whole artifact directory is PURGED (including a
// preserved disk), and the aggregate is removed from the repository.
//
// It is NOT a state transition. The lifecycle has seven states and Failed is
// the only terminal one; delete removes the aggregate from the catalogue rather
// than adding a Deleted state.
//
// # Why Purge and not Discard
//
// Discard is the CREATE-FAILURE cleanup ONLY. A stopped sandbox's preserved
// snapshot.ext4 lives in the same sandboxes/<id> directory Discard removes, so
// calling Discard on a preserved sandbox would silently delete the disk the
// client asked to delete — which is what Purge is for and why the two verbs are
// distinct.
//
// # Ordering
//
// The disk is purged BEFORE the record is removed. If Purge fails the aggregate
// REMAINS in the repository so the client can retry the delete; removing the
// record first would orphan the disk with nothing able to name it again.
//
// # Locking
//
// The per-sandbox lock is held for the whole operation, so a concurrent resume
// or stop cannot interleave with the teardown and purge. Teardown runs on the
// shared teardown context: a client that hung up does not cancel work the host
// must still do.
type DeleteSandbox struct {
	deps ports.Deps
	repo *store.Repo
	stop *StopSandbox
}

// NewDeleteSandbox wires the delete use case against deps and repo.
//
// It panics when deps.Validate() fails, like every other use case constructor:
// an invalid wiring is a composition-root bug, not a runtime condition.
func NewDeleteSandbox(deps ports.Deps, repo *store.Repo) *DeleteSandbox {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &DeleteSandbox{deps: deps, repo: repo, stop: NewStopSandbox(deps, repo)}
}

// DeleteSandbox tears down, purges and removes the sandbox named sandboxID. It
// returns the aggregate as it stood when removed. An unknown id returns the
// wrapped ErrSandboxNotFound from the repository.
func (u *DeleteSandbox) DeleteSandbox(ctx context.Context, sandboxID string) (*model.Sandbox, error) {
	release, err := u.deps.Locks.Acquire(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	defer release()

	sb, err := u.repo.Get(sandboxID)
	if err != nil {
		return nil, err
	}

	tctx, cancel := teardown(ctx)
	defer cancel()

	if err := u.tearDown(tctx, sb); err != nil {
		return nil, err
	}

	if err := u.deps.Artifacts.Purge(tctx, sandboxID); err != nil {
		return nil, fmt.Errorf("purge artifacts for %q: %w", sandboxID, err)
	}

	// TearDown drops the handle it stopped; any ref still recorded here is a
	// handle no teardown could address, and the aggregate is about to vanish, so
	// the registry must not keep it.
	if ref := sb.MachineRef(); ref != 0 {
		u.deps.Machines.Drop(ref)
		_ = sb.ForgetMachine()
	}

	if err := u.repo.Delete(sandboxID); err != nil {
		return nil, err
	}
	return sb, nil
}

// tearDown runs the shared teardown prefix for a sandbox that may still hold
// host state.
//
// Ready and Booting must be advanced to Stopping first: ForgetMachine and
// ClearNetwork refuse any state that is not settled. Stopping, Snapshotting and
// Failed are already settled — and Failed is deliberately included because a
// Failed sandbox may still hold a surviving VMM or netns, and purging its disk
// underneath a live process would be a data race with the guest.
//
// Pending and Stopped have nothing running: Pending never booted and Stopped was
// torn down by the stop that produced it.
//
// Any teardown failure — fatal (the VMM may still hold the disk) or non-fatal (a
// failed detach left the network in place) — keeps the aggregate for a retry: the
// record is the only way to name the leftover state again.
func (u *DeleteSandbox) tearDown(tctx context.Context, sb *model.Sandbox) error {
	switch sb.State() {
	case model.StateReady, model.StateBooting:
		if err := sb.Advance(model.StateStopping); err != nil {
			return err
		}
	case model.StateStopping, model.StateSnapshotting, model.StateFailed:
		// Already settled; teardown below is idempotent and only stops what is
		// still resident.
	case model.StatePending, model.StateStopped:
		return nil
	}

	errs, fatal := u.stop.TearDown(tctx, sb)
	if fatal != nil {
		return fmt.Errorf("delete %q: %w", sb.ID(), fatal)
	}
	if len(errs) > 0 {
		return fmt.Errorf("delete %q: %w", sb.ID(), errors.Join(errs...))
	}
	return nil
}
