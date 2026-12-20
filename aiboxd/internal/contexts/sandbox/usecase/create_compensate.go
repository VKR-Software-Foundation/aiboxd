package usecase

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
)

// seed is what the compensation has to undo, in reverse.
type seed struct {
	machine   ports.Machine
	attached  *model.Attachment
	artifacts bool
	// writable is set once ArtifactStore.Writable has minted the sandbox's own
	// disk. A failed create must remove it: it is per sandbox, so Release (per
	// ref) will not, and the artifact cache is deliberately kept.
	writable bool
	// restored is set once SnapshotSource.Restore has created the sandbox's
	// writable from a snapshot. It rides the same Discard as writable — the
	// directory is NEW, so removing it never reaches the snapshot, which lives
	// under its own tree.
	restored bool
}

// fail compensates in reverse order and returns the Failed aggregate with the
// original cause preserved.
//
// Compensation is best effort but never aborted: a failing Stop must not
// prevent the netns from being detached, or a failed create leaks a
// namespace. Each compensation error is joined into the returned error.
//
// It runs on teardown(ctx): a client that hung up still leaves a live VMM, a
// netns and a disk on the host, and inheriting the cancelled request made every
// one of those steps fail instead of run.
//
// The machine handle is dropped ONLY when Stop succeeded. A failed Stop means the
// VMM may still be running and writing its disk: dropping the handle would lose
// the only thing that can stop it, and discarding the disk would unlink a file a
// live process still holds. That case keeps the handle and the disk and reports
// ErrProcessSurvived, so the startup sweep — not this path — collects them.
func (c *CreateSandbox) fail(ctx context.Context, sb *model.Sandbox, s seed, cause error) (*model.Sandbox, error) {
	var errs []error
	errs = append(errs, cause)
	tctx, cancel := teardown(ctx)
	defer cancel()

	machineAlive := false
	if s.machine != nil {
		if err := c.deps.Runtime.Stop(tctx, s.machine); err != nil {
			machineAlive = true
			errs = append(errs, fmt.Errorf("compensate stop: %w: %w", err, ErrProcessSurvived))
		} else {
			c.deps.Machines.Drop(s.machine.Ref())
		}
	}
	if s.attached != nil {
		if err := c.deps.Network.Detach(tctx, *s.attached); err != nil {
			errs = append(errs, fmt.Errorf("compensate detach: %w", err))
		}
	}
	if s.artifacts {
		if err := c.deps.Artifacts.Release(tctx, sb.Image()); err != nil {
			errs = append(errs, fmt.Errorf("compensate release: %w", err))
		}
	}
	// The writable is per sandbox, so Release cannot remove it and a Failed
	// sandbox's clone would leak for the life of the process. It is removed
	// unless the VMM would not stop: that process may still be writing the file,
	// and removing it under a live writer is worse than leaving it for the sweep.
	//
	// A RESTORED disk rides the same Discard: the directory it lives in is the
	// NEW sandbox's, so removing it cannot reach snapshots/<snapshotID> and the
	// snapshot stays restorable for a retry.
	if !machineAlive && s.writable {
		if err := c.deps.Artifacts.Discard(tctx, sb.ID()); err != nil {
			errs = append(errs, fmt.Errorf("compensate discard: %w", err))
		}
	}
	// A RESTORED disk is removed whether or not the restore reported success, for
	// the same reason, and by the same rule as the writable.
	if !machineAlive && s.restored {
		if err := c.deps.Artifacts.DiscardWritable(tctx, sb.ID()); err != nil {
			errs = append(errs, fmt.Errorf("compensate discard restored writable: %w", err))
		}
	}

	// The sandbox may already be Booting, so Failed is the only move that is
	// legal from every non-terminal state.
	if sb.State() != model.StateFailed {
		if err := sb.Advance(model.StateFailed); err != nil {
			errs = append(errs, fmt.Errorf("mark failed: %w", err))
		}
	}
	// A SURVIVING VMM IS RECORDED. Dropping the handle would leave the process
	// reachable only by the restart sweep, and freeing the id would let a retry
	// create reuse the same jail directory — truncating the serial log and the
	// disks of a process still writing them. Storing the Failed aggregate takes
	// the id (so a duplicate create is 409) and gives stop a way to name the
	// survivor (stopFailed). The disk is kept for the same reason: it is live.
	if machineAlive && !c.exists(sb.ID()) {
		c.deps.Sandboxes.Put(sb)
	}
	err := errors.Join(errs...)
	return sb, fmt.Errorf("%w: %w", ErrCompensated, err)
}
