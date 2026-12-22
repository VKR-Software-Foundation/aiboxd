package tests

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/adapters/outbound/runtime/kata"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// failAfterWriter is an http.ResponseWriter that accepts n Writes and then
// returns an error, exactly as a socket write does once the peer is gone.
type failAfterWriter struct {
	mu        sync.Mutex
	header    http.Header
	buf       bytes.Buffer
	okWrites  int
	remaining int
}

func (w *failAfterWriter) Header() http.Header { return w.header }
func (w *failAfterWriter) WriteHeader(int)     {}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.remaining <= 0 {
		return 0, errors.New("write: broken pipe")
	}
	w.remaining--
	n, err := w.buf.Write(p)
	w.okWrites++
	return n, err
}

func (w *failAfterWriter) Flush() {}

func (w *failAfterWriter) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// signalDeadlineContext reports DeadlineExceeded from a channel the test closes
// only after Drain has begun waiting, keeping the deadline assertion without a
// wall-clock timeout. entered closes when Drain evaluates ctx.Done() in its
// select.
type signalDeadlineContext struct {
	context.Context
	done      chan struct{}
	entered   chan struct{}
	doneOnce  sync.Once
	enterOnce sync.Once
}

func newSignalDeadlineContext() *signalDeadlineContext {
	return &signalDeadlineContext{
		Context: context.Background(),
		done:    make(chan struct{}),
		entered: make(chan struct{}),
	}
}

func (c *signalDeadlineContext) Done() <-chan struct{} {
	c.enterOnce.Do(func() { close(c.entered) })
	return c.done
}

func (c *signalDeadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *signalDeadlineContext) expire() { c.doneOnce.Do(func() { close(c.done) }) }

// failOnDrainStreamer is the fake's streamer with a Wait that answers only when
// the test releases it, and with handshakes that locate the handler precisely:
//
//   - drainEntered is closed once the FIRST chunk has been consumed by the
//     handler. With a writer that fails on that record, consuming it is what
//     sends the handler into detachRest, so the signal means "the drain has
//     begun" without polling the registry.
//   - chunkDrained is closed once detachRest has taken a chunk of its own, i.e.
//     the handler is inside detachRest's loop with `done` still open. Failing the
//     Wait after this point is what makes the in-loop `case c, ok := <-done` the
//     arm that receives the closed channel.
type failOnDrainStreamer struct {
	inner        command.ExecStreamer
	release      <-chan struct{}
	drainEntered chan struct{}
	chunkDrained chan struct{}
}

func (s *failOnDrainStreamer) Start(ctx context.Context, m sandbox.Machine, c command.Command) (command.ExecStream, error) {
	inner, err := s.inner.Start(ctx, m, c)
	if err != nil {
		return nil, err
	}
	out := make(chan []byte)
	go func() {
		defer close(out)
		sent := 0
		for chunk := range inner.Stdout() {
			// The concatenation is not available, so the CHUNK COUNT is the
			// handshake: the handler takes chunks in order, one at a time.
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
			sent++
			switch sent {
			case 1:
				close(s.drainEntered)
			case 2:
				close(s.chunkDrained)
			}
		}
	}()
	return &failOnDrainStream{inner: inner, release: s.release, stdout: out}, nil
}

type failOnDrainStream struct {
	inner   command.ExecStream
	release <-chan struct{}
	stdout  <-chan []byte
}

func (s *failOnDrainStream) Stdout() <-chan []byte { return s.stdout }
func (s *failOnDrainStream) Stderr() <-chan []byte { return s.inner.Stderr() }

func (s *failOnDrainStream) ContainerID() string { return s.inner.ContainerID() }
func (s *failOnDrainStream) ExecID() string      { return s.inner.ExecID() }

func (s *failOnDrainStream) Close() error { return s.inner.Close() }

func (s *failOnDrainStream) Wait(ctx context.Context) (command.ExecResult, error) {
	select {
	case <-s.release:
		return command.ExecResult{}, kata.ErrStreamReadFailed
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
}

// TestDetachedDrainRecordsAFailedWaitAsTheOutcome: a Wait that fails while the
// handler is collecting a stream whose client is gone must still give the record
// a terminal outcome, or the finish marker hides the failure behind a 409.
func TestDetachedDrainRecordsAFailedWaitAsTheOutcome(t *testing.T) {
	h := newHarness(t)
	sb := h.create(t, "drain-failed")
	sessionID := sb.Session.ID

	// Three chunks: the first is written (and fails), the second is what
	// detachRest takes while `done` is open, and the third keeps the drain from
	// finishing before the failure is published.
	h.stream.SetChunks([]byte("one\n"), []byte("two\n"), []byte("three\n"))

	release := make(chan struct{})
	drainEntered := make(chan struct{})
	chunkDrained := make(chan struct{})
	deps := command.Deps{
		Deps: sandbox.Deps{
			Runtime:   h.runtime,
			Network:   fake.NewNetwork(h.rec),
			Artifacts: h.artifacts,
			IDs:       fake.NewIDs(),
			Machines:  h.machines,
			Locks:     h.locks,
			Sandboxes: h.repo,
		},
		Control: h.agent,
		Stream: &failOnDrainStreamer{
			inner:        h.stream,
			release:      release,
			drainEntered: drainEntered,
			chunkDrained: chunkDrained,
		},
	}
	deps.GuestAgent = deps.Control
	h.srv.SetCommandRunner(command.NewRunCommand(deps, h.repo))

	// The metadata record succeeds; the FIRST log record fails, so the handler
	// detaches while `done` is still outstanding and the rest of the stream is
	// still to be drained. That is the state detachRest's in-loop branch runs in.
	w := &failAfterWriter{header: http.Header{}, remaining: 1}

	// h.srv is the server under test, so the handler is called directly: the
	// failure point is the WRITER, and a real socket would have to be raced to
	// make it fail at a chosen record.
	req := authed(httptest.NewRequest(http.MethodPost, cmdPath(sessionID),
		strings.NewReader(waitingCommandBody)))
	req.Header.Set("Content-Type", "application/json")

	done := make(chan error, 1)
	go func() {
		done <- h.srv.BindCommand()(w, req, httpx.Params{"sessionID": sessionID})
	}()

	// The handler cannot hand the stream to the drain until it has taken the
	// first chunk and failed to write it, so drainEntered is the exact "the write
	// failed and the drain began" signal — no registry polling, no sleep.
	waitForSignal(t, drainEntered, "the handler never failed its write and entered detachRest")

	// The tracked drain has now taken a chunk of its own, so it is INSIDE its
	// loop with `done` still open. Failing the Wait here is what lands the closed
	// channel on the in-loop select rather than on the post-loop collection.
	waitForSignal(t, chunkDrained, "detachRest never took a chunk while the drain was running")
	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the handler returned %v; a failed write is the client's problem, "+
				"not an error to report on a body nobody reads", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the handler never returned after the writer failed")
	}

	// The handler now returns promptly and leaves the drain tracked; wait for
	// that drain before asserting the terminal outcome. The old synchronous
	// detachRest made the handler's return itself the drain-complete signal.
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelDrain()
	if err := h.srv.Drain(drainCtx); err != nil {
		t.Fatalf("the tracked drain did not finish after Wait failed: %v", err)
	}

	// The record must carry the failure, not sit unfinished. The id is taken from
	// the registry only now, after the handler has returned, so it cannot be a
	// surrogate for "the handler got far enough".
	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("no command recorded")
	}
	rec := h.srv.Commands.Get("drain-failed", cmdID)
	if rec == nil {
		t.Fatal("the command record vanished")
	}
	if _, _, finished := rec.Snapshot(); !finished {
		t.Fatal("the command is still unfinished after Wait failed during the drain; " +
			"the finish marker would answer 409 and a client would poll until its timeout")
	}
	failed := rec.Failure()
	if failed == nil {
		t.Fatal("the command finished with no failure recorded; a failed Wait leaves no exit code")
	}
	if failed.Code != daemon.CodeInternal {
		t.Fatalf("failure code = %q, want %q", failed.Code, daemon.CodeInternal)
	}
	if !strings.Contains(failed.Message, "exit code could not be obtained") {
		t.Fatalf("failure message = %q, want it to state that the exit code could not be "+
			"obtained", failed.Message)
	}

	// And the marker answers the failure rather than 409. It does that by
	// RETURNING the *APIError — the router renders it as 500 — so the assertion
	// is on the error, and 409 would come back as a different code.
	mw := httptest.NewRecorder()
	getReq := authed(httptest.NewRequest(http.MethodGet,
		cmdPath(sessionID)+"/"+cmdID+"?wait=true", nil))
	err := h.srv.BindCommandGet()(mw, getReq, httpx.Params{"sessionID": sessionID, "cmdID": cmdID})
	if err == nil {
		t.Fatalf("the finish marker answered %d with no error body %q; a failed Wait has no "+
			"exit code to give", mw.Code, mw.Body.String())
	}
	var apiErr2 *daemon.APIError
	if !errors.As(err, &apiErr2) {
		t.Fatalf("finish marker error = %v (%T), want *APIError", err, err)
	}
	if apiErr2.Err.Code == daemon.CodeCommandNotFinished {
		t.Fatalf("the finish marker answered %q for a command that already failed; a client "+
			"retries that until pollTimeout", apiErr2.Err.Code)
	}
	if apiErr2.Err.Code != daemon.CodeInternal {
		t.Errorf("marker error code = %q, want %q", apiErr2.Err.Code, daemon.CodeInternal)
	}
	if !strings.Contains(apiErr2.Err.Message, cmdID) {
		t.Errorf("marker message = %q, want it to name command %q", apiErr2.Err.Message, cmdID)
	}
}

// TestCommandStreamDisconnectDoesNotPinHandler: a client that disconnects after
// both readers reached EOF while Wait is still blocked must not pin the handler
// goroutine until Wait returns. The remaining Wait is tracked and drained, and
// Finish/Close are recorded exactly once when it answers.
func TestCommandStreamDisconnectDoesNotPinHandler(t *testing.T) {
	h := newHarness(t)
	sb := h.create(t, "disconnect-eof")
	sessionID := sb.Session.ID

	release := make(chan struct{})
	waitStarted := make(chan struct{})
	stdout := make(chan []byte)
	stderr := make(chan []byte)
	close(stdout)
	close(stderr)
	stream := &gatedStream{
		stdout:      stdout,
		stderr:      stderr,
		waitRelease: release,
		waitStarted: waitStarted,
		exitCode:    5,
	}
	h.wireStreamer(streamerFunc(func(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error) {
		return stream, nil
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := authed(httptest.NewRequest(http.MethodPost, cmdPath(sessionID), strings.NewReader(waitingCommandBody)))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	returned := make(chan struct{})
	go func() {
		h.srv.ServeHTTP(w, req)
		close(returned)
	}()
	waitForSignal(t, waitStarted, "the handler never called Wait")

	cancel()

	select {
	case <-returned:
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not return after the client disconnected while Wait was blocked; " +
			"the handler is pinned on the guest Wait")
	}

	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("no command recorded")
	}
	sandboxID, _, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		t.Fatalf("session id %q is not parseable", sessionID)
	}
	rec := h.srv.Commands.Get(sandboxID, cmdID)
	if rec == nil {
		t.Fatal("the command record vanished")
	}
	if _, _, finished := rec.Snapshot(); finished {
		t.Fatal("the command finished before Wait returned")
	}
	if got := stream.closeCount(); got != 0 {
		t.Fatalf("Close called %d times while Wait is still blocked; want 0", got)
	}

	close(release)
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelDrain()
	if err := h.srv.Drain(drainCtx); err != nil {
		t.Fatalf("Drain after releasing Wait: %v", err)
	}
	_, code, finished := rec.Snapshot()
	if !finished || code == nil || *code != 5 {
		t.Fatalf("record finished=%v code=%v, want finished with exit code 5", finished, code)
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("Close called %d times, want exactly once", got)
	}
}

// TestCommandStreamDisconnectDuringDrainDoesNotPinHandler: a client that
// disconnects while the guest's readers have not reached EOF returns promptly,
// and the tracked drain finishes later (recording output, Finish and Close).
func TestCommandStreamDisconnectDuringDrainDoesNotPinHandler(t *testing.T) {
	h := newHarness(t)
	sb := h.create(t, "disconnect-drain")
	sessionID := sb.Session.ID

	stdout := make(chan []byte)
	stderr := make(chan []byte)
	release := make(chan struct{})
	stream := &gatedStream{
		stdout:      stdout,
		stderr:      stderr,
		waitRelease: release,
		exitCode:    9,
	}
	h.wireStreamer(streamerFunc(func(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error) {
		return stream, nil
	}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client is already gone when the handler starts streaming
	req := authed(httptest.NewRequest(http.MethodPost, cmdPath(sessionID), strings.NewReader(waitingCommandBody)))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	returned := make(chan struct{})
	go func() {
		h.srv.ServeHTTP(w, req)
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not return while the guest stream was still open; " +
			"the disconnect drain is pinned on the handler")
	}

	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("no command recorded")
	}
	sandboxID, _, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		t.Fatalf("session id %q is not parseable", sessionID)
	}
	rec := h.srv.Commands.Get(sandboxID, cmdID)
	if rec == nil {
		t.Fatal("the command record vanished")
	}

	shortCtx := newSignalDeadlineContext()
	drainDone := make(chan error, 1)
	go func() { drainDone <- h.srv.Drain(shortCtx) }()
	waitForSignal(t, shortCtx.entered, "Drain never began waiting for the open readers")
	shortCtx.expire()
	select {
	case err := <-drainDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Drain with readers still open = %v, want deadline exceeded", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not return after its context expired")
	}

	stdout <- []byte("late\n")
	close(stdout)
	close(stderr)
	close(release)

	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelDrain()
	if err := h.srv.Drain(drainCtx); err != nil {
		t.Fatalf("Drain after the stream ended: %v", err)
	}
	lines, code, finished := rec.Snapshot()
	if !finished || code == nil || *code != 9 {
		t.Fatalf("record finished=%v code=%v, want finished with exit code 9", finished, code)
	}
	if len(lines) != 1 || lines[0].Data != "late\n" {
		t.Fatalf("replay = %+v, want one late chunk", lines)
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("Close called %d times, want exactly once", got)
	}
}

// TestDetachedCommandIsTrackedByServerDrain: a detached command's background
// drain is tracked by the server, so Drain blocks on its gated Wait, returns the
// deadline when it expires, and succeeds once Wait answers.
func TestDetachedCommandIsTrackedByServerDrain(t *testing.T) {
	h := newHarness(t)
	sb := h.create(t, "detached-drain")
	sessionID := sb.Session.ID

	stdout := make(chan []byte, 1)
	stdout <- []byte("detached\n")
	close(stdout)
	stderr := make(chan []byte)
	close(stderr)
	release := make(chan struct{})
	stream := &gatedStream{
		stdout:      stdout,
		stderr:      stderr,
		waitRelease: release,
		exitCode:    7,
	}
	h.wireStreamer(streamerFunc(func(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error) {
		return stream, nil
	}))

	rec := h.post(t, cmdPath(sessionID), []byte(detachedCommandBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("detached command status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("no command recorded")
	}
	sandboxID, _, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		t.Fatalf("session id %q is not parseable", sessionID)
	}
	record := h.srv.Commands.Get(sandboxID, cmdID)
	if record == nil {
		t.Fatal("the command record vanished")
	}

	shortCtx := newSignalDeadlineContext()
	drainDone := make(chan error, 1)
	go func() { drainDone <- h.srv.Drain(shortCtx) }()
	waitForSignal(t, shortCtx.entered, "Drain never began waiting for the detached Wait")
	shortCtx.expire()
	select {
	case err := <-drainDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Drain while the detached Wait is blocked = %v, want deadline exceeded", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not return after its context expired")
	}
	if _, _, finished := record.Snapshot(); finished {
		t.Fatal("the detached command finished before Wait returned")
	}

	close(release)
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelDrain()
	if err := h.srv.Drain(drainCtx); err != nil {
		t.Fatalf("Drain after releasing Wait: %v", err)
	}
	lines, code, finished := record.Snapshot()
	if !finished || code == nil || *code != 7 {
		t.Fatalf("record finished=%v code=%v, want finished with exit code 7", finished, code)
	}
	if len(lines) != 1 || lines[0].Data != "detached\n" {
		t.Fatalf("replay = %+v, want the detached output", lines)
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("Close called %d times, want exactly once", got)
	}
}

// TestDetachRecordsFinishOnlyAfterLogsDrained: Wait can return before the
// output channels reach EOF. The finish marker must not answer finished while
// buffered output is still unappended, or the logs replay would be incomplete.
func TestDetachRecordsFinishOnlyAfterLogsDrained(t *testing.T) {
	h := newHarness(t)
	sb := h.create(t, "detach-order")
	sessionID := sb.Session.ID

	stdout := make(chan []byte)
	stderr := make(chan []byte)
	release := make(chan struct{})
	close(release) // Wait returns immediately, before any chunk exists
	waitStarted := make(chan struct{})
	stream := &gatedStream{
		stdout:      stdout,
		stderr:      stderr,
		waitRelease: release,
		waitStarted: waitStarted,
		exitCode:    4,
	}
	h.wireStreamer(streamerFunc(func(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error) {
		return stream, nil
	}))

	rec := h.post(t, cmdPath(sessionID), []byte(detachedCommandBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("detached command status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("no command recorded")
	}
	waitForSignal(t, waitStarted, "the detached drain never called Wait")

	marker := h.get(t, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
	if marker.Code != http.StatusConflict {
		t.Fatalf("finish marker status = %d while output is still undrained, want 409; body %s",
			marker.Code, marker.Body.String())
	}
	sandboxID, _, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		t.Fatalf("session id %q is not parseable", sessionID)
	}
	record := h.srv.Commands.Get(sandboxID, cmdID)
	if record == nil {
		t.Fatal("the command record vanished")
	}
	if _, _, finished := record.Snapshot(); finished {
		t.Fatal("the record finished before the output channels drained")
	}

	stdout <- []byte("one\n")
	stdout <- []byte("two\n")
	close(stdout)
	close(stderr)

	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelDrain()
	if err := h.srv.Drain(drainCtx); err != nil {
		t.Fatalf("Drain after the output ended: %v", err)
	}
	lines, code, finished := record.Snapshot()
	if !finished || code == nil || *code != 4 {
		t.Fatalf("record finished=%v code=%v, want finished with exit code 4", finished, code)
	}
	var replay strings.Builder
	for _, l := range lines {
		replay.WriteString(l.Data)
	}
	if replay.String() != "one\ntwo\n" {
		t.Fatalf("replay = %q, want full output one\\ntwo\\n", replay.String())
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("Close called %d times, want exactly once", got)
	}
	marker = h.get(t, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
	if marker.Code != http.StatusOK {
		t.Fatalf("finish marker after drain status = %d, want 200; body %s",
			marker.Code, marker.Body.String())
	}
}
