package httpapi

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

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/adapters/kata"
	"aiboxd/internal/app"
	"aiboxd/internal/ports"
)

// The WRITE-FAILURE path when Wait fails while detachRest is collecting.
//
// streamCommand's loop reaches detachRest twice: when the client's context is
// cancelled (handlers_command.go:277) and when writeNDJSON fails (:307). The
// write-failure one is the reachable, deterministic one: a client that hangs up
// is only DETECTED at a write, so a test cannot schedule "the write fails while
// Wait is still outstanding" through a socket without racing the drain.
//
// detachRest used to ignore the closed `done` channel in its in-loop select
// (it cleared `waiting` and recorded NOTHING), so a command whose Wait failed
// during that collect stayed unfinished and the finish marker answered 409
// command_not_finished — the pollFinish hang, five minutes of retries.
//
// This test drives the failure through the real handler by giving it a response
// writer that fails on the SECOND record, and by withholding Wait's answer until
// after that failure is delivered. The stream's second chunk and its EOFs are
// then what detachRest collects, with `done` already closed — the branch under
// test.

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
	inner        ports.ExecStreamer
	release      <-chan struct{}
	drainEntered chan struct{}
	chunkDrained chan struct{}
}

func (s *failOnDrainStreamer) Start(ctx context.Context, m ports.Machine, c ports.Command) (ports.ExecStream, error) {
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
	inner   ports.ExecStream
	release <-chan struct{}
	stdout  <-chan []byte
}

func (s *failOnDrainStream) Stdout() <-chan []byte { return s.stdout }
func (s *failOnDrainStream) Stderr() <-chan []byte { return s.inner.Stderr() }
func (s *failOnDrainStream) ContainerID() string   { return s.inner.ContainerID() }
func (s *failOnDrainStream) ExecID() string        { return s.inner.ExecID() }
func (s *failOnDrainStream) Close() error          { return s.inner.Close() }

// Wait blocks until the test releases the failure. It answers a reader failure,
// which is what the kata adapter reports when a reader dies mid-stream — the case
// whose exit code does not exist.
func (s *failOnDrainStream) Wait(ctx context.Context) (ports.ExecResult, error) {
	select {
	case <-s.release:
		return ports.ExecResult{}, kata.ErrStreamReadFailed
	case <-ctx.Done():
		return ports.ExecResult{}, ctx.Err()
	}
}

// waitForSignal blocks until sig is closed, failing after a bound that only
// prevents a hang. A timeout here is a FAILURE, never a pass.
func waitForSignal(t *testing.T, sig <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-sig:
	case <-time.After(3 * time.Second):
		t.Fatal(msg)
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
	deps := app.Deps{
		Runtime:   h.runtime,
		Network:   fake.NewNetwork(h.rec),
		Agent:     h.agent,
		Artifacts: h.artifacts,
		IDs:       fake.NewIDs(),
		Stream: &failOnDrainStreamer{
			inner:        h.stream,
			release:      release,
			drainEntered: drainEntered,
			chunkDrained: chunkDrained,
		},
		Machines:  h.machines,
		Locks:     h.locks,
		Snapshots: fake.NewSnapshotStore(h.rec),
		Registry:  app.NewSnapshotRegistry(),
		Sandboxes: h.repo,
	}
	h.srv.SetCommandRunner(app.NewRunCommand(deps, h.repo))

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
		done <- h.srv.handleCommand(w, req, Params{"sessionID": sessionID})
	}()

	// The handler cannot reach detachRest until it has taken the first chunk and
	// failed to write it, so drainEntered is the exact "the write failed and the
	// drain began" signal — no registry polling, no sleep.
	waitForSignal(t, drainEntered, "the handler never failed its write and entered detachRest")

	// detachRest has now taken a chunk of its own, so it is INSIDE its loop with
	// `done` still open. Failing the Wait here is what lands the closed channel
	// on the in-loop select rather than on the post-loop collection.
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

	// The record must carry the failure, not sit unfinished. The id is taken from
	// the registry only now, after the handler has returned, so it cannot be a
	// surrogate for "the handler got far enough".
	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("no command recorded")
	}
	rec := h.srv.commands.get("drain-failed", cmdID)
	if rec == nil {
		t.Fatal("the command record vanished")
	}
	if _, _, finished := rec.snapshot(); !finished {
		t.Fatal("the command is still unfinished after Wait failed during the drain; " +
			"the finish marker would answer 409 and a client would poll until its timeout")
	}
	apiErr := rec.failure()
	if apiErr == nil {
		t.Fatal("the command finished with no failure recorded; a failed Wait leaves no exit code")
	}
	if apiErr.Err.Code != CodeInternal {
		t.Fatalf("failure code = %q, want %q", apiErr.Err.Code, CodeInternal)
	}
	if !strings.Contains(apiErr.Err.Message, "exit code could not be obtained") {
		t.Fatalf("failure message = %q, want it to state that the exit code could not be "+
			"obtained", apiErr.Err.Message)
	}

	// And the marker answers the failure rather than 409. It does that by
	// RETURNING the *APIError — the router renders it as 500 — so the assertion
	// is on the error, and 409 would come back as a different code.
	mw := httptest.NewRecorder()
	getReq := authed(httptest.NewRequest(http.MethodGet,
		cmdPath(sessionID)+"/"+cmdID+"?wait=true", nil))
	err := h.srv.handleCommandGet(mw, getReq, Params{"sessionID": sessionID, "cmdID": cmdID})
	if err == nil {
		t.Fatalf("the finish marker answered %d with no error body %q; a failed Wait has no "+
			"exit code to give", mw.Code, mw.Body.String())
	}
	var apiErr2 *APIError
	if !errors.As(err, &apiErr2) {
		t.Fatalf("finish marker error = %v (%T), want *APIError", err, err)
	}
	if apiErr2.Err.Code == CodeCommandNotFinished {
		t.Fatalf("the finish marker answered %q for a command that already failed; a client "+
			"retries that until pollTimeout", apiErr2.Err.Code)
	}
	if apiErr2.Err.Code != CodeInternal {
		t.Errorf("marker error code = %q, want %q", apiErr2.Err.Code, CodeInternal)
	}
	if !strings.Contains(apiErr2.Err.Message, cmdID) {
		t.Errorf("marker message = %q, want it to name command %q", apiErr2.Err.Message, cmdID)
	}
}
