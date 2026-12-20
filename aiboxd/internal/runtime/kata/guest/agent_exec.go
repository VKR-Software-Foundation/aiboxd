package guest

import (
	"aiboxd/internal/command"
	"aiboxd/internal/runtime/kata/payload"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/sandbox/ports"
	"context"
	"fmt"

	"aiboxd/internal/kernel"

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

	req := payload.ExecProcess("", containerID, execID, cmd)
	if cmd.Dir != "" && req.GetProcess() != nil {
		req.Process.Cwd = cmd.Dir
	}

	var accepted emptypb.Empty
	if err := c.Call(ctx, agentService, "ExecProcess", req, &accepted); err != nil {
		return command.ExecResult{}, fmt.Errorf("exec %q in machine %d: %w", cmd.Path, m.Ref(), err)
	}

	stdout, stderr, err := readBoth(ctx, c, containerID, execID)
	if err != nil {
		return command.ExecResult{}, fmt.Errorf("exec %q in machine %d: %w", cmd.Path, m.Ref(), err)
	}

	var waited agentgrpc.WaitProcessResponse
	if err := c.Call(ctx, agentService, "WaitProcess",
		&agentgrpc.WaitProcessRequest{ContainerId: containerID, ExecId: execID}, &waited); err != nil {
		return command.ExecResult{}, fmt.Errorf("exec %q in machine %d: wait: %w", cmd.Path, m.Ref(), err)
	}

	return command.ExecResult{
		// Exit code passes through untransformed. See the doc comment on
		// waitProcessStatus for why, and read it before adding anything here.
		ExitCode: waitProcessStatus(waited.GetStatus()),
		Stdout:   stdout,
		Stderr:   stderr,
	}, nil
}

// waitProcessStatus converts WaitProcessResponse.Status to a domain exit code.
//
// It is the identity on purpose, and it must stay that way.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:706 sets
//
//	resp.status = p.exit_code
//
// and src/agent/src/signal.rs:36-37 fills p.exit_code from
// WaitStatus::Exited(_, code) => code and WaitStatus::Signaled(_, sig, _) =>
// 128 + sig. The wire value is therefore the exit code itself: exit 1 arrives as
// 1, and a SIGKILL death as 137.
//
// A `>>8` (the classic decode of a RAW wait status word) turns 1 into 0 and 137
// into 0 — every failure would be reported as success. There is no
// "256 problem" to fix, and no masking of any kind happens here. The test
// TestAgentExitStatusIsTheExitCodeNotARawWaitStatus exists to catch exactly that
// edit.
func waitProcessStatus(status int32) kernel.ExitCode {
	return kernel.ExitCode(status)
}
