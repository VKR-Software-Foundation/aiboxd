package guest

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/execstream"
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/readstream"
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"fmt"

	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"

	"google.golang.org/protobuf/types/known/emptypb"
)

// syncScript is what Sync runs. `/bin/sh -c sync` rather than `/bin/sync`
// because every kata guest root filesystem has a shell while a busybox image may
// ship no standalone `sync` binary; running it through the container's own
// init environment is the same thing `umount` does before it detaches a drive.
const syncScript = "sync"

// Sync flushes the guest's filesystem to the writable disk.
//
// It is one ExecProcess of `/bin/sh -c "sync"` in the sandbox's one container,
// then both streams drained to EOF and WaitProcess: sync(1) returns after the
// kernel's writeback completed, so the flush is only finished when the process
// EXITED. Waiting is not optional — a kill of the VMM that races a still-running
// sync loses exactly the page-cache writes the call exists to land.
//
// A non-zero exit is an ERROR, unlike Exec: the caller's next step is to stop and
// preserve the disk, and "flush failed" must not be reported as "the disk is
// clean". The transport's own failures are errors for the same reason.
//
// ctx bounds the whole call (dial, exec, reads, wait), and it must not kill or
// reset the VM: a cancelled Sync leaves the guest to finish the writeback on its
// own; command.Agent.Sync owns that contract.
func (a *Agent) Sync(ctx context.Context, m ports.Machine) error {
	c, err := a.dial(ctx, m)
	if err != nil {
		return fmt.Errorf("sync machine %d: %w", m.Ref(), err)
	}
	defer func() { _ = c.Close() }()

	execID := fmt.Sprintf("sync-%d", a.nextExecSeq())
	req := payload.ExecProcess(payload.ContainerID, execID,
		command.Command{Path: "/bin/sh", Args: []string{"-c", syncScript}})

	var accepted emptypb.Empty
	if err := c.Call(ctx, payload.AgentService, "ExecProcess", req, &accepted); err != nil {
		return fmt.Errorf("sync machine %d: %w", m.Ref(), err)
	}

	// Draining before waiting is the same ordering Exec needs: an unread pipe
	// can fill and block sync, and WaitProcess has nothing to wait for until it
	// exits.
	if _, _, err := readstream.ReadBoth(ctx, c, payload.AgentService, payload.ContainerID, execID); err != nil {
		return fmt.Errorf("sync machine %d: %w", m.Ref(), err)
	}

	var waited agentgrpc.WaitProcessResponse
	if err := c.Call(ctx, payload.AgentService, "WaitProcess",
		&agentgrpc.WaitProcessRequest{ContainerId: payload.ContainerID, ExecId: execID}, &waited); err != nil {
		return fmt.Errorf("sync machine %d: wait: %w", m.Ref(), err)
	}
	if code := execstream.WaitProcessStatus(waited.GetStatus()); code != 0 {
		return fmt.Errorf("sync machine %d: sync exited %d", m.Ref(), code)
	}
	return nil
}
