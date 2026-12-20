package usecase

import (
	"context"
	"fmt"

	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
	"aiboxd/internal/contexts/sandbox/store"
	"aiboxd/internal/shared/kernel"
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
	GIDPolicy kernel.UserGroupPolicy
}

// ResumeResult is what a resume produced.
//
// Sandbox is always the aggregate that was addressed, ready or not. Resumed
// reports whether THIS call did the work: false means the sandbox was already
// Ready and was returned untouched, which is what makes resume safe to call on a
// running sandbox (the SDK's withResume does exactly that).
type ResumeResult struct {
	Sandbox *model.Sandbox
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
//   - Pending, Booting: ErrNotReady (the sandbox never ran a session to resume).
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
	deps ports.Deps
	repo *store.Repo
}

// NewResumeSandbox wires the use case against deps and repo.
//
// It panics when deps.Validate() fails, like every other use case constructor:
// an invalid Deps is a wiring error, reported once at composition time rather
// than on the first resume.
func NewResumeSandbox(deps ports.Deps, repo *store.Repo) *ResumeSandbox {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &ResumeSandbox{deps: deps, repo: repo}
}

func (u *ResumeSandbox) ResumeSandbox(ctx context.Context, cmd ResumeCommand) (ResumeResult, error) {
	if cmd.ID == "" {
		return ResumeResult{}, fmt.Errorf("%w: a resume names its sandbox", model.ErrSandboxNotFound)
	}
	// An id the aggregate refuses names nothing that could have been created, so
	// it is the request error the create would have given, taken before the lock.
	if err := model.ValidateSandboxID(cmd.ID); err != nil {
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
	if sb.State() == model.StateReady {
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
func (u *ResumeSandbox) resumable(sb *model.Sandbox) error {
	switch sb.State() {
	case model.StateReady:
		return nil
	case model.StateStopped:
		if !sb.WritablePreserved() {
			return fmt.Errorf("%w: sandbox %q was stopped without preserving its writable rootfs "+
				"(a stop from Booting, or a failed stop, discards it)", ErrSandboxNotResumable, sb.ID())
		}
		return nil
	case model.StateFailed:
		return fmt.Errorf("%w: sandbox %q failed and has no snapshot to resume", ErrSandboxNotResumable, sb.ID())
	case model.StateStopping:
		return fmt.Errorf("%w: sandbox %q is stopping", ErrSandboxStopping, sb.ID())
	case model.StateSnapshotting:
		return fmt.Errorf("%w: sandbox %q is snapshotting", ErrSandboxSnapshotting, sb.ID())
	default:
		return fmt.Errorf("%w: sandbox %q is %v and never ran a session to resume",
			model.ErrNotReady, sb.ID(), sb.State())
	}
}
