package app

import (
	"context"
	"errors"

	"aiboxd/internal/ports"
)

// ErrSandboxStopped is the refusal for a command (or any other exec-like verb)
// aimed at a sandbox whose guest is gone.
//
// It exists because a stopped sandbox still DESCRIBES itself: GET is 200 with
// session.status stopped, so a client can hold a handle it can no longer use.
// The command route is where that becomes visible, and the HTTP layer renders
// this sentinel as 410 sandbox_stopped.
//
// # 410 is THE signal, not a forbidden status
//
// An earlier rule held that a stopped sandbox must never answer 410, because the
// SDK's withResume retries on it and this backend had nothing to resume — a retry
// loop wearing a clear error. Resume exists now (stop preserves the writable
// rootfs, GET ?resume=true boots a new session epoch from it), so 410
// sandbox_stopped is exactly what tells withResume to resume. The scoping that
// still matters is that snapshot_not_found is emitted only on the snapshot-scoped
// routes withResume does not wrap, never here.
var ErrSandboxStopped = errors.New("sandbox is stopped")

// RunCommand starts one command in an already-ready sandbox and returns its
// live output stream.
//
// It does not wait for the command and it does not read the output: the returned
// ports.ExecStream is the caller's to drain, and the exit code is Wait's. That
// is what makes the same use case serve both wire forms — the waiting handler
// drains it to a final NDJSON line, the detached one answers the metadata line
// and keeps the stream for the logs replay.
//
// The readiness guard is the shared resolveMachine, as for ExecProcess: it maps
// the sandbox's state to the refusal the HTTP layer renders (a STOPPED one to
// ErrSandboxStopped, the resume signal the client acts on), so the adapter never
// has to parse a domain message.
type RunCommand struct {
	deps Deps
	repo *Repo
}

// NewRunCommand wires the use case against deps and repo.
//
// It panics when deps.validate() fails, for the same reason as every other use
// case constructor: an invalid Deps is a wiring-time programmer error, not a
// runtime condition a caller can act on.
func NewRunCommand(deps Deps, repo *Repo) *RunCommand {
	if err := deps.validate(); err != nil {
		panic(err)
	}
	return &RunCommand{deps: deps, repo: repo}
}

func (u *RunCommand) RunCommand(ctx context.Context, sandboxID string, cmd ports.Command) (ports.ExecStream, error) {
	machine, ref, err := resolveMachine(u.deps, u.repo, sandboxID)
	if err != nil {
		return nil, err
	}
	// Resolved where the container's identity is known, not in the adapter: the
	// guest never sees the image, so the id must arrive resolved.
	cmd = u.deps.Machines.withUser(ref, cmd)
	st, err := u.deps.Stream.Start(ctx, machine, cmd)
	if err != nil {
		// The guest vanished under the command, as in ExecProcess: answer with
		// the state the sandbox moved to rather than the transport failure.
		if stateErr := u.stateAfterFailure(sandboxID); stateErr != nil {
			return nil, errors.Join(stateErr, err)
		}
		return nil, err
	}
	return st, nil
}

// stateAfterFailure re-reads the sandbox and returns its state refusal when it
// has left Ready since the command started, or nil when it is still Ready.
func (u *RunCommand) stateAfterFailure(sandboxID string) error {
	sb, err := u.repo.Get(sandboxID)
	if err != nil {
		return err
	}
	return refuseByState(sb, sandboxID)
}
