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

// The stdin verbs: command.StdinWriter over kata-agent's WriteStdin and
// CloseStdin RPCs.
//
// Both dial FRESH, like every other port method here (agent.go, Agent's doc). That is
// not incidental: the whole point of the stdin route is that the exec it writes
// to was started by an earlier connection that has since been closed — the
// handler that started it returned and called stream.Close (handlers/command_exec.go),
// so the connection is gone by the time a client writes. Whether the GUEST
// accepts a WriteStdin on a new connection for an exec started on an old one is
// a property of kata-agent's process map, not of this adapter: it keys processes
// by (container, exec id) in agent-side state, so a fresh connection names the
// same process (a hypothesis until a live guest confirms it).
//
// If that turns out to be false, the fix is HERE and nowhere else: a
// connection-pooling dial in these two functions. The HTTP layer above speaks
// the port, and the port takes an exec id rather than a handle precisely so this
// can change without redesigning the route.

// WriteStdin sends data to the running exec and returns the bytes the guest
// accepted BY THIS CALL.
//
// The request carries no offset (agent.pb.go:1611-1619): the guest appends to
// the stdin pipe with no position, so resending is the caller's problem
// (command.StdinWriter). The response's Len is what the guest actually took
// (agent.pb.go:1674-1680, rpc.rs:739-761: write_all with natural backpressure);
// it is returned unmodified rather than replaced by len(data), because a caller
// that reports bytes the guest never consumed moves its offset past data it
// would have to send again.
//
// An EMPTY data slice returns (0, nil) WITHOUT dialling, and that is load-
// bearing: the wire route sends {} as an offset probe (command.js:350-358) and
// the guest interprets an empty WriteStreamRequest Data as "close stdin"
// (rpc.rs:739-761). Dialling for a probe would close the pipe it is asking
// about.
//
// ctx bounds this call only. A cancelled write must not kill the guest process
// (command.StdinWriter), so nothing is signalled on the error paths.
func (a *Agent) WriteStdin(ctx context.Context, m ports.Machine, execID string, data []byte) (int, error) {
	if len(data) == 0 {
		// No dial, no RPC: an empty write is a guest-side close, not a probe.
		return 0, nil
	}
	if execID == "" {
		// The guest's process map is keyed by exec id and an empty id names
		// nothing (agent.pb.go:371). Refuse before the dial so the caller's bug
		// is not reported as a channel failure.
		return 0, fmt.Errorf("write stdin on machine %d: no exec id", refOf(m))
	}

	c, err := a.dial(ctx, m)
	if err != nil {
		return 0, fmt.Errorf("write stdin on machine %d: %w", refOf(m), err)
	}
	defer func() { _ = c.Close() }()

	var written agentgrpc.WriteStreamResponse
	req := &agentgrpc.WriteStreamRequest{
		ContainerId: payload.ContainerID,
		ExecId:      execID,
		Data:        data,
	}
	if err := c.Call(ctx, payload.AgentService, "WriteStdin", req, &written); err != nil {
		return 0, fmt.Errorf("write stdin to %q on machine %d: %w", execID, refOf(m), err)
	}

	// The count is the GUEST's. A response larger than what was sent is not
	// something the protocol can mean; it is clamped to len(data) so a broken
	// guest cannot make the caller's ledger run ahead of the bytes it actually
	// holds — the caller would then skip the tail of a buffer it never sent.
	n := int(written.GetLen())
	if n > len(data) {
		n = len(data)
	}
	return n, nil
}

// CloseStdin closes the exec's stdin so the process reads EOF once it has
// consumed what is pending.
//
// It is a DIFFERENT RPC (agent.pb.go:1831-1838), not an empty write: the two are
// separate methods in the protocol and the route relies on the distinction, since
// a request that only asks how much has been written must not close anything.
//
// The guest is not idempotent here — a second close is the guest's answer to
// give — so the "already closed" behaviour the wire contract requires lives in
// the route, which does not call this twice.
func (a *Agent) CloseStdin(ctx context.Context, m ports.Machine, execID string) error {
	if execID == "" {
		return fmt.Errorf("close stdin on machine %d: no exec id", refOf(m))
	}

	c, err := a.dial(ctx, m)
	if err != nil {
		return fmt.Errorf("close stdin on machine %d: %w", refOf(m), err)
	}
	defer func() { _ = c.Close() }()

	var empty emptypb.Empty
	req := &agentgrpc.CloseStdinRequest{ContainerId: payload.ContainerID, ExecId: execID}
	if err := c.Call(ctx, payload.AgentService, "CloseStdin", req, &empty); err != nil {
		return fmt.Errorf("close stdin of %q on machine %d: %w", execID, refOf(m), err)
	}
	return nil
}

// refOf renders a machine ref for an error message without dereferencing a nil
// machine, which a caller with a wiring bug can still hand to these verbs.
func refOf(m ports.Machine) any {
	if m == nil {
		return "nil"
	}
	return m.Ref()
}

var _ command.StdinWriter = (*Agent)(nil)
