package app

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// ResumeCommand is a request to bring one stopped sandbox back.
//
// It carries the same operator settings a Create does, for the same reason: a
// resume boots a FRESH VM whose guest starts with no hostname, no resolvers and
// no container identity, so the values that describe the sandbox have to be
// re-sent. They ride the command rather than the aggregate because they are
// operator decisions, not properties of the sandbox.
type ResumeCommand struct {
	// ID names the sandbox to resume.
	ID string
	// DNS is the resolver list the fresh guest is given; empty is refused with
	// ErrNoResolver, exactly as for create.
	DNS []string
	// GIDPolicy decides the gid for an image whose User names only a uid, and
	// is re-applied to the image config the materialised artifact reports.
	GIDPolicy domain.UserGroupPolicy
}

// ResumeResult is what a resume produced.
//
// Sandbox is always the aggregate that was addressed, ready or not. Resumed
// reports whether THIS call did the work: false means the sandbox was already
// Ready and was returned untouched, which is what makes resume safe to call on a
// running sandbox (the SDK's withResume does exactly that).
type ResumeResult struct {
	Sandbox *domain.Sandbox
	Resumed bool
}

// ResumeSandbox boots a stopped sandbox from its preserved writable rootfs.
//
// It is FILESYSTEM-ONLY: the preserved disk is the sandbox's state, and a resume
// boots a new VM from a reflinked copy of it, re-runs the guest provisioning
// sequence against the empty new guest, and advances the session epoch. Nothing
// of the previous VM's memory survives, which is why the guest is re-provisioned
// rather than restored.
//
// The rules the state table encodes:
//
//   - Ready: a no-op returning the aggregate with Resumed false. A client that
//     thinks it needs a resume is already served.
//   - Stopped with a preserved writable: the resume runs.
//   - Stopped WITHOUT a preserved writable, or any Failed: ErrSandboxNotResumable.
//     A non-resumable stop discarded the disk, and a Failed sandbox has nothing
//     consistent to boot.
//   - Pending, Booting: domain.ErrNotReady (the sandbox never ran a session to
//     resume).
//   - Stopping, Snapshotting: the two transient sentinels, because an operation
//     is already under way.
//
// Every refusal is BEFORE any side effect: the epoch is claimed only once the
// sandbox is resumable, so a refused resume consumes no session id and touches no
// disk.
//
// The whole operation runs under the per-sandbox lock, so a stop cannot tear the
// sandbox down by the same name while it is being brought back.
type ResumeSandbox struct {
	deps Deps
	repo *Repo
}

// NewResumeSandbox wires the use case against deps and repo.
//
// It panics when deps.validate() fails, like every other use case constructor:
// an invalid Deps is a wiring error, reported once at composition time rather
// than on the first resume.
func NewResumeSandbox(deps Deps, repo *Repo) *ResumeSandbox {
	if err := deps.validate(); err != nil {
		panic(err)
	}
	return &ResumeSandbox{deps: deps, repo: repo}
}

func (u *ResumeSandbox) ResumeSandbox(ctx context.Context, cmd ResumeCommand) (ResumeResult, error) {
	if cmd.ID == "" {
		return ResumeResult{}, fmt.Errorf("%w: a resume names its sandbox", domain.ErrSandboxNotFound)
	}
	// An id the domain refuses names nothing that could have been created, so it
	// is the request error the create would have given, taken before the lock.
	if err := domain.ValidateSandboxID(cmd.ID); err != nil {
		return ResumeResult{}, err
	}

	release, err := u.deps.Locks.Acquire(ctx, cmd.ID)
	if err != nil {
		return ResumeResult{}, err
	}
	defer release()

	// RE-READ under the lock: the state that decided resumability may have moved
	// while this waited behind a stop or another resume.
	sb, err := u.repo.Get(cmd.ID)
	if err != nil {
		return ResumeResult{}, err
	}
	if err := u.resumable(sb); err != nil {
		return ResumeResult{}, err
	}
	if sb.State() == domain.StateReady {
		// A no-op, not an error: the caller's intent — "I want a running
		// sandbox with this id" — is already true.
		return ResumeResult{Sandbox: sb}, nil
	}
	// The resolver requirement is the create path's, checked here as well: a
	// fresh netns with no resolver is a sandbox that looks Ready and fails every
	// name lookup. It is checked BEFORE the epoch is claimed.
	if err := requireResolver(cmd.DNS); err != nil {
		return ResumeResult{}, err
	}

	// The epoch moves BEFORE the VM starts, so an id handed out for a boot is
	// never handed out a second time.
	if err := sb.NewSession(); err != nil {
		return ResumeResult{}, err
	}
	if err := u.boot(ctx, sb, cmd); err != nil {
		return ResumeResult{}, err
	}
	return ResumeResult{Sandbox: sb, Resumed: true}, nil
}

// resumable applies the state table and returns the refusal, or nil when the
// resume may proceed (including the Ready no-op).
func (u *ResumeSandbox) resumable(sb *domain.Sandbox) error {
	switch sb.State() {
	case domain.StateReady:
		return nil
	case domain.StateStopped:
		if !sb.WritablePreserved() {
			return fmt.Errorf("%w: sandbox %q was stopped without preserving its writable rootfs "+
				"(a stop from Booting, or a failed stop, discards it)", ErrSandboxNotResumable, sb.ID())
		}
		return nil
	case domain.StateFailed:
		return fmt.Errorf("%w: sandbox %q failed and has no snapshot to resume", ErrSandboxNotResumable, sb.ID())
	case domain.StateStopping:
		return fmt.Errorf("%w: sandbox %q is stopping", ErrSandboxStopping, sb.ID())
	case domain.StateSnapshotting:
		return fmt.Errorf("%w: sandbox %q is snapshotting", ErrSandboxSnapshotting, sb.ID())
	default:
		return fmt.Errorf("%w: sandbox %q is %v and never ran a session to resume",
			domain.ErrNotReady, sb.ID(), sb.State())
	}
}

// boot runs the resumed boot: Booting, materialise, reopen the preserved disk,
// attach a fresh network, boot a fresh VM, re-provision the guest, Ready.
//
// On failure it compensates in reverse and leaves the sandbox RETRYABLE: the
// preserved snapshot is kept (only the writable clone is removed), and because the
// compensation was clean the aggregate returns to Stopped through Stopping — the
// only legal edge, see settle. If the compensation itself failed, the sandbox is
// Failed instead. The epoch is deliberately not rolled back: a session id, once
// handed out, is never reused, so a retry claims the next one.
func (u *ResumeSandbox) boot(ctx context.Context, sb *domain.Sandbox, cmd ResumeCommand) error {
	sandboxID := sb.ID()
	if err := sb.Advance(domain.StateBooting); err != nil {
		return err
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
		return u.failBoot(ctx, sb, nil, nil, fmt.Errorf("attach network for %q: %w", sandboxID, err))
	}
	if err := sb.Attach(att); err != nil {
		return u.failBoot(ctx, sb, &att, nil, err)
	}

	p := &guestProvisioner{
		deps:      u.deps,
		sandboxID: sandboxID,
		art:       art,
		gid:       cmd.GIDPolicy,
		dns:       cmd.DNS,
		// Resume, not Provision: the guest is fresh and must run the same
		// creation sequence against an empty sandbox and container map.
		provision: u.deps.Agent.Resume,
		diagnose:  runtimeDiagnose(u.deps),
	}
	att, machine, err := p.runBooted(ctx, sb, att)
	if att.NetworkID != "" {
		// The attachment Egress returned carries the host veth and is what
		// Detach must receive.
		_ = sb.Attach(att)
	}
	if err != nil {
		var mp *domain.Attachment
		if att.NetworkID != "" {
			mp = &att
		}
		return u.failBoot(ctx, sb, mp, machine, err)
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
		return u.failBoot(ctx, sb, &att, machine, err)
	}
	return nil
}

// revert undoes a failure that happened BEFORE the VM was booted and BEFORE the
// network was attached: there is only the writable clone to remove (which may not
// exist). Its cleanup error is tracked SEPARATELY from the cause, because the
// cause is the resume's outcome and the cleanup decides whether the sandbox is
// retryable (see settle). It runs on teardown(ctx), so a client that hung up
// does not turn the clone's removal into a cancelled call.
func (u *ResumeSandbox) revert(ctx context.Context, sb *domain.Sandbox, cause error) error {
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
func (u *ResumeSandbox) failBoot(ctx context.Context, sb *domain.Sandbox, att *domain.Attachment, machine ports.Machine, cause error) error {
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
			sb.SetMachineRef(0)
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

// settle decides where a FAILED resume leaves the sandbox, and is the rule the
// plan specifies: a CLEAN compensation returns it to Stopped — retryable, with the
// preserved snapshot intact and the epoch already consumed — while a compensation
// that could not finish leaves it Failed, because a sandbox whose VM or netns may
// still be live is not one to hand back as Stopped.
//
// cause and cleanup are SEPARATE: the cause is the resume's failure and is always
// returned; the cleanup slice is what decides the state and is joined after it, so
// the caller sees both. Nothing here touches WritablePreserved or the epoch: the
// snapshot is still on disk (only the clone was removed) and a session id, once
// handed out, is never reused.
//
// Booting is NOT adjacent to Stopped. The table allows Booting → {Ready,
// Stopping, Failed}, so the clean path steps through Stopping (the same edge the
// stop use case takes); an edge that refuses anyway is a domain bug, and it is
// reported by falling back to Failed rather than by claiming a state the aggregate
// never reached.
func (u *ResumeSandbox) settle(sb *domain.Sandbox, cause error, cleanup []error) error {
	if len(cleanup) > 0 {
		if err := sb.Advance(domain.StateFailed); err != nil {
			cleanup = append(cleanup, fmt.Errorf("mark failed: %w", err))
		}
		return errors.Join(cause, errors.Join(cleanup...))
	}

	for _, to := range []domain.State{domain.StateStopping, domain.StateStopped} {
		if err := sb.Advance(to); err != nil {
			// Unreachable by the table; if it ever happens, the honest answer is
			// Failed, and the refusal is part of the error rather than silenced.
			if fErr := sb.Advance(domain.StateFailed); fErr != nil {
				return errors.Join(cause, fmt.Errorf("return %q to %v: %w", sb.ID(), to, err), fErr)
			}
			return errors.Join(cause, fmt.Errorf("return %q to %v: %w", sb.ID(), to, err))
		}
	}
	return cause
}
