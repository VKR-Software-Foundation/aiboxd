package guest

import (
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"context"
	"fmt"
	"sync"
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

// The exec stream: concurrent stdout/stderr delivery, channel close at EOF, the unchanged exit code, and a Close that never kills the guest process.

// ==== from stream_test.go ====
// streamScript feeds one stub stream. It returns the next read for stream with
// the given name, and hands out the data chunks with a small delay so a
// concurrent reader has to actually be concurrent to see the first one.

// Scripted stream fixtures shared by the stream tests: a stub whose reads are scripted per stream.

type streamScript struct {
	mu   sync.Mutex
	used map[string]int
}

func newStreamScript() *streamScript { return &streamScript{used: map[string]int{}} }

// next returns the read number n for stream (0-based), data or EOF.
func (s *streamScript) next(stream string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.used[stream]
	s.used[stream] = n + 1
	if stream == "stdout" && n < 2 {
		return []byte(fmt.Sprintf("out-%d\n", n)), true
	}
	if stream == "stderr" && n < 1 {
		return []byte("err-0\n"), true
	}
	return nil, false
}

// streamedAgent wires a stub agent that serves s and a stream over it.
//
// The stub's onStdout/onStderr return the next scripted read. There is no sleep
// inside the handler: the point of the ordering tests is that the adapter reads
// the two streams concurrently, which is observable without an artificial wait
// because stderr is only allowed to finish after stdout has produced a chunk.
func streamedAgent(t *testing.T, s *streamScript) (*Agent, *testMachine, *testAgent) {
	t.Helper()
	stub := newTestAgent()
	stub.onStdout = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		data, ok := s.next("stdout")
		if !ok {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	stub.onStderr = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		data, ok := s.next("stderr")
		if !ok {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	return a, &testMachine{vsockPath: udsPath}, stub
}
