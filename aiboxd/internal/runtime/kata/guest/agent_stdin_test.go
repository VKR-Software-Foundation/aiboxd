package guest

import (
	"aiboxd/internal/command"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"context"
	"errors"
	"sync"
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

// WriteStdin/CloseStdin: the guest's container and exec keys, the accepted byte count, per-call dialing, and an empty exec id refused.

// TestWriteStdinSendsTheGuestsContainerAndExecKeys pins the two fields that make
// the call address the right process.
//
// The contract is the proto: WriteStreamRequest is {ContainerId, ExecId, Data}
// and carries NO offset (agent.pb.go:1611-1619). This test would catch an
// adapter that invented a field, or that guessed a container id — either of
// which addresses a process the guest does not have.
func TestWriteStdinSendsTheGuestsContainerAndExecKeys(t *testing.T) {
	stub := newTestAgent()
	stub.onWrite = func(_ context.Context, req *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error) {
		return &agentgrpc.WriteStreamResponse{Len: uint32(len(req.GetData()))}, nil
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	n, err := a.WriteStdin(withAgentTimeout(t), m, "exec-7", []byte("ping\n"))
	if err != nil {
		t.Fatalf("WriteStdin: %v", err)
	}
	if n != 5 {
		t.Fatalf("WriteStdin returned %d, want the 5 bytes the guest reported (agent.pb.go:1674-1680)", n)
	}

	req, ok := stub.last(t, "WriteStdin").(*agentgrpc.WriteStreamRequest)
	if !ok {
		t.Fatal("guest did not receive a WriteStreamRequest")
	}
	if got := req.GetContainerId(); got != containerID {
		t.Errorf("ContainerId = %q, want %q (the one real container, the containerID constant in agent.go)", got, containerID)
	}
	if got := req.GetExecId(); got != "exec-7" {
		t.Errorf("ExecId = %q, want %q: the key the caller bound to the command", got, "exec-7")
	}
	if got := string(req.GetData()); got != "ping\n" {
		t.Errorf("Data = %q, want %q", got, "ping\n")
	}
}

// TestWriteStdinReturnsWhatTheGuestAccepted is the short-write contract.
//
// kata-agent answers Len = bytes accepted (agent.pb.go:1674-1680, rpc.rs:739-761)
// and may accept fewer than were sent. The adapter must report the GUEST's
// number, not len(data):
//
//   - returning len(data) would make the route's ledger claim bytes the guest
//     never consumed, and the client's next offset would sit past them;
//   - returning 0 on an error-free short write would lose the fact that some
//     data arrived.
//
// MUTATION this turns red: `return len(data), nil`.
func TestWriteStdinReturnsWhatTheGuestAccepted(t *testing.T) {
	stub := newTestAgent()
	stub.onWrite = func(_ context.Context, _ *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error) {
		return &agentgrpc.WriteStreamResponse{Len: 3}, nil
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	n, err := a.WriteStdin(withAgentTimeout(t), m, "exec-8", []byte("abcdefgh"))
	if err != nil {
		t.Fatalf("WriteStdin: %v", err)
	}
	if n != 3 {
		t.Fatalf("WriteStdin returned %d for an 8-byte send the guest took 3 of, want 3", n)
	}
}

// TestWriteStdinWithNoBytesDialsNothing: the wire route sends {} as an offset
// probe (command.js:350-358) and the answer must come from the server's ledger,
// not from the guest. A dial per probe would be a wasted handshake on every
// first write, and — worse — an empty WriteStreamRequest is what the GUEST
// interprets as "close stdin" (rpc.rs:739-761: empty data closes the parent
// pipe). Sending it would close the pipe on the first probe.
//
// MUTATION this turns red: removing the len(data)==0 guard, which closes the
// command's stdin on a request that only asks how much has been written.
func TestWriteStdinWithNoBytesDialsNothing(t *testing.T) {
	stub := newTestAgent()
	udsPath, accepted := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	n, err := a.WriteStdin(withAgentTimeout(t), m, "exec-9", nil)
	if err != nil {
		t.Fatalf("WriteStdin(nil): %v", err)
	}
	if n != 0 {
		t.Fatalf("WriteStdin(nil) = %d, want 0", n)
	}
	if got := accepted(); got != 0 {
		t.Fatalf("the muxer accepted %d connections for an empty write, want 0: an empty "+
			"WriteStreamRequest CLOSES the guest's stdin (rpc.rs:739-761)", got)
	}
	if methods := stub.methods(); len(methods) != 0 {
		t.Fatalf("the guest received %v for an empty write, want nothing", methods)
	}
}

// TestWriteStdinRefusesAnEmptyExecID: the guest's process map is keyed by exec
// id and an empty one addresses nothing (agent.pb.go:371 "treat empty exec_id as
// invalid"). Refusing locally keeps a caller bug from becoming a guest RPC.
func TestWriteStdinRefusesAnEmptyExecID(t *testing.T) {
	stub := newTestAgent()
	udsPath, accepted := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	if _, err := a.WriteStdin(withAgentTimeout(t), m, "", []byte("x")); err == nil {
		t.Fatal("WriteStdin with an empty exec id = nil error")
	}
	if err := a.CloseStdin(withAgentTimeout(t), m, ""); err == nil {
		t.Fatal("CloseStdin with an empty exec id = nil error")
	}
	if got := accepted(); got != 0 {
		t.Fatalf("the muxer accepted %d connections for an empty exec id, want 0", got)
	}
}

// TestCloseStdinSendsTheCloseRPC pins the separate verb: closing is
// CloseStdin RPC with {ContainerId, ExecId} (agent.pb.go:1831-1838), NOT a
// WriteStreamRequest with empty data. The guest treats the two the same way,
// but only one of them is the documented RPC for it, and a route that sent the
// other would be relying on an implementation detail of rpc.rs.
func TestCloseStdinSendsTheCloseRPC(t *testing.T) {
	stub := newTestAgent()
	stub.onClose = func(context.Context, *agentgrpc.CloseStdinRequest) error { return nil }
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	if err := a.CloseStdin(withAgentTimeout(t), m, "exec-10"); err != nil {
		t.Fatalf("CloseStdin: %v", err)
	}

	req, ok := stub.last(t, "CloseStdin").(*agentgrpc.CloseStdinRequest)
	if !ok {
		t.Fatal("guest did not receive a CloseStdinRequest")
	}
	if req.GetContainerId() != containerID || req.GetExecId() != "exec-10" {
		t.Fatalf("CloseStdinRequest = {%q, %q}, want {%q, %q}",
			req.GetContainerId(), req.GetExecId(), containerID, "exec-10")
	}
	if methods := stub.methods(); len(methods) != 1 || methods[0] != "CloseStdin" {
		t.Fatalf("guest received %v, want exactly one CloseStdin: an empty WriteStreamRequest "+
			"is not the close RPC", methods)
	}
}

// TestCloseStdinSurfacesTheGuestsError: a guest that refuses the close (no
// stdin writer, rpc.rs:757 "Cannot get writer") must not be reported as success.
// The route turns this into command_stdin_unavailable, so swallowing it would
// pair a 200 with a pipe that is still open.
func TestCloseStdinSurfacesTheGuestsError(t *testing.T) {
	stub := newTestAgent()
	stub.onClose = func(context.Context, *agentgrpc.CloseStdinRequest) error {
		return errors.New("Cannot get writer")
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	if err := a.CloseStdin(withAgentTimeout(t), m, "exec-11"); err == nil {
		t.Fatal("CloseStdin = nil error although the guest refused")
	}
}

// TestWriteStdinDialsOncePerCall keeps the adapter's documented trade: no
// cached connection (stdin.go). A stdin write is one dial, whether
// the session has written once or a thousand times.
func TestWriteStdinDialsOncePerCall(t *testing.T) {
	stub := newTestAgent()
	stub.onWrite = func(_ context.Context, req *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error) {
		return &agentgrpc.WriteStreamResponse{Len: uint32(len(req.GetData()))}, nil
	}
	udsPath, accepted := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	for i := 0; i < 3; i++ {
		if _, err := a.WriteStdin(ctx, m, "exec-12", []byte("x")); err != nil {
			t.Fatalf("WriteStdin %d: %v", i, err)
		}
	}
	if got := accepted(); got != 3 {
		t.Fatalf("muxer accepted %d connections for 3 writes, want 3 (one dial per call)", got)
	}
}

// TestStdinCallsDoNotRaceEachOther drives concurrent writes through -race.
// The route serialises its own ledger; the adapter must not add a shared
// mutable field that two requests could corrupt.
func TestStdinCallsDoNotRaceEachOther(t *testing.T) {
	stub := newTestAgent()
	stub.onWrite = func(_ context.Context, req *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error) {
		return &agentgrpc.WriteStreamResponse{Len: uint32(len(req.GetData()))}, nil
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Literal 10s rather than a helper: withAgentTimeout registers its
			// cleanup on the test, which is not safe from a goroutine.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := a.WriteStdin(ctx, m, "exec-13", []byte("y")); err != nil {
				t.Errorf("WriteStdin %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
}

var _ command.StdinWriter = (*Agent)(nil)
