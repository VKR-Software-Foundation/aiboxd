package guest

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/execstream"
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"fmt"
)

// ErrStreamReadFailed reports that a read of the guest's output failed, so the
// stream is TRUNCATED: what the consumer saw is not everything the command
// wrote.
//
// It exists so a lost output cannot be mistaken for a clean end of stream. Wait
// returns it (joined with any other reader's failure) instead of an exit code,
// because an exit code over a short stream is a lie the HTTP layer would record
// as a finished command. Same rule as Agent.Exec, where a failed read is an
// error and not a result (agent_exec.go).
var ErrStreamReadFailed = execstream.ErrStreamReadFailed

// Start launches cmd in the sandbox's container and returns its streams.
//
// It is Exec's streaming sibling and deliberately shares Exec's pieces: the same
// per-call dial, the same ExecProcess payload, the same container id, the same
// empty-response EOF rule (readstream.ReadStreamChunks) and the same
// untransformed exit code (execstream.WaitProcessStatus). Only the delivery
// differs: chunks go to channels instead of into a buffer.
//
// ctx bounds the launch: the dial, the handshake and the ExecProcess RPC. It is
// spent once Start returns and never cancelled by the adapter afterwards, because
// a cancelled caller (an HTTP disconnect) must not kill a guest command the SDK
// will come back and re-read the logs of.
func (a *Agent) Start(ctx context.Context, m ports.Machine, cmd command.Command) (command.ExecStream, error) {
	c, err := a.dial(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("start %q on machine %d: %w", cmd.Path, m.Ref(), err)
	}

	execID := fmt.Sprintf("exec-%d", a.nextExecSeq())
	req := payload.ExecProcess(payload.ContainerID, execID, cmd)
	if cmd.Dir != "" && req.GetProcess() != nil {
		req.Process.Cwd = cmd.Dir
	}

	s, err := execstream.Start(ctx, c, payload.AgentService, payload.ContainerID, execID, req)
	if err != nil {
		return nil, fmt.Errorf("start %q on machine %d: %w", cmd.Path, m.Ref(), err)
	}
	return s, nil
}
