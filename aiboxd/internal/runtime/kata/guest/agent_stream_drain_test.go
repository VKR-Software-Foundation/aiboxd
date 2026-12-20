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

// This package's white-box tests are split by BEHAVIOUR, not by source file: the
// kata adapter's tests drive the agent muxer, the provisioning sequence and the
// stream/stdin callbacks through package-private constructors (newTestAgent,
// startAgentMuxer, newVirtualClock). Those are not a public surface worth
// exporting — exporting them would make the test scaffolding part of the
// adapter's API — so the tests that need them live beside the adapter in
// package guest, each file named for the behaviour it asserts.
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

// The drain ordering: a stream must read both channels to EOF before Wait, even when the guest removes the process.

// ==== from stream_order_test.go ====
// processNotFoundStub reproduces kata-agent 4.4.0's ordering defect from the
// other side of the wire.
//
// rpc.rs:704,713 `do_wait_process` calls `cleanup_process_stream()` and removes
// the entry from the process map. rpc.rs:817-845 `do_read_stream` then answers
// "process not found" for every read of that exec id. So: once WaitProcess has
// been served, every read of either stream fails.
//
// # The ordering is a handshake, not a sleep
//
// Each stream's FIRST read signals `started` and then BLOCKS on `release`, which
// only the test closes. So when the test calls Wait with the readers still
// parked, the adapter's readers are provably not done — `completedReaders` is 0
// — and nothing in this file depends on how fast the machine ran.
//
// The stub's WaitProcess handler RECORDS A VIOLATION if it is invoked while
// `completedReaders != 2`. That is the unconditional check:
//
//   - UNFIXED adapter — Wait issues WaitProcess immediately, synchronously, with
//     both reads parked, so the handler sees completedReaders == 0 and records
//     the violation. Wait then returns, and the test fails on the violation
//     whatever the timing did.
//   - FIXED adapter — Wait gates on readersDone first, so with the readers parked
//     it cannot reach WaitProcess at all; it returns the caller's ctx error and
//     the violation stays false.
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
			// EOF. The first empty answer ends the stream (readStreamChunks).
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

// ==== from waitready_test.go ====
// The suite below covers the one behaviour WaitReady is NAMED for: waiting.
//
// The defect it exists for, verbatim from the first real microVM run, after the
// guest had been proven healthy (vda/vdb enumerated, TUN/TAP up, vsock device
// notified, PF_VSOCK registered):
//
//	kata transport: vsock handshake failed: muxer closed the connection without
//	replying for guest port 1024
//
// The guest kernel log tail was still at 0.33s when that was printed. The guest
// was fine; the CLIENT gave up after a single attempt before kata-agent bound.
//
// None of these tests spend real time on the production budget. The dial and the
// clock are injected (Agent.dialFn / Agent.clock), so an attempt sequence and a
// backoff sequence are asserted as DATA. The only wall-clock assertions are upper
// bounds ("returned promptly"), never lower ones.

var _ command.ExecStreamer = (*Agent)(nil)

// TestStreamReaderStopsOnTheFirstEmptyResponse pins the EOF rule for the
// streaming path, which is the same rule Agent.Exec already follows.
//
// An empty response IS EOF (rpc.rs:817-895). A reader that treated it as "no data
// buffered right now" and looped would issue an unbounded number of reads; the
// stub here never returns anything but empty, so the read count is exactly the
// observation that distinguishes them. Two per stream is the correct answer: one
// read that returns the chunk, one that returns empty and ends it.
func TestStreamReaderStopsOnTheFirstEmptyResponse(t *testing.T) {
	stub := newTestAgent()
	var (
		mu          sync.Mutex
		stdoutReads int
		stderrReads int
	)
	stub.onStdout = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		stdoutReads++
		if stdoutReads == 1 {
			return &agentgrpc.ReadStreamResponse{Data: []byte("one\n")}, nil
		}
		return &agentgrpc.ReadStreamResponse{}, nil
	}
	stub.onStderr = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		stderrReads++
		if stderrReads == 1 {
			return &agentgrpc.ReadStreamResponse{Data: []byte("warn\n")}, nil
		}
		return &agentgrpc.ReadStreamResponse{}, nil
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/echo"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Drain both to close; if the reader retried empty responses, the channels
	// would never close and this fails on the deadline rather than hanging.
	done := make(chan struct{})
	go func() {
		defer close(done)
		drain(st.Stdout())
		drain(st.Stderr())
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("streams never closed after the empty response: the reader is retrying EOF " +
			"instead of stopping on it")
	}

	mu.Lock()
	defer mu.Unlock()
	const want = 2 // one data chunk, then the empty response that is EOF
	if stdoutReads != want {
		t.Fatalf("ReadStdout called %d times, want %d (data, then empty=EOF): a reader that "+
			"treats empty as retry never terminates", stdoutReads, want)
	}
	if stderrReads != want {
		t.Fatalf("ReadStderr called %d times, want %d (data, then empty=EOF)", stderrReads, want)
	}
}

// TestStreamNoReadFollowsTheEmptyResponse is the direct form of the rule: the
// stub answers empty on the FIRST read, so the reader must issue exactly one
// read per stream and then stop. Any second read is a read after an empty
// response, which the guest semantics forbid.
func TestStreamNoReadFollowsTheEmptyResponse(t *testing.T) {
	stub := newTestAgent() // every read is empty, i.e. immediate EOF on both streams
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/true"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		drain(st.Stdout())
		drain(st.Stderr())
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a stream whose first read is empty never closed")
	}

	counts := map[string]int{}
	for _, method := range stub.methods() {
		counts[method]++
	}
	if counts["ReadStdout"] != 1 {
		t.Fatalf("ReadStdout called %d times, want exactly 1 (the empty response is EOF; a "+
			"second read follows an EOF)", counts["ReadStdout"])
	}
	if counts["ReadStderr"] != 1 {
		t.Fatalf("ReadStderr called %d times, want exactly 1 (the empty response is EOF)", counts["ReadStderr"])
	}
}

// TestStreamWaitDoesNotDropOutputWhenTheGuestRemovesTheProcess is the
// regression test for the lost-output defect.
//
// The HTTP layer issues Wait concurrently with the readers
// (handlers_command.go: the waiter is its own goroutine), so the guest can serve
// WaitProcess — and drop the process — before the first ReadStdout. On the
// unfixed adapter that read then failed, read() swallowed the error, the channels
// closed exactly as at a clean EOF, Wait reported status 0, and the caller got
// exit=0 with no output at all.
//
// The fix is the non-streaming Exec's order (the Exec func in agent_exec.go:
// readBoth, then WaitProcess): read both streams
// to EOF BEFORE WaitProcess.
//
// # Why the two Wail calls
//
// Wait is called SYNCHRONOUSLY, in the test goroutine, twice:
//
//  1. With both readers parked and a SHORT deadline. On the unfixed adapter this
//     call reaches the guest with completedReaders == 0 and the stub records the
//     violation; on the fixed adapter it cannot reach the guest and returns the
//     deadline. Either way it returns without the test destructuring a race.
//  2. After the readers are released and drained, with a fresh deadline. Now the
//     code exists, so the fixed adapter returns it — and this call asserts the
//     successful path, including that WaitProcess saw completedReaders == 2.
func TestStreamWaitDoesNotDropOutputWhenTheGuestRemovesTheProcess(t *testing.T) {
	stub, ctl := processNotFoundStub(t)
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	startCtx := withAgentTimeout(t)
	st, err := a.Start(startCtx, m, command.Command{Path: "/bin/echo"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Start launches the readers. Wait until BOTH first reads have arrived and
	// parked on their release channel: from here the readers are provably not
	// done, without any sleep.
	awaitOrFail(t, ctl.startStdout, "the stdout reader never took its first read")
	awaitOrFail(t, ctl.startStderr, "the stderr reader never took its first read")

	// (1) Wait while the readers are parked and NOT released. The unfixed
	// adapter answers here; the fixed one cannot, and gives up on the deadline.
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelShort()
	_, err = st.Wait(shortCtx)

	// The assertion that does not depend on which branch returned: WaitProcess
	// was never served while the readers were mid-flight.
	if got := ctl.violationCount(); got != 0 {
		t.Fatalf("%d WaitProcess call(s) were served while %d/2 readers had completed; the "+
			"non-streaming Exec reads both streams to EOF first (the Exec func in agent_exec.go) and the "+
			"streamer must too", got, ctl.completedAtWait())
	}
	if err == nil {
		t.Fatalf("Wait returned a code while both readers were parked; the exit code must " +
			"come only after the output is complete")
	}
	if errors.Is(err, ErrStreamReadFailed) {
		t.Fatalf("Wait = %v: a caller deadline is not a lost stream", err)
	}

	// (2) Release the readers and drain. The fixed adapter's Wait has already
	// returned; the readers now deliver the chunk and reach EOF.
	close(ctl.releaseStdout)
	close(ctl.releaseStderr)

	var stdout []byte
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		stdout = drain(st.Stdout())
		drain(st.Stderr())
	}()
	awaitOrFail(t, readDone, "streams never reached EOF")

	// The success path: a fresh Wait now returns the code, and WaitProcess must
	// have seen both readers complete.
	ctx := withAgentTimeout(t)
	res, err := st.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait after the readers drained: %v", err)
	}
	if got := ctl.violationCount(); got != 0 {
		t.Fatalf("%d WaitProcess call(s) were served before both readers completed", got)
	}
	if string(stdout) != "early\n" {
		t.Fatalf("stdout = %q, want %q: output was lost because WaitProcess ran before the "+
			"readers reached EOF and the guest removed the process map entry",
			stdout, "early\n")
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", res.ExitCode)
	}
}
