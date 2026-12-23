package usecase

import (
	"context"
	"errors"

	"aiboxd/internal/domain/command/ports"
	"aiboxd/internal/domain/sandbox"
)

// defaultKillSignal is SIGTERM. The wire contract defaults an omitted signal
// (and signal 0) to SIGTERM (command.js:269-277 resolveSignal(signal ??
// "SIGTERM")), so the default lives here where every caller inherits it.
const defaultKillSignal = 15

// KillCommand sends an explicit signal to one already-started command.
//
// The sandbox is resolved by the same shared path as ExecProcess and
// RunCommand, so a stopped sandbox answers with the resume sentinel rather
// than a transport error. The guest key comes from the command record: an empty
// one is refused with ErrNoExecID before the signaller is called, because kata
// treats an empty ExecId as "all processes including descendants"
// (agent.pb.go:369-372). A command that already finished is an idempotent
// success: its process is gone, so signalling a recycled exec id could only
// hit a different process or nothing.
type KillCommand struct {
	deps ports.Deps
	repo sandbox.SandboxRepository
}

// NewKillCommand wires the use case against deps and repo.
//
// It checks ONLY the two ports the kill verb reaches (ProcessSignaller and
// Machines), not the whole command Deps: the handler wiring builds the use case
// from the signaller and machine registry it holds, without the exec stream or
// the lifecycle adapters. A nil port is a composition-root programmer error,
// reported at startup rather than on the first kill.
func NewKillCommand(deps ports.Deps, repo sandbox.SandboxRepository) *KillCommand {
	if deps.ProcessSignaller == nil {
		panic(errors.Join(ports.ErrMisconfigured, errors.New("ProcessSignaller is nil")))
	}
	if deps.Machines == nil {
		panic(errors.Join(ports.ErrMisconfigured, errors.New("Machines is nil")))
	}
	return &KillCommand{deps: deps, repo: repo}
}

// KillCommand sends signal to target's guest process on sandboxID.
func (u *KillCommand) KillCommand(ctx context.Context, sandboxID string, target ports.KillTarget, signal int) error {
	if target == nil {
		return errors.Join(ports.ErrMisconfigured, errors.New("KillCommand needs a command record"))
	}
	if target.Finished() {
		// Idempotent success: there is no live process to signal.
		return nil
	}
	execID := target.StdinExecID()
	if execID == "" {
		// An empty ExecId means "all processes" at the guest (agent.pb.go:369-372).
		return ports.ErrNoExecID
	}
	if signal <= 0 {
		signal = defaultKillSignal
	}
	machine, _, _, err := resolveMachine(u.deps, u.repo, sandboxID)
	if err != nil {
		return err
	}
	if err := u.deps.ProcessSignaller.Signal(ctx, machine, execID, signal); err != nil {
		// The guest vanished under the signal: answer with the state the sandbox
		// moved to rather than the transport failure, exactly as ExecProcess and
		// RunCommand do.
		if stateErr := StateAfterFailure(u.repo, sandboxID); stateErr != nil {
			return errors.Join(stateErr, err)
		}
		return err
	}
	return nil
}
