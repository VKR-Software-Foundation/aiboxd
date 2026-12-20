package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"aiboxd/internal/domain/sandbox"

	"context"
	"net/http"
	"sync"
	"testing"
)

// The stdin route: POST /v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin.
//
// The contract is api-client.js:451-462 (the body) plus commands.js:299-358
// (how the SDK drives it): an offset probe, then base64 data with an offset,
// then close:true. The response is daemon.CommandStdinResponse{command, bytesWritten}
// and bytesWritten is the RUNNING TOTAL (command.js:317 stores it as
// stdinOffset), which the SDK throws over if it is missing (command.js:357).
//
// Every test here goes through the real dispatcher so the auth gate, the route
// table and the error envelope are the ones the binary serves.

// stdinCall is one request the tests make, with its expected outcome.
type stdinCall struct {
	body   string
	want   string
	status int
}

// newStdinHarness builds a harness with the stdin writer wired to a recorder,
// and one sandbox with one command bound to the guest keys the fake stream
// reported.
func newStdinHarness(t *testing.T) (*harness, *recordingStdin) {
	t.Helper()
	h := newHarness(t)
	w := &recordingStdin{}
	h.srv.SetStdinWriter(w, h.machines)
	h.create(t, "live")
	return h, w
}

// recordingStdin is the port the route writes through. It records every call so
// a test can assert what the guest would have received, and it can be told to
// accept fewer bytes than it was given.
type recordingStdin struct {
	mu      sync.Mutex
	writes  []recordedWrite
	closes  int
	partial int // when > 0, WriteStdin accepts this many bytes instead of all
	err     error
}

type recordedWrite struct {
	execID string
	data   string
}

func (w *recordingStdin) WriteStdin(_ context.Context, _ sandbox.Machine, execID string, data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, recordedWrite{execID: execID, data: string(data)})
	if w.err != nil {
		return 0, w.err
	}
	if w.partial > 0 && w.partial < len(data) {
		return w.partial, nil
	}
	return len(data), nil
}

func (w *recordingStdin) CloseStdin(_ context.Context, _ sandbox.Machine, execID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closes++
	return w.err
}

func (w *recordingStdin) snapshot() (writes []recordedWrite, closes int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]recordedWrite(nil), w.writes...), w.closes
}

// TestStdinRouteIsBoundAndItsUnsetBranchIs501: the route stopped being a 501
// stub, and the stub did not disappear — the composition root leaves the writer
// unset for the fake backend, and that must still be the typed 501 rather than
// a nil-interface panic.
func TestStdinRouteIsBoundAndItsUnsetBranchIs501(t *testing.T) {
	h := newHarness(t)
	h.create(t, "live")

	rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/c1/stdin", []byte(`{}`))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("unwired stdin: status = %d, want 501; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != daemon.CodeNotImplemented {
		t.Fatalf("unwired stdin: error.code = %q, want %q", got, daemon.CodeNotImplemented)
	}
}

// TestStdinUnknownCommandIs404: a command this server does not hold is
// command_not_found, not an unwritable pipe — the client's `command` object is
// still meaningful and the SDK must not treat it as "stop piping".
func TestStdinUnknownCommandIs404(t *testing.T) {
	h, w := newStdinHarness(t)
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_ghost/stdin", []byte(`{}`))
	if got.Code != http.StatusNotFound {
		t.Fatalf("unknown command: status = %d, want 404; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != daemon.CodeCommandNotFound {
		t.Fatalf("error.code = %q, want %q", code, daemon.CodeCommandNotFound)
	}
	if writes, closes := w.snapshot(); len(writes) != 0 || closes != 0 {
		t.Fatalf("unknown command reached the guest: %d writes, %d closes", len(writes), closes)
	}
}

// TestStdinStoppedSandboxIs409: a stopped sandbox refuses stdin the same way it
// refuses a command — with the code it refuses it on. That code is 410
// sandbox_stopped now, because resume exists and 410 is the signal withResume
// acts on; it must still NOT be 400
// command_stdin_unavailable, because the pipe's state is not the problem.
func TestStdinStoppedSandboxIs409(t *testing.T) {
	h := newHarness(t)
	w := &recordingStdin{}
	h.srv.SetStdinWriter(w, h.machines)
	h.create(t, "live")
	h.stop(t, "sess_live")

	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/c1/stdin", []byte(`{}`))
	if got.Code != http.StatusGone {
		t.Fatalf("stopped sandbox: status = %d, want 410; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != daemon.CodeSandboxStopped {
		t.Fatalf("error.code = %q, want %q", code, daemon.CodeSandboxStopped)
	}
}

// TestStdinUnknownSessionIs404: the named 404 every session route uses, and it
// fires BEFORE the request body is trusted.
func TestStdinUnknownSessionIs404(t *testing.T) {
	h, _ := newStdinHarness(t)
	got := h.post(t, "/v2/sandboxes/sessions/sess_ghost/cmd/c1/stdin", []byte(`{}`))
	if got.Code != http.StatusNotFound {
		t.Fatalf("unknown session: status = %d, want 404; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != daemon.CodeSandboxNotFound {
		t.Fatalf("error.code = %q, want %q", code, daemon.CodeSandboxNotFound)
	}
}

// TestStdinRejectsAnUnknownField: decodeJSON has DisallowUnknownFields, and the
// route must keep it. A typo'd key silently ignored is a write the caller thinks
// it made.
func TestStdinRejectsAnUnknownField(t *testing.T) {
	h, w := newStdinHarness(t)
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/c1/stdin", []byte(`{"dtaa":"YWJj"}`))
	if got.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: status = %d, want 400; body %s", got.Code, got.Body.String())
	}
	if writes, closes := w.snapshot(); len(writes) != 0 || closes != 0 {
		t.Fatalf("a rejected body reached the guest")
	}
}
