package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
)

// The explicit kill verb: SignalProcess with the command's container/exec keys
// and the caller's signal, an empty exec id refused before dialling, and the
// explicit signal passed through unmodified.

// TestKillSendsSignalProcess pins the request the guest receives: the one
// container, the exec id the command was bound to, and the signal number.
//
// MUTATION this turns red: dropping ContainerId, ExecId or Signal from the
// SignalProcessRequest, or calling any other RPC.
func TestKillSendsSignalProcess(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath}

	if err := a.Signal(withAgentTimeout(t), m, "exec-7", 9); err != nil {
		t.Fatalf("Signal: %v", err)
	}

	req, ok := stub.last(t, "SignalProcess").(*agentgrpc.SignalProcessRequest)
	if !ok {
		t.Fatal("guest did not receive a SignalProcessRequest")
	}
	if got := req.GetContainerId(); got != containerID {
		t.Errorf("ContainerId = %q, want %q (the one real container)", got, containerID)
	}
	if got := req.GetExecId(); got != "exec-7" {
		t.Errorf("ExecId = %q, want %q: the key the command is bound to", got, "exec-7")
	}
	if got := req.GetSignal(); got != 9 {
		t.Errorf("Signal = %d, want 9", got)
	}
	if methods := stub.methods(); len(methods) != 1 || methods[0] != "SignalProcess" {
		t.Fatalf("guest received %v, want exactly one SignalProcess", methods)
	}
}

// TestKillRefusesEmptyExecID: kata treats an empty ExecId on SignalProcess as
// "every process including descendants" (agent.pb.go:369-372), so an empty id
// must be refused BEFORE the dial: zero connections and zero RPCs.
//
// MUTATION this turns red: removing the execID == "" guard, which would signal
// every process in the container.
func TestKillRefusesEmptyExecID(t *testing.T) {
	stub := newTestAgent()
	udsPath, accepted := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath}

	if err := a.Signal(withAgentTimeout(t), m, "", 15); err == nil {
		t.Fatal("Signal with an empty exec id = nil error")
	}
	if got := accepted(); got != 0 {
		t.Fatalf("the muxer accepted %d connections for an empty exec id, want 0", got)
	}
	if methods := stub.methods(); len(methods) != 0 {
		t.Fatalf("guest received %v for an empty exec id, want nothing", methods)
	}
}

// TestKillPassesExplicitSignalThrough: the signal number is the caller's, not a
// hardcoded SIGTERM. Sending 9 must put 9 on the wire.
func TestKillPassesExplicitSignalThrough(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath}

	if err := a.Signal(withAgentTimeout(t), m, "exec-9", 15); err != nil {
		t.Fatalf("Signal(15): %v", err)
	}
	if err := a.Signal(withAgentTimeout(t), m, "exec-9", 9); err != nil {
		t.Fatalf("Signal(9): %v", err)
	}
	req, ok := stub.last(t, "SignalProcess").(*agentgrpc.SignalProcessRequest)
	if !ok {
		t.Fatal("guest did not receive a SignalProcessRequest")
	}
	if got := req.GetSignal(); got != 9 {
		t.Fatalf("Signal = %d, want the explicit 9 the caller passed", got)
	}
}

// TestKillSurfacesTheGuestsError: a refused signal must not be reported as
// success; the route maps a failure to a refusal rather than a 200.
func TestKillSurfacesTheGuestsError(t *testing.T) {
	stub := newTestAgent()
	stub.onSignal = func(context.Context, *agentgrpc.SignalProcessRequest) error {
		return errors.New("no such process")
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath}

	if err := a.Signal(withAgentTimeout(t), m, "exec-11", 15); err == nil {
		t.Fatal("Signal = nil error although the guest refused")
	}
}

var _ command.ProcessSignaller = (*guest.Agent)(nil)
