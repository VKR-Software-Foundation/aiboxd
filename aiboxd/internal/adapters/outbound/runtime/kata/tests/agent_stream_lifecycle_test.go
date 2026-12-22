package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// Stream lifecycle: delivery, EOF, Wait's exit code, Close and Cancel idempotence and race-freedom.

// TestStreamDeliversStdoutAndStderrConcurrently is the anti-starvation test.
//
// The script makes stdout write TWO chunks and stderr ONE, and its FIRST read on
// each stream waits until the other stream's first read has arrived. If the
// adapter drained one stream to completion before starting the other, that very
// first read would block forever; only concurrent readers unblock the
// rendezvous and finish. The assertion is therefore about completion and
// content, not about the scheduler-dependent order in which consumer goroutines
// happen to observe the chunks.
func TestStreamDeliversStdoutAndStderrConcurrently(t *testing.T) {
	script := newStreamScript()
	a, m, _ := streamedAgent(t, script)

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/sh"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	outDone := make(chan []byte, 1)
	errDone := make(chan []byte, 1)
	go func() { outDone <- drain(st.Stdout()) }()
	go func() { errDone <- drain(st.Stderr()) }()

	var stdout, stderr []byte
	for i := 0; i < 2; i++ {
		select {
		case stdout = <-outDone:
			outDone = nil
		case stderr = <-errDone:
			errDone = nil
		case <-time.After(10 * time.Second):
			t.Fatal("streams did not reach EOF; the stub's first reads rendezvous, so one " +
				"stream was drained instead of both being read concurrently")
		}
	}

	if string(stdout) != "out-0\nout-1\n" {
		t.Fatalf("stdout = %q, want both chunks %q", stdout, "out-0\nout-1\n")
	}
	if string(stderr) != "err-0\n" {
		t.Fatalf("stderr = %q, want %q", stderr, "err-0\n")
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
			a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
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
	stub := newTestAgent()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var (
		arrivedMu sync.Mutex
		arrived   int
	)
	bothReading := make(chan struct{})
	park := func(ctx context.Context, _ *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		arrivedMu.Lock()
		arrived++
		if arrived == 2 {
			close(bothReading)
		}
		arrivedMu.Unlock()
		select {
		case <-release:
			return &agentgrpc.ReadStreamResponse{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	stub.onStdout = park
	stub.onStderr = park

	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	st, err := a.Start(ctx, m, command.Command{Path: "/bin/sleep"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Wait until both readers are parked inside the stub, so Close happens while
	// both reads are in flight. No sleep is needed to reach that state.
	awaitOrFail(t, bothReading, "both stream readers never reached the stub")

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Draining to closure is the deterministic point at which both readers have
	// stopped; the recorded RPC set is final after it.
	outDone := make(chan struct{})
	errDone := make(chan struct{})
	go func() { drain(st.Stdout()); close(outDone) }()
	go func() { drain(st.Stderr()); close(errDone) }()
	awaitOrFail(t, outDone, "stdout did not close after Close")
	awaitOrFail(t, errDone, "stderr did not close after Close")

	methods := stub.methods()
	if len(methods) == 0 || methods[0] != "ExecProcess" {
		t.Fatalf("RPCs after Start+Close = %v, want ExecProcess first", methods)
	}
	forbidden := map[string]bool{
		"SignalProcess":    true,
		"DestroySandbox":   true,
		"RemoveContainer":  true,
		"DestroyContainer": true,
	}
	for _, method := range methods {
		if forbidden[method] {
			t.Fatalf("Close sent %s; cancelling a reader must not kill the guest process (calls=%v)",
				method, methods)
		}
		switch method {
		case "ExecProcess", "ReadStdout", "ReadStderr":
		default:
			t.Fatalf("Close sent %s; closing a stream may only drop the connection, not issue "+
				"another guest RPC (calls=%v)", method, methods)
		}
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
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseReads := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseReads)

	var (
		arrivedMu sync.Mutex
		arrived   int
	)
	bothReading := make(chan struct{})
	park := func(ctx context.Context, _ *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		arrivedMu.Lock()
		arrived++
		if arrived == 2 {
			close(bothReading)
		}
		arrivedMu.Unlock()
		select {
		case <-release:
			return &agentgrpc.ReadStreamResponse{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	stub.onStdout = park
	stub.onStderr = park

	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath}

	startCtx, cancelStart := context.WithCancel(context.Background())
	st, err := a.Start(startCtx, m, command.Command{Path: "/bin/sleep"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Wait until both readers are live inside the stub, then disconnect. The
	// rendezvous replaces the old sleep: the cancellation happens while the
	// reads are definitely in flight.
	awaitOrFail(t, bothReading, "the stream readers never reached the stub")
	cancelStart()
	releaseReads()

	// Draining to closure finishes the readers, so any wrong implementation that
	// derived them from Start's context has already surfaced its failure.
	outDone := make(chan struct{})
	errDone := make(chan struct{})
	go func() { drain(st.Stdout()); close(outDone) }()
	go func() { drain(st.Stderr()); close(errDone) }()
	awaitOrFail(t, outDone, "stdout did not close after the reads were released")
	awaitOrFail(t, errDone, "stderr did not close after the reads were released")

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
// race on s.closeErr. This test reports exactly that.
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
	waitArrived := make(chan struct{})
	var waitOnce sync.Once
	stub.onWait = func(ctx context.Context, _ *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
		waitOnce.Do(func() { close(waitArrived) })
		select {
		case <-release:
			return &agentgrpc.WaitProcessResponse{Status: 3}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	t.Cleanup(func() { close(release) })

	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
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
	// Wait until Wait is actually parked in the stub, then close underneath it.
	awaitOrFail(t, waitArrived, "Wait never reached the stub")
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
	stub.onStdout = func(ctx context.Context, _ *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		data, ok := script.next(ctx, "stdout")
		if !ok {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	stub.onStderr = func(ctx context.Context, _ *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		data, ok := script.next(ctx, "stderr")
		if !ok {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	udsPath, accepted := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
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
