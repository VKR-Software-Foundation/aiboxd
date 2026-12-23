package usecase

import (
	"context"
	"errors"

	"aiboxd/internal/domain/command/ports"
	"aiboxd/internal/domain/sandbox"
)

// ExecProcess runs one command inside an already-ready sandbox.
//
// The readiness guard is the aggregate's, so the rule "only Ready may exec"
// lives in the domain and every caller inherits it rather than re-implementing
// it.
type ExecProcess struct {
	deps ports.Deps
	repo sandbox.SandboxRepository
}

// NewExecProcess wires the use case against deps and repo.
//
// It panics when deps.Validate() fails. An invalid Deps is a programmer error
// at composition-root wiring time, not a runtime condition a caller can act on,
// so it is reported at startup rather than on the first command.
func NewExecProcess(deps ports.Deps, repo sandbox.SandboxRepository) *ExecProcess {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &ExecProcess{deps: deps, repo: repo}
}

// resolveMachine is the shared start path for a verb that reaches into a booted
// guest: re-read the aggregate, refuse it by state, then resolve its handle.
//
// It does NOT take the operation lock. A command is not a verb that changes the
// VM, and concurrent commands in one sandbox are ordinary; serializing them would
// let one long `cat` reject every other command. The cost is a race — a stop can
// drop the handle between the read and Machines.Get — and the answer to it is the
// sandbox's STATE, read again here, not the host-side registry detail.
func resolveMachine(deps ports.Deps, repo sandbox.SandboxRepository, sandboxID string) (sandbox.Machine, sandbox.MachineRef, *sandbox.Sandbox, error) {
	var zero sandbox.MachineRef
	sb, err := repo.Get(sandboxID)
	if err != nil {
		return nil, zero, nil, err
	}

	// The pre-state matrix. A Ready sandbox proceeds; anything else answers with
	// the code the HTTP session routes use, so the client acts on the sandbox
	// rather than on a "machine not found" that names nothing it can do.
	if err := refuseByState(sb); err != nil {
		return nil, zero, nil, err
	}

	ref := sb.MachineRef()
	machine, err := deps.Machines.Get(ref)
	if err != nil {
		// The handle went with a stop that landed after the read above. The
		// aggregate now says what actually happened; answer that. A sandbox that
		// never left Ready has no state to blame, so it keeps the wiring-fault
		// sentinel.
		now, getErr := repo.Get(sandboxID)
		if getErr != nil {
			return nil, zero, nil, getErr
		}
		if refuseErr := refuseByState(now); refuseErr != nil {
			return nil, zero, nil, errors.Join(refuseErr, err)
		}
		return nil, zero, nil, err
	}
	return machine, ref, sb, nil
}

// refuseByState forwards to the sandbox package's ONE state-refusal table.
//
// Assess owns the table, beside the states it names, and this stays only so the
// callers in this package (and their tests) keep reading the way they always
// have.
func refuseByState(sb *sandbox.Sandbox) error {
	return sandbox.Assess(sb)
}

// ExecProcess runs cmd in sandboxID's guest and returns its buffered result.
func (u *ExecProcess) ExecProcess(ctx context.Context, sandboxID string, cmd ports.Command) (ports.ExecResult, error) {
	machine, ref, sb, err := resolveMachine(u.deps, u.repo, sandboxID)
	if err != nil {
		return ports.ExecResult{}, err
	}
	cmd.Env = sandbox.MergeEnv(sb.Env(), cmd.Env)
	// The user the container was created as, so an fs/* or cmd/* exec does not
	// silently run as root regardless of the image's USER and -gid-policy.
	//
	// A ref with no recorded identity leaves cmd untouched: the zero value is
	// 0:0, so an unresolvable entry fails the way the process always ran, as
	// root. Nothing is inferred — resolving "which user SHOULD this be" from a
	// config the caller does not have would guess at the one thing this fix
	// exists to pin.
	if ids, ok := u.deps.Machines.User(ref); ok {
		cmd.UID, cmd.GID = ids.UID, ids.GID
	}
	res, err := u.deps.Control.Exec(ctx, machine, cmd)
	if err != nil {
		// The guest vanished under the command: a stop reached the VM after the
		// handle was resolved. Report the state, not the transport failure.
		if stateErr := StateAfterFailure(u.repo, sandboxID); stateErr != nil {
			return ports.ExecResult{}, errors.Join(stateErr, err)
		}
	}
	return res, err
}

// StateAfterFailure re-reads the sandbox and returns its state refusal when it
// has left Ready since the command started, or nil when it is still Ready (so
// the adapter's own error is the answer).
//
// It is the ONE post-failure rule, shared by ExecProcess and RunCommand: both
// answer a guest call that failed because the sandbox moved underneath them with
// the STATE refusal (the resume signal the client acts on), not with the
// transport error. A per-verb copy was how two use cases drifted, so there is one
// function and both call it.
//
// It is exported as the slice's named test seam: the black-box tests pin the
// READY row of its table directly, which driving a Ready sandbox through a verb
// cannot observe without also reaching the guest.
func StateAfterFailure(repo sandbox.SandboxRepository, sandboxID string) error {
	sb, err := repo.Get(sandboxID)
	if err != nil {
		return err
	}
	return refuseByState(sb)
}
