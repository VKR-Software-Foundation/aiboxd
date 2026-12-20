package guest

import (
	"aiboxd/internal/command"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"context"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"reflect"
	"testing"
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

// Resume and Sync: the exact provision sequence on resume, the ALREADY_EXISTS refusal, and the bounded exec-sync.

// ==== from resume_sync_test.go ====
// syncExec is the only command Sync is allowed to run or to wait on. Asserted as
// a value rather than as a prefix because a `sync` that ran something else (the
// old busybox `/bin/sync` on a guest without it, or a shell with an unbounded
// argument list) would still "look" like a sync in the call log.
func syncExec(t *testing.T, stub *testAgent, index int) *agentgrpc.ExecProcessRequest {
	t.Helper()
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if index >= len(stub.calls) {
		t.Fatalf("stub received %d calls, want one at index %d", len(stub.calls), index)
	}
	req, ok := stub.calls[index].req.(*agentgrpc.ExecProcessRequest)
	if !ok {
		t.Fatalf("call %d is %s (%T), want the sync's ExecProcess", index, stub.calls[index].method, stub.calls[index].req)
	}
	return req
}

// containsMethod reports whether method is among the stub's calls.
func containsMethod(calls []string, method string) bool {
	for _, c := range calls {
		if c == method {
			return true
		}
	}
	return false
}

// TestAgentSyncRunsBoundedExecSync pins Sync's contract:
//
//   - it is ONE ExecProcess of `/bin/sh -c "sync"` inside the sandbox's one
//     container, drained to EOF and waited on (the flush is only complete once
//     the process exited),
//   - a non-zero exit is an ERROR: the caller stops the VM on the strength of
//     this call, so "sync failed" must not be reported as flushed,
//   - a transport failure is an error too.
//
// It does not use `command.Command{Path: "/bin/sync"}`: busybox images may ship no
// /bin/sync, while every kata guest root filesystem has /bin/sh.
func TestAgentSyncRunsBoundedExecSync(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}
	ctx := withAgentTimeout(t)

	if err := a.Sync(ctx, m); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	want := []string{"ExecProcess", "WaitProcess"}
	got := stub.methods()
	// The two stream reads are concurrent (readBoth), so their relative order is
	// not a contract; everything else is. Filtering them out keeps the assertion
	// about what IS ordered — but every read must still be present, and
	// WaitProcess must be LAST: a sync reported as complete before the process
	// exited is a flush that may not have landed.
	var ordered []string
	for _, m := range got {
		if m != "ReadStdout" && m != "ReadStderr" {
			ordered = append(ordered, m)
		}
	}
	if !reflect.DeepEqual(ordered, want) {
		t.Fatalf("RPC sequence = %v (ordered %v), want ExecProcess then both stream reads then "+
			"WaitProcess: sync is one command drained to EOF and waited on", got, ordered)
	}
	if got[len(got)-1] != "WaitProcess" {
		t.Fatalf("last RPC = %q, want WaitProcess: Sync returned before the guest's sync exited",
			got[len(got)-1])
	}
	for _, stream := range []string{"ReadStdout", "ReadStderr"} {
		if !containsMethod(got, stream) {
			t.Fatalf("RPC sequence = %v: %s was never issued, so a chatty sync could block on a "+
				"full pipe", got, stream)
		}
	}

	exec := syncExec(t, stub, 0)
	if got, wantArgs := exec.GetContainerId(), containerID; got != wantArgs {
		t.Errorf("ExecProcess.ContainerId = %q, want %q", got, wantArgs)
	}
	args := exec.GetProcess().GetArgs()
	if len(args) != 3 || args[0] != "/bin/sh" || args[1] != "-c" || args[2] != "sync" {
		t.Fatalf("sync argv = %q, want [/bin/sh -c sync]", args)
	}

	wait, ok := stub.last(t, "WaitProcess").(*agentgrpc.WaitProcessRequest)
	if !ok {
		t.Fatal("agent did not receive a WaitProcessRequest")
	}
	if got := wait.GetExecId(); got != exec.GetExecId() {
		t.Errorf("WaitProcess.ExecId = %q, want the exec %q Sync started", got, exec.GetExecId())
	}

	// A sync that FAILED in the guest must be an error: the caller's next step is
	// to kill the VM, and a lost page-cache write reported as success is exactly
	// the crash the sync exists to prevent.
	t.Run("non-zero exit is an error", func(t *testing.T) {
		bad := newTestAgent()
		bad.onWait = func(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
			return &agentgrpc.WaitProcessResponse{Status: 1}, nil
		}
		badPath, _ := startAgentMuxer(t, bad)
		badAgent := NewAgent(agentTestGuestPort)
		badMachine := &testMachine{vsockPath: badPath, network: testAttachment()}
		if err := badAgent.Sync(withAgentTimeout(t), badMachine); err == nil {
			t.Fatal("Sync with sync exiting 1 = nil error, want a refusal naming the exit status")
		}
	})
}

// TestAgentResumeSendsExactProvisionRPCSequence is the first blocker the
// design review found: a filesystem-only resume boots a FRESH VM whose fresh
// kata-agent has an empty
// sandbox/container map, so Resume must re-run the provisioning sequence — and
// NOT take the AlreadyExists shortcut a guest that already knew the sandbox would
// have allowed.
//
// The expected sequence is COMPUTED from Provision's own call log, so the two
// verbs cannot drift: a Resume that skips a step, adds one, or reorders them
// fails against a Provision that was just observed to do the right thing.
func TestAgentResumeSendsExactProvisionRPCSequence(t *testing.T) {
	spec := testGuestSpec()

	provisionStub := newTestAgent()
	provisionPath, _ := startAgentMuxer(t, provisionStub)
	if err := NewAgent(agentTestGuestPort).Provision(withAgentTimeout(t),
		&testMachine{vsockPath: provisionPath, network: testAttachment()}, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	provisionCalls := provisionStub.methods()

	resumeStub := newTestAgent()
	resumePath, _ := startAgentMuxer(t, resumeStub)
	if err := NewAgent(agentTestGuestPort).Resume(withAgentTimeout(t),
		&testMachine{vsockPath: resumePath, network: testAttachment()}, spec); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	resumeCalls := resumeStub.methods()
	if !reflect.DeepEqual(resumeCalls, provisionCalls) {
		t.Fatalf("Resume RPC sequence = %v, want Provision's exact %v: a fresh guest has no "+
			"process map, so resuming means provisioning it from scratch",
			resumeCalls, provisionCalls)
	}

	// The payload is Provision's too, not a look-alike: the real container must
	// still be built from the image config the caller supplied.
	provisionCreate := realContainerCreate(t, provisionStub)
	resumeCreate := realContainerCreate(t, resumeStub)
	if !reflect.DeepEqual(resumeCreate.GetOCI(), provisionCreate.GetOCI()) {
		t.Fatalf("Resume's real container OCI = %v, want Provision's %v",
			resumeCreate.GetOCI(), provisionCreate.GetOCI())
	}
	if got, want := resumeCreate.GetContainerId(), provisionCreate.GetContainerId(); got != want {
		t.Fatalf("Resume's real container id = %q, want Provision's %q", got, want)
	}
}

// TestAgentResumeRejectsAlreadyExists is the other half of the same blocker: an
// already-exists reply on a FRESH guest means the guest was NOT fresh (a retry
// against a live one, or a VM that was never stopped). Silently continuing would
// provision a container over a running sandbox's — the exact non-idempotency
// command.GuestAgent.Provision documents.
//
// AlreadyExists is delivered as a real gRPC status code, because that is what
// kata-agent sends for a duplicate container id.
func TestAgentResumeRejectsAlreadyExists(t *testing.T) {
	stub := newTestAgent()
	stub.onCreateCtr = func(context.Context, *agentgrpc.CreateContainerRequest) error {
		return status.Error(codes.AlreadyExists, "container already exists")
	}
	udsPath, _ := startAgentMuxer(t, stub)

	err := NewAgent(agentTestGuestPort).Resume(withAgentTimeout(t),
		&testMachine{vsockPath: udsPath, network: testAttachment()}, testGuestSpec())
	if err == nil {
		t.Fatal("Resume survived an AlreadyExists reply, want an error: the guest was not fresh, " +
			"so provisioning it again would overwrite a live container")
	}
	if !containsAlreadyExists(err) {
		t.Fatalf("Resume error = %v, want it to carry the guest's AlreadyExists status", err)
	}
}

// containsAlreadyExists reports whether err carries a gRPC AlreadyExists code
// anywhere in its chain. It is needed because the transport wraps the code with
// its own context, and errors.Is against a freshly built status error is
// status-specific in ways this assertion must not depend on.
func containsAlreadyExists(err error) bool {
	for err != nil {
		if s, ok := status.FromError(err); ok && s.Code() == codes.AlreadyExists {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

var _ command.GuestAgent = (*Agent)(nil)

// ==== from stdin_test.go ====
// The stdin verbs, exercised over a real muxer handshake and a real ttrpc
// server, exactly as the rest of this package's suite is (agent_test.go:26-32).
// Nothing in the path is mocked: what these tests prove is the payload the
// GUEST receives, which is the only part of stdin that can be wrong once the
// HTTP layer's ledger is right.
