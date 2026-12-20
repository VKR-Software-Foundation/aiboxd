package usecase

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
)

// boot runs the resumed boot: materialise, reopen the preserved disk, attach a
// fresh network, boot a fresh VM, re-provision the guest, Ready.
//
// The sandbox is ALREADY Booting: NewSession claimed the epoch and made the move
// in the one critical section, so a second resume cannot slip a boot under the
// same epoch. boot therefore starts at the first host step, not at the transition.
//
// On failure it compensates in reverse and leaves the sandbox RETRYABLE: the
// preserved snapshot is kept (only the writable clone is removed), and because the
// compensation was clean the aggregate returns to Stopped through Stopping — the
// only legal edge. If the compensation itself failed, the sandbox is Failed
// instead. The epoch is deliberately not rolled back: a session id, once
// handed out, is never reused, so a retry claims the next one.
func (u *ResumeSandbox) boot(ctx context.Context, sb *model.Sandbox, cmd ResumeCommand) error {
	sandboxID := sb.ID()
	if sb.State() != model.StateBooting {
		return fmt.Errorf("%w: resume boot on sandbox %q in state %v, want Booting",
			model.ErrInvalidTransition, sandboxID, sb.State())
	}

	art, err := u.deps.Artifacts.Materialize(ctx, sb.Image())
	if err != nil {
		// Nothing was minted, so there is no clone to remove. The preserved disk
		// is untouched, so the sandbox is retryable.
		return u.revert(ctx, sb, fmt.Errorf("materialize %v: %w", sb.Image(), err))
	}

	art, err = u.deps.Artifacts.Reopen(ctx, art, sandboxID)
	if err != nil {
		// Reopen failed: no clone exists, so DiscardWritable is a no-op and the
		// preserved disk is untouched.
		return u.revert(ctx, sb, fmt.Errorf("reopen writable for %q: %w", sandboxID, err))
	}

	att, err := u.deps.Network.Attach(ctx, sandboxID)
	if err != nil {
		return u.FailBoot(ctx, sb, nil, nil, fmt.Errorf("attach network for %q: %w", sandboxID, err))
	}
	if err := sb.Attach(att); err != nil {
		return u.FailBoot(ctx, sb, &att, nil, err)
	}

	p := &guestProvisioner{
		deps:      u.deps,
		sandboxID: sandboxID,
		art:       art,
		gid:       cmd.GIDPolicy,
		dns:       cmd.DNS,
		// Resume, not Provision: the guest is fresh and must run the same
		// creation sequence against an empty sandbox and container map.
		provision: u.deps.GuestAgent.Resume,
		diagnose:  runtimeDiagnose(u.deps),
	}
	// runBooted STORES the post-boot attachment itself (provision.go, its Egress
	// step checks the aggregate's refusal). A second store here would be a write
	// that cannot succeed unless the first already did — and its error,
	// discarded, would be the one place a refused attachment could still slip past.
	att, machine, err := p.runBooted(ctx, sb, att)
	if err != nil {
		var mp *model.Attachment
		if att.NetworkID() != "" {
			mp = &att
		}
		return u.FailBoot(ctx, sb, mp, machine, err)
	}

	// ONE CRITICAL SECTION: Ready AND the bookkeeping a parked stop left —
	// writablePreserved, currentSnapshotId, snapshottedAt and stopReason. Applied
	// in separate calls, a concurrent GET or list rendered a running sandbox still
	// naming the snapshot it no longer carries, with a stop reason describing a
	// stop that is over.
	//
	// The disk has diverged from whatever snapshot it was captured as — the boot
	// re-provisioned the guest — so "running, no snapshot" is what a client must
	// see. The snapshot RECORD is untouched: it is immutable and still restorable.
	if err := sb.SettleResume(); err != nil {
		return u.FailBoot(ctx, sb, &att, machine, err)
	}
	return nil
}

// revert undoes a failure that happened BEFORE the VM was booted and BEFORE the
// network was attached: there is only the writable clone to remove (which may not
// exist). Its cleanup error is tracked SEPARATELY from the cause, because the
// cause is the resume's outcome and the cleanup decides whether the sandbox is
// retryable. It runs on teardown(ctx), so a client that hung up does not turn the
// clone's removal into a cancelled call.
func (u *ResumeSandbox) revert(ctx context.Context, sb *model.Sandbox, cause error) error {
	var cleanup []error
	tctx, cancel := teardown(ctx)
	defer cancel()
	if err := u.deps.Artifacts.DiscardWritable(tctx, sb.ID()); err != nil {
		cleanup = append(cleanup, fmt.Errorf("discard writable for %q: %w", sb.ID(), err))
	}
	return u.settle(sb, cause, cleanup)
}

// failBoot compensates a failure AFTER some of the boot happened: stop the VM if
// one was booted, detach the network if one was attached, remove the writable
// clone. The preserved snapshot is NEVER discarded — that is the difference
// between a retryable resume and one that lost the sandbox.
//
// Every step is attempted even after an earlier one failed (a failing Stop must
// not skip the detach), and ONLY the cleanup's own errors go into the returned
// cleanup slice: the cause stays distinguishable so the caller is told both what
// went wrong and what could not be undone.
func (u *ResumeSandbox) FailBoot(ctx context.Context, sb *model.Sandbox, att *model.Attachment, machine ports.Machine, cause error) error {
	var cleanup []error
	tctx, cancel := teardown(ctx)
	defer cancel()

	machineAlive := false
	if machine != nil {
		if err := u.deps.Runtime.Stop(tctx, machine); err != nil {
			// A VMM that would not stop keeps its handle: it is the only thing
			// that can stop it, and the clone it may still be writing stays on
			// disk for the same reason.
			machineAlive = true
			cleanup = append(cleanup, fmt.Errorf("compensate stop: %w: %w", err, ErrProcessSurvived))
		} else {
			u.deps.Machines.Drop(machine.Ref())
			_ = sb.ForgetMachine()
		}
	}
	if att != nil {
		if err := u.deps.Network.Detach(tctx, *att); err != nil {
			cleanup = append(cleanup, fmt.Errorf("compensate detach: %w", err))
		}
	}
	// Only the writable CLONE is removed. Discard (the whole directory,
	// snapshot included) must never run here: the preserved disk is what the
	// next attempt resumes from. And it is not removed while the VMM may still
	// be writing it.
	if !machineAlive {
		if err := u.deps.Artifacts.DiscardWritable(tctx, sb.ID()); err != nil {
			cleanup = append(cleanup, fmt.Errorf("discard writable for %q: %w", sb.ID(), err))
		}
	}
	return u.settle(sb, cause, cleanup)
}

// settle decides where a FAILED resume leaves the sandbox: a CLEAN compensation
// returns it to Stopped — retryable, with the preserved snapshot intact and the
// epoch already consumed — while a compensation that could not finish leaves it
// Failed, because a sandbox whose VM or netns may still be live is not one to
// hand back as Stopped.
//
// cause and cleanup are SEPARATE: the cause is the resume's failure and is always
// returned; the cleanup slice is what decides the state and is joined after it, so
// the caller sees both. Nothing here touches WritablePreserved or the epoch: the
// snapshot is still on disk (only the clone was removed) and a session id, once
// handed out, is never reused.
//
// Booting is NOT adjacent to Stopped. The table allows Booting → {Ready,
// Stopping, Failed}, so the clean path steps through Stopping (the same edge the
// stop use case takes); an edge that refuses anyway is an aggregate bug, and it is
// reported by falling back to Failed rather than by claiming a state the aggregate
// never reached.
func (u *ResumeSandbox) settle(sb *model.Sandbox, cause error, cleanup []error) error {
	if len(cleanup) > 0 {
		if err := sb.Advance(model.StateFailed); err != nil {
			cleanup = append(cleanup, fmt.Errorf("mark failed: %w", err))
		}
		return errors.Join(cause, errors.Join(cleanup...))
	}

	for _, to := range []model.State{model.StateStopping, model.StateStopped} {
		if err := sb.Advance(to); err != nil {
			// Unreachable by the table; if it ever happens, the honest answer is
			// Failed, and the refusal is part of the error rather than silenced.
			if fErr := sb.Advance(model.StateFailed); fErr != nil {
				return errors.Join(cause, fmt.Errorf("return %q to %v: %w", sb.ID(), to, err), fErr)
			}
			return errors.Join(cause, fmt.Errorf("return %q to %v: %w", sb.ID(), to, err))
		}
	}
	return cause
}
