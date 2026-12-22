package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/domain/sandbox"

	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// The stdin route's concurrency contract: one stdin request at a time per
// command. A second request for the same command waits, then re-plans against
// the updated ledger — so it cannot duplicate bytes the first request already
// delivered, and CloseStdin (not idempotent at the guest) is sent at most once.
//
// These tests hold the first request inside the guest RPC on a channel, let the
// second request enter the handler, and wait until the second request goroutine
// is parked on the per-command stdin operation lock (or inside the guest gate if
// the lock is missing) before releasing the guest gate. Timeouts are deadlock
// guards only.

// stdinGateWriter is a command.StdinWriter whose guest calls park on channels.
// Every call is recorded, so a duplicate write/close from a concurrent request
// is observable after the gate is released.
type stdinGateWriter struct {
	mu     sync.Mutex
	writes []recordedWrite
	closes int

	writeEntered chan struct{}
	writeRelease chan struct{}
	writeOnce    sync.Once
	writeRelOnce sync.Once

	closeEntered chan struct{}
	closeRelease chan struct{}
	closeOnce    sync.Once
	closeRelOnce sync.Once
}

func newStdinGateWriter() *stdinGateWriter {
	return &stdinGateWriter{
		writeEntered: make(chan struct{}),
		writeRelease: make(chan struct{}),
		closeEntered: make(chan struct{}),
		closeRelease: make(chan struct{}),
	}
}

func (w *stdinGateWriter) WriteStdin(_ context.Context, _ sandbox.Machine, execID string, data []byte) (int, error) {
	w.writeOnce.Do(func() { close(w.writeEntered) })
	w.mu.Lock()
	w.writes = append(w.writes, recordedWrite{execID: execID, data: string(data)})
	w.mu.Unlock()
	<-w.writeRelease
	return len(data), nil
}

func (w *stdinGateWriter) CloseStdin(_ context.Context, _ sandbox.Machine, _ string) error {
	w.closeOnce.Do(func() { close(w.closeEntered) })
	w.mu.Lock()
	w.closes++
	w.mu.Unlock()
	<-w.closeRelease
	return nil
}

func (w *stdinGateWriter) releaseWrites() { w.writeRelOnce.Do(func() { close(w.writeRelease) }) }
func (w *stdinGateWriter) releaseCloses() { w.closeRelOnce.Do(func() { close(w.closeRelease) }) }

func (w *stdinGateWriter) snapshot() (writes []recordedWrite, closes int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]recordedWrite(nil), w.writes...), w.closes
}

// stdinGateBody delivers the request body on its first Read, then parks the
// EOF read until allowEOF. That gives the test a channel signal that the second
// request is inside DecodeJSON — before the handler reaches the record lookup
// and the per-command stdin operation lock.
type stdinGateBody struct {
	mu         sync.Mutex
	data       []byte
	offset     int
	atEOF      chan struct{}
	releaseEOF chan struct{}
	atEOFOnce  sync.Once
	releaseOne sync.Once
}

func newStdinGateBody(data []byte) *stdinGateBody {
	return &stdinGateBody{
		data:       data,
		atEOF:      make(chan struct{}),
		releaseEOF: make(chan struct{}),
	}
}

func (b *stdinGateBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.offset < len(b.data) {
		n := copy(p, b.data[b.offset:])
		b.offset += n
		b.mu.Unlock()
		return n, nil
	}
	b.mu.Unlock()
	b.atEOFOnce.Do(func() { close(b.atEOF) })
	<-b.releaseEOF
	return 0, io.EOF
}

func (b *stdinGateBody) allowEOF() { b.releaseOne.Do(func() { close(b.releaseEOF) }) }

// postStdinRaw issues one authenticated stdin POST without calling t helpers,
// so it is safe to run from a request goroutine.
func postStdinRaw(h *harness, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, body)
	req.Header.Set("Content-Type", "application/json")
	authed(req)
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)
	return rec
}

func awaitStdinSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not happen within 5s (deadlock)", what)
	}
}

func awaitStdinRecorder(t *testing.T, ch <-chan *httptest.ResponseRecorder, what string) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rec := <-ch:
		return rec
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not complete within 5s (deadlock)", what)
		return nil
	}
}

// watchStdinContention installs a hook that fires when a stdin request finds a
// command's per-command operation lock held, so a test can observe contention
// deterministically instead of polling goroutine stacks. It must be installed
// before the command record is created, because Put copies the hook.
func (h *harness) watchStdinContention() <-chan struct{} {
	contended := make(chan struct{}, 1)
	h.srv.SetStdinOpWaitHook(func() {
		select {
		case contended <- struct{}{}:
		default:
		}
	})
	return contended
}

// startStdinCommand starts a detached command through the route and returns the
// command id the stdin route addresses.
func startStdinCommand(t *testing.T, h *harness, sessionID string) string {
	t.Helper()
	rec := h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/cmd",
		[]byte(`{"command":"cat","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("start command: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Command struct {
			ID string `json:"id"`
		} `json:"command"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("start command body %s: %v", rec.Body.String(), err)
	}
	if body.Command.ID == "" {
		t.Fatalf("start command body %s has no command id", rec.Body.String())
	}
	return body.Command.ID
}

func stdinBytesWritten(t *testing.T, rec *httptest.ResponseRecorder, which string) int {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status = %d, want 200; body %s", which, rec.Code, rec.Body.String())
	}
	var body struct {
		BytesWritten int `json:"bytesWritten"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: body %s: %v", which, rec.Body.String(), err)
	}
	return body.BytesWritten
}

// TestCommandStdinConcurrentWritesDoNotDuplicate: two identical writes arrive
// concurrently for the same command. The first is parked inside WriteStdin;
// the second enters the handler and waits on the per-command stdin operation
// lock. When the first commits, the second re-plans and finds the bytes already
// accepted — so the guest sees exactly one write and the total is len(data).
func TestCommandStdinConcurrentWritesDoNotDuplicate(t *testing.T) {
	h := newHarness(t)
	w := newStdinGateWriter()
	h.srv.SetStdinWriter(w, h.machines)
	contended := h.watchStdinContention()
	t.Cleanup(func() {
		w.releaseWrites()
		w.releaseCloses()
	})
	created := h.create(t, "live")
	cmdID := startStdinCommand(t, h, created.Session.ID)
	target := "/v2/sandboxes/sessions/" + created.Session.ID + "/cmd/" + cmdID + "/stdin"

	body := []byte(`{"data":"aGVsbG8=","offset":0}`) // base64("hello")
	const dataLen = 5

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- postStdinRaw(h, target, bytes.NewReader(body)) }()
	awaitStdinSignal(t, w.writeEntered, "first WriteStdin entering")

	secondBody := newStdinGateBody(body)
	t.Cleanup(secondBody.allowEOF)
	secondDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { secondDone <- postStdinRaw(h, target, secondBody) }()
	awaitStdinSignal(t, secondBody.atEOF, "second request body read")
	secondBody.allowEOF()
	// Wait until the woken second handler has found the per-command op lock
	// held while the first is still parked inside WriteStdin.
	awaitStdinSignal(t, contended, "second write request contending on the stdin op lock")
	w.releaseWrites()

	first := awaitStdinRecorder(t, firstDone, "first stdin request")
	second := awaitStdinRecorder(t, secondDone, "second stdin request")
	if got := stdinBytesWritten(t, first, "first request"); got != dataLen {
		t.Fatalf("first bytesWritten = %d, want %d", got, dataLen)
	}
	if got := stdinBytesWritten(t, second, "second request"); got != dataLen {
		t.Fatalf("second bytesWritten = %d, want %d", got, dataLen)
	}

	writes, closes := w.snapshot()
	if len(writes) != 1 || writes[0].data != "hello" {
		t.Fatalf("guest writes = %+v, want exactly one write of %q (no duplicate bytes)", writes, "hello")
	}
	if closes != 0 {
		t.Fatalf("guest closes = %d, want 0", closes)
	}

	// A final probe answers the running total and still touches no guest.
	probe := h.post(t, target, []byte(`{}`))
	if got := stdinBytesWritten(t, probe, "final probe"); got != dataLen {
		t.Fatalf("final probe bytesWritten = %d, want %d", got, dataLen)
	}
	if writes, closes := w.snapshot(); len(writes) != 1 || closes != 0 {
		t.Fatalf("final probe reached the guest: %d writes, %d closes", len(writes), closes)
	}
}

// TestCommandStdinConcurrentCloseSendsOneCloseRPC: two concurrent requests both
// ask to close. The first is parked inside CloseStdin; the second waits on the
// per-command op lock and re-plans after the close is recorded. CloseStdin is
// not idempotent at the guest, so exactly one RPC may be sent, and the pipe
// must end closed.
func TestCommandStdinConcurrentCloseSendsOneCloseRPC(t *testing.T) {
	h := newHarness(t)
	w := newStdinGateWriter()
	h.srv.SetStdinWriter(w, h.machines)
	contended := h.watchStdinContention()
	t.Cleanup(func() {
		w.releaseWrites()
		w.releaseCloses()
	})
	created := h.create(t, "live")
	cmdID := startStdinCommand(t, h, created.Session.ID)
	target := "/v2/sandboxes/sessions/" + created.Session.ID + "/cmd/" + cmdID + "/stdin"

	body := []byte(`{"close":true}`)

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- postStdinRaw(h, target, bytes.NewReader(body)) }()
	awaitStdinSignal(t, w.closeEntered, "first CloseStdin entering")

	secondBody := newStdinGateBody(body)
	t.Cleanup(secondBody.allowEOF)
	secondDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { secondDone <- postStdinRaw(h, target, secondBody) }()
	awaitStdinSignal(t, secondBody.atEOF, "second request body read")
	secondBody.allowEOF()
	// Wait until the woken second handler has found the per-command op lock
	// held while the first is still parked inside CloseStdin.
	awaitStdinSignal(t, contended, "second close request contending on the stdin op lock")
	w.releaseCloses()

	first := awaitStdinRecorder(t, firstDone, "first close request")
	second := awaitStdinRecorder(t, secondDone, "second close request")
	if got := stdinBytesWritten(t, first, "first request"); got != 0 {
		t.Fatalf("first bytesWritten = %d, want 0", got)
	}
	if got := stdinBytesWritten(t, second, "second request"); got != 0 {
		t.Fatalf("second bytesWritten = %d, want 0", got)
	}

	writes, closes := w.snapshot()
	if closes != 1 {
		t.Fatalf("guest CloseStdin calls = %d, want exactly 1 (the guest close is not idempotent)", closes)
	}
	if len(writes) != 0 {
		t.Fatalf("guest writes = %+v, want none", writes)
	}

	// The pipe ends closed: a new write carrying bytes is refused, and no
	// guest call is made for it.
	after := h.post(t, target, []byte(`{"data":"eA==","offset":0}`))
	if after.Code != http.StatusBadRequest {
		t.Fatalf("write after close: status = %d, want 400; body %s", after.Code, after.Body.String())
	}
	if code := errorCode(t, after); code != daemon.CodeCommandStdinUnavailable {
		t.Fatalf("write after close: error.code = %q, want %q", code, daemon.CodeCommandStdinUnavailable)
	}
	if writes, closes := w.snapshot(); len(writes) != 0 || closes != 1 {
		t.Fatalf("write after close reached the guest: %d writes, %d closes", len(writes), closes)
	}
}
