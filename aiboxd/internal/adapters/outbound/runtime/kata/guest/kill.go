package guest

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/emptypb"

	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox/ports"
)

// Signal sends an explicit kill signal to one guest process.
//
// It dials fresh, like every other port method here (agent.go), because the
// exec it signals was started on a connection that has since been closed.
//
// An EMPTY execID is refused BEFORE the dial, and that is load-bearing:
// kata-agent's SignalProcessRequest treats an empty ExecId as "every process in
// the container, including their descendants" (agent.pb.go:369-372), so a
// caller with no bound key must cost zero connections and zero RPCs rather than
// signal the whole container.
//
// ctx bounds this call only; nothing else is signalled on error or cancel.
func (a *Agent) Signal(ctx context.Context, m ports.Machine, execID string, signal int) error {
	if execID == "" {
		return fmt.Errorf("signal process on machine %d: no exec id", refOf(m))
	}

	c, err := a.dial(ctx, m)
	if err != nil {
		return fmt.Errorf("signal process on machine %d: %w", refOf(m), err)
	}
	defer func() { _ = c.Close() }()

	var empty emptypb.Empty
	req := &agentgrpc.SignalProcessRequest{
		ContainerId: payload.ContainerID,
		ExecId:      execID,
		Signal:      uint32(signal),
	}
	if err := c.Call(ctx, payload.AgentService, "SignalProcess", req, &empty); err != nil {
		return fmt.Errorf("signal %d to %q on machine %d: %w", signal, execID, refOf(m), err)
	}
	return nil
}

var _ command.ProcessSignaller = (*Agent)(nil)
