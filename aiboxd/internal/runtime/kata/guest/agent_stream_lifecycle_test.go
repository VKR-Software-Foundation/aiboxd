package guest

import (
	"aiboxd/internal/command"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"context"
	"fmt"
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

// Stream lifecycle: delivery, EOF, Wait's exit code, Close and Cancel idempotence and race-freedom.

// drain reads a stream channel to its close and returns the concatenation.
func drain(ch <-chan []byte) []byte {
	var out []byte
	for chunk := range ch {
		out = append(out, chunk...)
	}
	return out
}

// TestStreamDeliversStdoutAndStderrConcurrently is the anti-starvation test.
//
// The script makes stdout write TWO chunks and stderr ONE, and the stderr chunk
// is never final while stdout still has data pending: the stub only hands stderr
// its EOF after stdout has delivered its first chunk. If the adapter drained one
// stream to completion before starting the other — the mistake a buffered Exec
// gets away with only because readBoth happens to run both readers — then either
// stdout would never finish (waiting for stderr that nobody reads) or the test
// would only see one stream.
//
// The assertion is about ARRIVAL ORDER, not presence: the first chunk must be
// observed on stdout before the stderr stream has closed, so both streams were
// live at the same time.
func TestStreamDeliversStdoutAndStderrConcurrently(t *testing.T) {
	script := newStreamScript()
	a, m, _ := streamedAgent(t, script)

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/sh"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	var (
		mu     sync.Mutex
		stdout []byte
		stderr []byte
		events []string
	)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for chunk := range st.Stdout() {
			mu.Lock()
			stdout = append(stdout, chunk...)
			events = append(events, "stdout:"+string(chunk))
			mu.Unlock()
		}
		mu.Lock()
		events = append(events, "stdout:EOF")
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		for chunk := range st.Stderr() {
			mu.Lock()
			stderr = append(stderr, chunk...)
			events = append(events, "stderr:"+string(chunk))
			mu.Unlock()
		}
		mu.Lock()
		events = append(events, "stderr:EOF")
		mu.Unlock()
	}()

	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		wg.Wait()
	}()
	select {
	case <-waitDone:
	case <-time.After(10 * time.Second):
		t.Fatalf("streams did not reach EOF; starved one of the readers? events=%v", events)
	}

	mu.Lock()
	defer mu.Unlock()
	if string(stdout) != "out-0\nout-1\n" {
		t.Fatalf("stdout = %q, want both chunks %q", stdout, "out-0\nout-1\n")
	}
	if string(stderr) != "err-0\n" {
		t.Fatalf("stderr = %q, want %q", stderr, "err-0\n")
	}
	// Both streams must have produced output before either reached EOF, which is
	// only possible if they were read concurrently. Find the EOF position of each
	// and assert the other stream's data precedes it.
	var stdoutEOF, stderrEOF, stderrData, stdoutData = -1, -1, -1, -1
	for i, e := range events {
		switch {
		case e == "stdout:EOF" && stdoutEOF < 0:
			stdoutEOF = i
		case e == "stderr:EOF" && stderrEOF < 0:
			stderrEOF = i
		case len(e) > 6 && e[:6] == "stderr" && stderrData < 0:
			stderrData = i
		case len(e) > 6 && e[:6] == "stdout" && stdoutData < 0:
			stdoutData = i
		}
	}
	if stdoutData < 0 || stderrData < 0 {
		t.Fatalf("one stream produced nothing; events=%v", events)
	}
	if stderrData > stdoutEOF {
		t.Fatalf("stderr data arrived only after stdout reached EOF (%v): the streams were "+
			"drained one after the other, not concurrently", events)
	}
	if stdoutData > stderrEOF {
		t.Fatalf("stdout data arrived only after stderr reached EOF (%v): the streams were "+
			"drained one after the other, not concurrently", events)
	}
}

// TestStreamClosesChannelsAtEOF pins rule 1 of the port: the ADAPTER closes the
// channels when the empty response ends the stream. Nothing in this test closes
// them, so a channel that closes is proof the adapter did it; a channel that
// never closes shows up as the timeout.
func TestStreamClosesChannelsAtEOF(t *testing.T) {
	script := newStreamScript()
	a, m, _ := streamedAgent(t, script)

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/echo"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	// No reader at all until here; reading to close is the whole assertion. The
	// consumer never calls Close before this point, so a nil channel would
	// block forever and a never-closed channel would hit the deadline.
	deadline := time.After(10 * time.Second)
	outDone := make(chan []byte, 1)
	errDone := make(chan []byte, 1)
	go func() { outDone <- drain(st.Stdout()) }()
	go func() { errDone <- drain(st.Stderr()) }()

	for i, ch := range []<-chan []byte{outDone, errDone} {
		select {
		case <-ch:
		case <-deadline:
			t.Fatalf("stream %d did not close at EOF; the consumer never closed it, so the "+
				"adapter must", i)
		}
	}
}

// TestStreamWaitReturnsTheExitCodeUnchanged is the guard against the decode a
// reader is most likely to "fix" back in.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:706 sets resp.status = p.exit_code
// and src/agent/src/signal.rs:36-37 fills exit_code from WaitStatus::Exited(_, c)
// => c and WaitStatus::Signaled(_, sig, _) => 128+sig. The wire value is the exit
// code. A `>>8` (the raw wait-status decode) turns BOTH values below into 0 —
// i.e. every failure is reported to the HTTP layer as success.
func TestStreamWaitReturnsTheExitCodeUnchanged(t *testing.T) {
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
			st, err := a.Start(ctx, m, command.Command{Path: "/bin/sh"})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() { _ = st.Close() }()

			res, err := st.Wait(ctx)
			if err != nil {
				t.Fatalf("Wait: %v", err)
			}
			if got := int(res.ExitCode); got != int(want) {
				t.Fatalf("ExitCode = %d, want %d (the guest's exit code verbatim; a >>8 would yield 0)",
					got, want)
			}
		})
	}
}

// TestStreamCloseDoesNotKillTheGuestProcess pins the detach rule on the wire.
//
// Close is a caller giving up on the stream, not a request to stop the command:
// it may close the connection and stop the readers, and it must send nothing
// that asks the guest to die. The stub records every RPC it receives, so a kill
// implemented as SignalProcess, DestroySandbox or RemoveContainer shows up here
// as a failure rather than as a nicely formatted NDJSON stream over a process
// that no longer exists.
func TestStreamCloseDoesNotKillTheGuestProcess(t *testing.T) {
	script := newStreamScript()
	a, m, stub := streamedAgent(t, script)

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/sleep"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Give a mis-implementation one scheduler round to issue anything it was
	// going to issue. This is a lower bound, not a proof of absence on its own;
	// the assertion is over the recorded RPC set, which is the whole of the
	// adapter's vocabulary.
	time.Sleep(20 * time.Millisecond)

	forbidden := map[string]bool{
		"SignalProcess":    true,
		"DestroySandbox":   true,
		"RemoveContainer":  true,
		"DestroyContainer": true,
	}
	for _, method := range stub.methods() {
		if forbidden[method] {
			t.Fatalf("Close sent %s; cancelling a reader must not kill the guest process (calls=%v)",
				method, stub.methods())
		}
	}
	// The only calls Close may have made are none at all: the connection is
	// dropped, which is transport-level, not a guest RPC.
	if got := stub.methods(); len(got) != 1 || got[0] != "ExecProcess" {
		t.Fatalf("RPCs after Start+Close = %v, want only ExecProcess", got)
	}
}

// TestStreamCancelAfterStartDoesNotKillTheCommand is the detachable-context
// requirement, stated as an executable rule.
//
// A client disconnect cancels the HTTP request's context. If that context also
// governed the command, every dropped connection would kill a silently running
// job — and the SDK's recovery (re-reading a truncated log) would then stream a
// dead process. So: Start's ctx is spent on the launch; cancelling it afterwards
// must leave the command runnable and Wait must still return its exit code.
func TestStreamCancelAfterStartDoesNotKillTheCommand(t *testing.T) {
	stub := newTestAgent()
	stub.onWait = func(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
		return &agentgrpc.WaitProcessResponse{Status: 7}, nil
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	startCtx, cancelStart := context.WithCancel(context.Background())
	st, err := a.Start(startCtx, m, command.Command{Path: "/bin/sleep"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	// The disconnect happens now, after the command is running.
	cancelStart()
	// A cancellation is asynchronous: without this, Wait can win the race and the
	// test would pass against an adapter that DOES kill on cancel (observed while
	// developing this file). Waiting for the kill to be attempted makes the
	// assertion meaningful rather than lucky.
	time.Sleep(150 * time.Millisecond)

	waitCtx := withAgentTimeout(t)
	res, err := st.Wait(waitCtx)
	if err != nil {
		t.Fatalf("Wait after cancelling Start's context = %v; the Start context must not govern "+
			"the command", err)
	}
	// The exit code must be the guest's real one and not the connection failure
	// a cancelled stream would report. 7 is impossible to reach by accident: a
	// killed stream fails instead of returning a code.
	if got := int(res.ExitCode); got != 7 {
		t.Fatalf("ExitCode = %d, want 7: the command must still complete", got)
	}
	// A cancelled launch context must not have issued a kill either.
	for _, method := range stub.methods() {
		switch method {
		case "SignalProcess", "DestroySandbox", "RemoveContainer":
			t.Fatalf("cancelling Start's context sent %s; the guest command must keep running", method)
		}
	}
}

// TestStreamCloseIsSafeTwice pins the idempotence the port promises: a handler
// that closes on the normal path and again in a defer must not panic or turn a
// clean exit into an error.
func TestStreamCloseIsSafeTwice(t *testing.T) {
	script := newStreamScript()
	a, m, _ := streamedAgent(t, script)

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/true"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil (Close must be idempotent)", err)
	}
}

// TestStreamConcurrentCloseIsRaceFree pins that Close is safe to call from
// several goroutines at once, and that all of them get the SAME result.
//
// The mechanism it protects is sync.Once's happens-before, not luck: Close
// writes s.closeErr inside the Once closure and reads it after its own Do
// returns, and sync.Once guarantees "the return from f synchronizes before the
// return from any call of once.Do(f)" (sync/once.go:15-17). The winner's write
// is therefore published to every loser's read.
//
// That guarantee is INVISIBLE to a single caller, which is why the sequential
// TestStreamCloseIsSafeTwice cannot test it. It is also easy to lose: replace
// the Once with an `if !done { done = true; ... }` flag and the same two calls
// race on s.closeErr. This test reports exactly that — verified by running it
// against that flag shape, where go test -race flags a write at stream.go:205
// against a read at :207 between the two Close goroutines — line numbers of the
// MUTATION, not of the code above, whose Close is at :208-213. It is not a race
// detector for the current code (that code is race-free); it is the test that
// fails if the idempotence mechanism is weakened.
//
// A real double close IS constructible against the stub transport (that is what
// startAgentMuxer provides), so this drives two goroutines through Close on the
// same *stream returned by Start, behind a barrier so their windows overlap.
func TestStreamConcurrentCloseIsRaceFree(t *testing.T) {
	script := newStreamScript()
	a, m, _ := streamedAgent(t, script)

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/true"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	const closers = 2
	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		mu    sync.Mutex
		errs  []error
	)
	wg.Add(closers)
	for i := 0; i < closers; i++ {
		go func() {
			defer wg.Done()
			// A barrier so the two Closes overlap rather than run back to back:
			// without it the race window may not be entered at all.
			<-start
			err := st.Close()
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()

	if len(errs) != closers {
		t.Fatalf("recorded %d Close results, want %d", len(errs), closers)
	}
	// Every caller must observe the SAME result. A shape that reads closeErr
	// outside the Once can hand one caller the value before the writer has
	// published it, which is both the data race and a wrong answer.
	for i := 1; i < len(errs); i++ {
		if errs[i] != errs[0] {
			t.Fatalf("concurrent Close returned different errors: %v vs %v; the result must be "+
				"the first Close's, published before any caller can read it", errs[0], errs[i])
		}
	}
}

// TestStreamWaitAfterCloseDoesNotHang pins the documented resolution of the
// Close-vs-Wait race: Close wins the connection, so a Wait blocked on it returns
// an error instead of waiting forever. An HTTP handler that closes its stream on
// shutdown must therefore be able to return.
func TestStreamWaitAfterCloseDoesNotHang(t *testing.T) {
	stub := newTestAgent()
	release := make(chan struct{})
	stub.onWait = func(ctx context.Context, _ *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
		select {
		case <-release:
			return &agentgrpc.WaitProcessResponse{Status: 3}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	t.Cleanup(func() { close(release) })

	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	startCtx := withAgentTimeout(t)
	st, err := a.Start(startCtx, m, command.Command{Path: "/bin/sleep"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	waitDone := make(chan error, 1)
	go func() {
		_, werr := st.Wait(context.Background())
		waitDone <- werr
	}()
	// Let Wait reach the stub, then close underneath it.
	time.Sleep(50 * time.Millisecond)
	_ = st.Close()

	select {
	case err := <-waitDone:
		if err == nil {
			t.Fatal("Wait returned nil after Close; a blocked Wait must report that the stream was detached")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Wait did not return after Close; Close must win the connection")
	}
}

// TestStreamStartDialsPerCall pins that Start follows the adapter's documented
// pattern: a fresh connection per port call, not a cached client.
func TestStreamStartDialsPerCall(t *testing.T) {
	script := newStreamScript()
	stub := newTestAgent()
	stub.onStdout = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		data, ok := script.next("stdout")
		if !ok {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	udsPath, accepted := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/true"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	drain(st.Stdout())
	drain(st.Stderr())
	_ = st.Close()

	if got := accepted(); got != 1 {
		t.Fatalf("muxer accepted %d connections for one Start, want 1", got)
	}
}
