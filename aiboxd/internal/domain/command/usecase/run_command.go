package usecase

import (
	"context"
	"errors"

	"aiboxd/internal/domain/command/ports"
	"aiboxd/internal/domain/sandbox"
)

// RunCommand starts one command in an already-ready sandbox and returns its
// live output stream.
//
// It does not wait for the command and it does not read the output: the returned
// ExecStream is the caller's to drain, and the exit code is Wait's. That is what
// makes the same use case serve both wire forms — the waiting handler drains it
// to a final NDJSON line, the detached one answers the metadata line and keeps
// the stream for the logs replay.
//
// The readiness guard is the shared resolveMachine, as for ExecProcess: it maps
// the sandbox's state to the refusal the HTTP layer renders (a STOPPED one to
// sandbox.ErrSandboxStopped, the resume signal the client acts on), so the adapter
// never has to parse a domain message.
type RunCommand struct {
	deps ports.Deps
	repo sandbox.SandboxRepository
}

// NewRunCommand wires the use case against deps and repo.
//
// It panics when deps.Validate() fails, for the same reason as every other use
// case constructor: an invalid Deps is a wiring-time programmer error, not a
// runtime condition a caller can act on.
func NewRunCommand(deps ports.Deps, repo sandbox.SandboxRepository) *RunCommand {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &RunCommand{deps: deps, repo: repo}
}

// RunCommand starts cmd in sandboxID's guest and returns its stream.
func (u *RunCommand) RunCommand(ctx context.Context, sandboxID string, cmd ports.Command) (ports.ExecStream, error) {
	machine, ref, sb, err := resolveMachine(u.deps, u.repo, sandboxID)
	if err != nil {
		return nil, err
	}
	cmd.Env = sandbox.MergeEnv(sb.Env(), cmd.Env)
	// Resolved where the container's identity is known, not in the adapter: the
	// guest never sees the image, so the id must arrive resolved. A ref with no
	// recorded identity leaves cmd at 0:0, which is how the process always ran.
	if ids, ok := u.deps.Machines.User(ref); ok {
		cmd.UID, cmd.GID = ids.UID, ids.GID
	}
	st, err := u.deps.Stream.Start(ctx, machine, cmd)
	if err != nil {
		// The guest vanished under the command, as in ExecProcess: answer with
		// the state the sandbox moved to rather than the transport failure.
		if stateErr := StateAfterFailure(u.repo, sandboxID); stateErr != nil {
			return nil, errors.Join(stateErr, err)
		}
		return nil, err
	}
	return st, nil
}
