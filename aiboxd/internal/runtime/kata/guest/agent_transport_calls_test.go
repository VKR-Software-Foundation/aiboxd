package guest

import (
	"aiboxd/internal/command"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/runtime/kata/transport"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The kata adapter's tests drive the agent muxer, the provisioning sequence and
// the stream/stdin callbacks through package-private constructors
// (newTestAgent, startAgentMuxer, newVirtualClock). Those are not a public
// surface worth exporting — exporting them would make the test scaffolding part
// of the adapter's API — so the tests that need them live beside the adapter in
// package guest, grouped here by behaviour rather than by source file.
//
// Everything else about this slice is asserted from ../tests (package tests,
// black box).

// ==== from agent_test.go ====
// The suite below is deliberately built the same way as
// transport/vsock_test.go: a unix listener that speaks Firecracker's
// CONNECT/OK handshake, then hands THE SAME connection to a genuine
// ttrpc.Server serving a stub AgentService. Nothing in the adapter's path is
// faked — handshake, ttrpc framing, protobuf encoding, adapter logic and the
// generated stubs are all real, so a test that passes has exercised them
// together rather than mocking the seam that was broken.

// The adapter's agent RPC calls over the real transport: exit status, empty-response reading, guest errors, dial failures, per-call dialing and the command argv.

// TestAgentExitStatusIsTheExitCodeNotARawWaitStatus is the guard against the
// transform a future reader is most likely to add back.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:706 sets
// resp.status = p.exit_code, and src/agent/src/signal.rs:36-37 maps
// WaitStatus::Exited(_, code) => code and Signaled(_, sig, _) => 128 + sig. The
// value on the wire is therefore the exit code itself. A `>>8` (the classic raw
// wait-status decode) would turn exit 1 into 0 AND SIGKILL's 137 into 0 — every
// failure reported as success. Both values below must arrive unchanged.
func TestAgentExitStatusIsTheExitCodeNotARawWaitStatus(t *testing.T) {
	for _, want := range []int32{1, 137} {
		want := want
		t.Run(fmt.Sprintf("status_%d", want), func(t *testing.T) {
			stub := newTestAgent()
			stub.onWait = func(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
				return &agentgrpc.WaitProcessResponse{Status: want}, nil
			}
			udsPath, _ := startAgentMuxer(t, stub)
			a := NewAgent(agentTestGuestPort)
			m := &testMachine{vsockPath: udsPath}

			ctx := withAgentTimeout(t)
			res, err := a.Exec(ctx, m, command.Command{Path: "/bin/sh", Args: []string{"-c", "exit"}})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if got := int(res.ExitCode); got != int(want) {
				t.Fatalf("ExitCode = %d, want %d (the guest's exit code verbatim; a >>8 would give 0)",
					got, want)
			}
		})
	}
}

// TestAgentReadsUntilAnEmptyResponse pins the EOF rule.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:817-895 reads a nonblocking pipe
// inside a select! against an exit notifier: a read with no data buffered
// BLOCKS, and an empty response appears only at process exit after a 500 ms
// drain. An empty response therefore IS EOF, and the reader must stop on the
// first one — not poll, not sleep, not retry. The read count is
// asserted so a reader that saw the EOF but kept calling is caught too.
func TestAgentReadsUntilAnEmptyResponse(t *testing.T) {
	chunks := [][]byte{[]byte("hello "), []byte("world\n")}

	stub := newTestAgent()
	var stdoutCalls, stderrCalls int
	stub.onStdout = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		if stdoutCalls >= len(chunks) {
			stdoutCalls++
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		data := chunks[stdoutCalls]
		stdoutCalls++
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	stub.onStderr = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		// One chunk, then empty: the same EOF rule must hold on both streams,
		// so stderr must not be left blocking while stdout finishes.
		stub.mu.Lock()
		stderrCalls++
		n := stderrCalls
		stub.mu.Unlock()
		if n > 1 {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: []byte("warn\n")}, nil
	}

	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	res, err := a.Exec(ctx, m, command.Command{Path: "/bin/echo", Args: []string{"hello", "world"}})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got, want := string(res.Stdout), "hello world\n"; got != want {
		t.Fatalf("Stdout = %q, want %q", got, want)
	}
	if got, want := string(res.Stderr), "warn\n"; got != want {
		t.Fatalf("Stderr = %q, want %q", got, want)
	}

	// Two data chunks, then exactly one empty response that terminated the
	// read. A retrying reader would keep counting.
	const wantStdoutCalls = 3
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if stdoutCalls != wantStdoutCalls {
		t.Fatalf("ReadStdout called %d times, want %d (data, data, empty=EOF); "+
			"a reader that treats empty as retry never terminates (it would keep counting until the ctx deadline)",
			stdoutCalls, wantStdoutCalls)
	}
	var stderrReads int
	for _, c := range stub.calls {
		if c.method == "ReadStderr" {
			stderrReads++
		}
	}
	if stderrReads != 2 {
		t.Fatalf("ReadStderr called %d times, want 2 (one chunk, then the empty EOF response ends it)", stderrReads)
	}
}

// TestAgentDoesNotTreatAnEmptyResponseAsAnError pins the other half of the EOF
// rule: the first read of a stream that never wrote anything is empty, and that
// is a normal, zero-byte, successful result — not a channel failure.
func TestAgentDoesNotTreatAnEmptyResponseAsAnError(t *testing.T) {
	stub := newTestAgent() // every read returns an empty response
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	res, err := a.Exec(ctx, m, command.Command{Path: "/bin/true"})
	if err != nil {
		t.Fatalf("Exec on a stream that only ever returned empty = %v, want nil (empty is EOF, not an error)", err)
	}
	if len(res.Stdout) != 0 || len(res.Stderr) != 0 {
		t.Fatalf("Stdout/Stderr = %q/%q, want both empty", res.Stdout, res.Stderr)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", res.ExitCode)
	}
}

// TestAgentSurfacesGuestStatusAsAnError keeps the guest's own message intact.
// The ttrpc client already turns a non-OK status into an error via
// status.ErrorProto; the adapter must wrap that, never replace it with a
// generic "rpc failed", because the message is the only thing that says why the
// guest refused.
func TestAgentSurfacesGuestStatusAsAnError(t *testing.T) {
	const guestMessage = "failed to create container"
	const noSuchFile = "no such file or directory"

	stub := newTestAgent()
	stub.onCreateCtr = func(context.Context, *agentgrpc.CreateContainerRequest) error {
		return fmt.Errorf("failed to create container: %w", errors.New(noSuchFile))
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	err := a.Provision(ctx, m, testGuestSpec())
	if err == nil {
		t.Fatal("Provision = nil error, want the guest's failure surfaced")
	}
	if !strings.Contains(err.Error(), guestMessage) || !strings.Contains(err.Error(), noSuchFile) {
		t.Fatalf("err = %v, want it to contain the guest's message %q", err, guestMessage+": "+noSuchFile)
	}
	// The method that failed must be named, or an operator cannot tell which
	// step of the sequence broke.
	if !strings.Contains(err.Error(), "CreateContainer") {
		t.Fatalf("err = %v, want it to name the failing RPC", err)
	}
}

// TestAgentCallHonoursContextCancellation proves the caller's ctx reaches the
// RPC. A blocking handler plus a short ctx must return a context error, not
// hang; every method uses the caller's context and never a background one.
func TestAgentCallHonoursContextCancellation(t *testing.T) {
	stub := newTestAgent()
	entered := make(chan struct{}, 1)
	stub.onCreateSandbox = func(ctx context.Context, _ *agentgrpc.CreateSandboxRequest) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- a.Provision(ctx, m, testGuestSpec())
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the RPC never reached the agent")
	}
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Provision = nil error after cancellation, want a context error")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want it to wrap context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Provision did not return after the context was cancelled; a background context would hang here")
	}
}

// TestAgentDialFailureIsTheTransportsNamedError keeps the failure classification
// that makes "the VM's agent is not there yet" distinguishable from "the call
// failed". The named error must survive the adapter's wrapping.
func TestAgentDialFailureIsTheTransportsNamedError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.sock")
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: missing}

	ctx := withAgentTimeout(t)
	err := a.Provision(ctx, m, testGuestSpec())
	if err == nil {
		t.Fatal("Provision on a machine whose socket does not exist = nil error")
	}
	if !errors.Is(err, transport.ErrDial) {
		t.Fatalf("err = %v, want it to wrap transport.ErrDial", err)
	}
}

// TestAgentDialsOncePerPortCall pins the documented trade: a fresh connection
// (and handshake) per call, so a dead VM cannot leave a cached client to
// invalidate. Two port calls therefore accept two connections.
func TestAgentDialsOncePerPortCall(t *testing.T) {
	stub := newTestAgent()
	udsPath, accepted := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, err := a.Exec(ctx, m, command.Command{Path: "/bin/true"}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got := accepted(); got != 2 {
		t.Fatalf("muxer accepted %d connections for 2 port calls, want 2 (one dial per call)", got)
	}
}

// TestAgentPassesCommandPathArgsEnvAndDir pins the translation from
// command.Command to the guest argv and environment. Args are appended to Path,
// which is what argv[0] must be for the binary to see its own name.
func TestAgentPassesCommandPathArgsEnvAndDir(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	_, err := a.Exec(ctx, m, command.Command{
		Path: "/bin/sh",
		Args: []string{"-c", "echo hi"},
		Env:  []string{"A=1", "B=2"},
		Dir:  "/work",
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}

	req, ok := stub.last(t, "ExecProcess").(*agentgrpc.ExecProcessRequest)
	if !ok {
		t.Fatal("agent did not receive an ExecProcessRequest")
	}
	if req.GetContainerId() != containerID {
		t.Errorf("ContainerId = %q, want %q", req.GetContainerId(), containerID)
	}
	proc := req.GetProcess()
	if proc == nil {
		t.Fatal("ExecProcessRequest carries no Process")
	}
	wantArgs := []string{"/bin/sh", "-c", "echo hi"}
	if len(proc.GetArgs()) != len(wantArgs) {
		t.Fatalf("Args = %v, want %v", proc.GetArgs(), wantArgs)
	}
	for i := range wantArgs {
		if proc.GetArgs()[i] != wantArgs[i] {
			t.Fatalf("Args[%d] = %q, want %q", i, proc.GetArgs()[i], wantArgs[i])
		}
	}
	if got := proc.GetEnv(); len(got) != 2 || got[0] != "A=1" || got[1] != "B=2" {
		t.Errorf("Env = %v, want [A=1 B=2]", got)
	}
	if proc.GetCwd() != "/work" {
		t.Errorf("Cwd = %q, want /work", proc.GetCwd())
	}
	if proc.GetTerminal() {
		t.Error("Terminal = true; this adapter is not a PTY and a TTY exec has no stdin pipe")
	}
}

// TestAgentUpdateInterfacePrecedesUpdateRoutes pins the network ordering the
// demo proved: `ip route add default via <host>` is meaningless until eth0 has
// an address, so the interface RPC goes first and a failure aborts before the
// route is attempted.
func TestAgentUpdateInterfacePrecedesUpdateRoutes(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	att := testAttachment()
	m := &testMachine{vsockPath: udsPath, network: att}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	// The interface payload must be built from the machine's own attachment,
	// never re-derived, so the VMM config and the guest cannot disagree.
	ifaceReq, ok := stub.last(t, "UpdateInterface").(*agentgrpc.UpdateInterfaceRequest)
	if !ok {
		t.Fatal("agent did not receive an UpdateInterfaceRequest")
	}
	if got := ifaceReq.GetInterface().GetHwAddr(); got != att.MAC() {
		t.Errorf("UpdateInterface HwAddr = %q, want the machine's MAC %q", got, att.MAC())
	}
	if got := ifaceReq.GetInterface().GetIPAddresses()[0].GetAddress(); got != att.IP() {
		t.Errorf("UpdateInterface address = %q, want %q", got, att.IP())
	}

	methods := stub.methods()
	ifIdx, routeIdx := -1, -1
	for i, name := range methods {
		if name == "UpdateInterface" && ifIdx < 0 {
			ifIdx = i
		}
		if name == "UpdateRoutes" && routeIdx < 0 {
			routeIdx = i
		}
	}
	if ifIdx < 0 || routeIdx < 0 {
		t.Fatalf("methods = %v, want both UpdateInterface and UpdateRoutes", methods)
	}
	if ifIdx > routeIdx {
		t.Fatalf("UpdateRoutes ran before UpdateInterface (%v); a default route over an address-less "+
			"interface is rejected in the guest", methods)
	}
}
