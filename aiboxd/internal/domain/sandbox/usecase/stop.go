package usecase

import (
	"context"
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/domain/sandbox/store"
)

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
	deps ports.Deps
	repo *store.Repo
}

// NewStopSandbox wires the use case against deps and repo.
//
// It panics when deps.Validate() fails. An invalid Deps is a programmer error
// at composition-root wiring time, not a runtime condition a caller can act on,
// so it is reported at startup rather than on the first command.
func NewStopSandbox(deps ports.Deps, repo *store.Repo) *StopSandbox {
	if err := deps.Validate(); err != nil {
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
// The id is parsed STRICTLY by ParseSessionID. An id it refuses names no
// sandbox, so it is the same ErrSandboxNotFound a never-created name is — the
// handler answers the named 404 either way.
//
// An id that parses but names an epoch the sandbox has already left is the RESUME
// SIGNAL (ErrSandboxStopped, 410): the session ended, and stopping the sandbox
// serving the CURRENT epoch because a client held a stale id would kill a running
// sandbox nobody asked to stop. The epoch is not touched and no lock is taken —
// the check reads the aggregate only.
func (u *StopSandbox) StopSession(ctx context.Context, sessionID string) (*model.Sandbox, error) {
	sandboxID, epoch, ok := model.ParseSessionID(sessionID)
	if !ok {
		return nil, fmt.Errorf("%w: %q is not a session id", model.ErrSandboxNotFound, sessionID)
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
func (u *StopSandbox) stop(ctx context.Context, sandboxID string, epoch int) (*model.Sandbox, error) {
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
			ErrSandboxStopped, model.SessionID(sandboxID, epoch))
	}

	switch sb.State() {
	case model.StateStopped:
		// Idempotent: a second stop of a stopped sandbox is a nil no-op. It is
		// NOT re-preserved — the disk was already preserved (or deliberately
		// discarded) by the stop that produced this state.
		return sb, nil
	case model.StateReady:
		return u.stopReady(ctx, sb)
	case model.StateBooting:
		return u.stopBooting(ctx, sb)
	case model.StateStopping:
		return nil, fmt.Errorf("%w: sandbox %q is stopping", ErrSandboxStopping, sandboxID)
	case model.StateSnapshotting:
		return nil, fmt.Errorf("%w: sandbox %q is snapshotting", ErrSandboxSnapshotting, sandboxID)
	case model.StateFailed:
		return u.stopFailed(ctx, sb)
	default:
		// Pending only. Failed is handled above as a CLEANUP RETRY (stopFailed),
		// not a terminal refusal; a Pending aggregate never booted, so it has no
		// side effect to unwind.
		return nil, fmt.Errorf("%w: cannot stop sandbox %q in state %v", model.ErrInvalidTransition, sandboxID, sb.State())
	}
}

// settleFailed marks the sandbox Failed and joins every reason. The rule lives in
// usecase/errors.go.
func (u *StopSandbox) settleFailed(sb *model.Sandbox, errs []error) (*model.Sandbox, error) {
	return SettleFailed(sb, errs)
}
