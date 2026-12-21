package guest

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/execstream"
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/readstream"
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/emptypb"
)

// Exec runs cmd inside the sandbox's one container and returns its output and
// exit code.
//
// Sequence, per the demo (demo/agent-probe/main.go:150-172): ExecProcess, read
// both streams to EOF, then WaitProcess. Waiting last is not cosmetic: a guest
// process that is still running has not finished writing, so a Wait first would
// race the output.
//
// A non-zero exit code is a RESULT, not an error (command.Agent): only a failure
// of the channel is returned as an error.
func (a *Agent) Exec(ctx context.Context, m ports.Machine, cmd command.Command) (command.ExecResult, error) {
	c, err := a.dial(ctx, m)
	if err != nil {
		return command.ExecResult{}, fmt.Errorf("exec on machine %d: %w", m.Ref(), err)
	}
	defer func() { _ = c.Close() }()

	// The exec id is the key of the agent's process map, so it must name THIS
	// execution: a fixed value would make every Exec after the first fail with
	// "process already exists". A per-adapter atomic counter keeps it unique
	// for the life of the process, which is longer than any guest process this
	// adapter starts.
	execID := fmt.Sprintf("exec-%d", a.nextExecSeq())

	req := payload.ExecProcess(payload.ContainerID, execID, cmd)
	if cmd.Dir != "" && req.GetProcess() != nil {
		req.Process.Cwd = cmd.Dir
	}

	var accepted emptypb.Empty
	if err := c.Call(ctx, payload.AgentService, "ExecProcess", req, &accepted); err != nil {
		return command.ExecResult{}, fmt.Errorf("exec %q in machine %d: %w", cmd.Path, m.Ref(), err)
	}

	stdout, stderr, err := readstream.ReadBoth(ctx, c, payload.AgentService, payload.ContainerID, execID)
	if err != nil {
		return command.ExecResult{}, fmt.Errorf("exec %q in machine %d: %w", cmd.Path, m.Ref(), err)
	}

	var waited agentgrpc.WaitProcessResponse
	if err := c.Call(ctx, payload.AgentService, "WaitProcess",
		&agentgrpc.WaitProcessRequest{ContainerId: payload.ContainerID, ExecId: execID}, &waited); err != nil {
		return command.ExecResult{}, fmt.Errorf("exec %q in machine %d: wait: %w", cmd.Path, m.Ref(), err)
	}

	return command.ExecResult{
		// Exit code passes through untransformed. See the doc comment on
		// execstream.WaitProcessStatus for why, and read it before adding
		// anything here.
		ExitCode: execstream.WaitProcessStatus(waited.GetStatus()),
		Stdout:   stdout,
		Stderr:   stderr,
	}, nil
}
