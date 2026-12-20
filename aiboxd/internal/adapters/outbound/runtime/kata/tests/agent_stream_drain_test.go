package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// The drain ordering: a stream must read both channels to EOF before Wait, even when the guest removes the process.

var _ command.ExecStreamer = (*guest.Agent)(nil)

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
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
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
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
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
// The HTTP layer issues Wait concurrently with the readers, so the guest can
// serve WaitProcess — and drop the process — before the first ReadStdout. On the
// unfixed adapter that read then failed, read() swallowed the error, the channels
// closed exactly as at a clean EOF, Wait reported status 0, and the caller got
// exit=0 with no output at all.
//
// The fix is the non-streaming Exec's order: read both streams to EOF BEFORE
// WaitProcess.
//
// # Why the two Wait calls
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
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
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
			"non-streaming Exec reads both streams to EOF first and the streamer must too",
			got, ctl.completedAtWait())
	}
	if err == nil {
		t.Fatalf("Wait returned a code while both readers were parked; the exit code must " +
			"come only after the output is complete")
	}
	if errors.Is(err, guest.ErrStreamReadFailed) {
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
