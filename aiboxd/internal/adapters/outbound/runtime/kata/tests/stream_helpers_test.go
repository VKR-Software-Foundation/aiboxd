package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// streamScript feeds one stub stream. Its first read on EITHER stream waits
// until the other stream's first read has arrived too: the rendezvous is what
// makes concurrent reading observable without any timing. A reader that drains
// one stream to completion before touching the other blocks on its very first
// read, while two concurrent readers pass and receive the scripted chunks.
type streamScript struct {
	mu          sync.Mutex
	used        map[string]int
	firstStdout chan struct{}
	firstStderr chan struct{}
}

func newStreamScript() *streamScript {
	return &streamScript{
		used:        map[string]int{},
		firstStdout: make(chan struct{}),
		firstStderr: make(chan struct{}),
	}
}

// next returns the read number n for stream (0-based), data or EOF.
func (s *streamScript) next(ctx context.Context, stream string) ([]byte, bool) {
	s.mu.Lock()
	n := s.used[stream]
	s.used[stream] = n + 1
	s.mu.Unlock()

	if n == 0 {
		var mine, peer chan struct{}
		if stream == "stdout" {
			mine, peer = s.firstStdout, s.firstStderr
		} else {
			mine, peer = s.firstStderr, s.firstStdout
		}
		close(mine)
		select {
		case <-peer:
		case <-ctx.Done():
			return nil, false
		}
	}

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
// inside the handler: the first reads of the two streams rendezvous inside the
// script, so the adapter's concurrent readers are what unblock the streams.
func streamedAgent(t *testing.T, s *streamScript) (*guest.Agent, *testMachine, *testAgent) {
	t.Helper()
	stub := newTestAgent()
	stub.onStdout = func(ctx context.Context, _ *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		data, ok := s.next(ctx, "stdout")
		if !ok {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	stub.onStderr = func(ctx context.Context, _ *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		data, ok := s.next(ctx, "stderr")
		if !ok {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	return a, &testMachine{vsockPath: udsPath}, stub
}

// drain reads a stream channel to its close and returns the concatenation.
func drain(ch <-chan []byte) []byte {
	var out []byte
	for chunk := range ch {
		out = append(out, chunk...)
	}
	return out
}

// processStubControl holds the channels and counters a test needs to drive the
// WaitProcess/ReadStream interleaving explicitly.
type processStubControl struct {
	// startStdout/startStderr are closed by the stub when each first read
	// arrives, so the test can wait until both readers are parked.
	startStdout chan struct{}
	startStderr chan struct{}
	// releaseStdout/releaseStderr let the first read of each stream complete.
	releaseStdout chan struct{}
	releaseStderr chan struct{}

	mu               sync.Mutex
	startedReaders   int  // first reads that have begun (0..2)
	completedReaders int  // reads that have been RELEASED and returned (0..2)
	violations       int  // WaitProcess calls made with completedReaders != 2
	waitServed       bool // WaitProcess has been served at least once
}

// processNotFoundStub builds a stub and its control so a test can drive the
// interleaving explicitly.
func processNotFoundStub(t *testing.T) (*testAgent, *processStubControl) {
	t.Helper()
	stub := newTestAgent()
	ctl := &processStubControl{
		startStdout:   make(chan struct{}),
		startStderr:   make(chan struct{}),
		releaseStdout: make(chan struct{}),
		releaseStderr: make(chan struct{}),
	}

	firstRead := func(start, release chan struct{}, streamName string) func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		var once sync.Once
		var delivered bool
		var goneOnFirst bool
		return func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
			once.Do(func() {
				ctl.mu.Lock()
				ctl.startedReaders++
				ctl.mu.Unlock()
				close(start)
				// Park until the test releases this read. Nothing here depends
				// on timing: the release is the test's decision.
				<-release

				ctl.mu.Lock()
				ctl.completedReaders++
				goneOnFirst = ctl.waitServed
				ctl.mu.Unlock()
			})
			if goneOnFirst {
				// The guest dropped the process map entry with the wait.
				return nil, errors.New("process not found")
			}

			ctl.mu.Lock()
			gone := ctl.waitServed
			ctl.mu.Unlock()
			if gone {
				return nil, errors.New("process not found")
			}
			if streamName == "stdout" && !delivered {
				delivered = true
				return &agentgrpc.ReadStreamResponse{Data: []byte("early\n")}, nil
			}
			// EOF. The first empty answer ends the stream (readstream.ReadStreamChunks).
			return &agentgrpc.ReadStreamResponse{}, nil
		}
	}

	stub.onStdout = firstRead(ctl.startStdout, ctl.releaseStdout, "stdout")
	stub.onStderr = firstRead(ctl.startStderr, ctl.releaseStderr, "stderr")

	stub.onWait = func(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
		ctl.mu.Lock()
		if ctl.completedReaders != 2 {
			ctl.violations++
		}
		ctl.waitServed = true
		ctl.mu.Unlock()
		return &agentgrpc.WaitProcessResponse{Status: 0}, nil
	}
	return stub, ctl
}

// violationCount reads the recorded ordering violations.
func (c *processStubControl) violationCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.violations
}

// completedAtWait reads how many readers had completed when the wait ran.
func (c *processStubControl) completedAtWait() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.completedReaders
}

// awaitOrFail waits for done, failing after a bound. The bound only prevents a
// hang; it never decides a pass.
func awaitOrFail(t *testing.T, done <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(msg)
	}
}
