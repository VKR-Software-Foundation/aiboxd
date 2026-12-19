package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"aiboxd/internal/ports"
)

// The stdin route: POST /v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin.
//
// The contract is api-client.js:451-462 (the body) plus commands.js:299-358
// (how the SDK drives it): an offset probe, then base64 data with an offset,
// then close:true. The response is CommandStdinResponse{command, bytesWritten}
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

// bindLiveCommand records a command on the `live` sandbox bound to execID. The
// sandbox id is the one the route computes from sess_live, not a literal: the
// registry key must be the same on both sides or every test would 404.
func bindLiveCommand(t *testing.T, h *harness, execID string) *commandRecord {
	t.Helper()
	return bindTestCommand(t, h, "live", "cmd_1", execID)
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

func (w *recordingStdin) WriteStdin(_ context.Context, _ ports.Machine, execID string, data []byte) (int, error) {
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

func (w *recordingStdin) CloseStdin(_ context.Context, _ ports.Machine, execID string) error {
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

// bindTestCommand puts a record in the registry, bound to the guest keys, and
// returns it. No command is actually started: what is under test is the route,
// and a running exec is what the binding describes.
//
// The machine is the test's own handle. The route resolves the record's ref
// through the server's registry, which is why the record must carry one — but a
// test that only asserts WHICH exec id was addressed does not need the fake
// runtime behind it.
func bindTestCommand(t *testing.T, h *harness, sandboxID, commandID, execID string) *commandRecord {
	t.Helper()
	rec := h.srv.commands.put(sandboxID, CommandDTO{ID: commandID, SessionID: "sess_" + sandboxID})
	if err := h.srv.commands.bindStdin(rec, execID); err != nil {
		t.Fatalf("bindStdin: %v", err)
	}
	return rec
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
	if got := errorCode(t, rec); got != CodeNotImplemented {
		t.Fatalf("unwired stdin: error.code = %q, want %q", got, CodeNotImplemented)
	}
}

// TestStdinProbeAnswersTheTotal: {} with no data is the offset probe
// (command.js:350-358). It must answer 200 with bytesWritten and make NO guest
// call — an empty WriteStreamRequest CLOSES stdin at the guest (rpc.rs:739-761).
func TestStdinProbeAnswersTheTotal(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{}`))
	if got.Code != http.StatusOK {
		t.Fatalf("probe: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("probe: %v; body %s", err, got.Body.String())
	}
	if body.BytesWritten != 0 {
		t.Fatalf("probe bytesWritten = %d, want 0 before any write", body.BytesWritten)
	}
	if writes, closes := w.snapshot(); len(writes) != 0 || closes != 0 {
		t.Fatalf("probe made %d writes and %d closes; a probe must not reach the guest", len(writes), closes)
	}
}

// TestStdinWriteDecodesBase64AndTracksTheTotal is the core exchange: base64 data
// with no offset lands as raw bytes, and bytesWritten is the running total that
// the NEXT request's offset refers to.
func TestStdinWriteDecodesBase64AndTracksTheTotal(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	// btoa("hello\n") = "aGVsbG8K" (api-client.js:459 base64-encodes the chunk).
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"aGVsbG8K","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("write: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("write: %v; body %s", err, got.Body.String())
	}
	if body.BytesWritten != 6 {
		t.Fatalf("bytesWritten = %d, want the 6 bytes of \"hello\\n\"", body.BytesWritten)
	}
	writes, _ := w.snapshot()
	if len(writes) != 1 || writes[0].data != "hello\n" || writes[0].execID != "exec-1" {
		t.Fatalf("guest received %+v, want one write of \"hello\\n\" to exec-1", writes)
	}

	// The next chunk carries offset 6, the total the previous answer reported.
	got = h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"d29ybGQ=","offset":6}`))
	if got.Code != http.StatusOK {
		t.Fatalf("second write: status = %d; body %s", got.Code, got.Body.String())
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if body.BytesWritten != 11 {
		t.Fatalf("bytesWritten = %d after the second write, want 11 (6+5)", body.BytesWritten)
	}
}

// TestStdinResendDoesNotDuplicateBytes is the safety the SDK relies on when it
// retries: "With `offset`, the request is safe to resend (the server skips bytes
// it already has)" (api-client.js:445-450). A resend must make NO guest call and
// answer the total, or the line is written twice.
func TestStdinResendDoesNotDuplicateBytes(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJj","offset":0}`))
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJj","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("resend: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if body.BytesWritten != 3 {
		t.Fatalf("bytesWritten = %d after an exact resend, want 3 (unchanged)", body.BytesWritten)
	}
	writes, _ := w.snapshot()
	if len(writes) != 1 {
		t.Fatalf("guest received %d writes; the resend must not be re-sent (%+v)", len(writes), writes)
	}
}

// TestStdinCloseSendsTheCloseRPC: close:true with no data is the SDK's close
// (command.js:341-347). It must call CloseStdin when there is nothing to write.
func TestStdinCloseSendsTheCloseRPC(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"close":true,"offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("close: status = %d; body %s", got.Code, got.Body.String())
	}
	if _, closes := w.snapshot(); closes != 1 {
		t.Fatalf("closes = %d, want 1", closes)
	}

	// A second close is answered and makes no second RPC: the guest's close is
	// not idempotent, so the route's is (command.js:337-349 repeats on retry).
	got = h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"close":true,"offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("second close: status = %d; body %s", got.Code, got.Body.String())
	}
	if _, closes := w.snapshot(); closes != 1 {
		t.Fatalf("closes = %d after a repeated close, want 1 (the route is idempotent)", closes)
	}
}

// TestStdinWriteAfterCloseIsUnavailable: the (400, command_stdin_unavailable)
// pair is what makes the SDK stop piping (pipe-stdin.js:93-97). Any other status
// keeps it writing into a closed pipe.
func TestStdinWriteAfterCloseIsUnavailable(t *testing.T) {
	h, _ := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"close":true,"offset":0}`))
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"bW9yZQ==","offset":0}`))
	if got.Code != http.StatusBadRequest {
		t.Fatalf("write after close: status = %d, want 400; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != CodeCommandStdinUnavailable {
		t.Fatalf("error.code = %q, want %q", code, CodeCommandStdinUnavailable)
	}
}

// TestStdinShortWriteIsReportedAndPoisonsThePipe: a guest that accepts 3 of 8
// bytes is REPORTED as 3 (that is the truth the client needs) and the pipe is
// poisoned, so the next write gets the clean refusal instead of a silent hole.
func TestStdinShortWriteIsReportedAndPoisonsThePipe(t *testing.T) {
	h, w := newStdinHarness(t)
	w.partial = 3
	bindLiveCommand(t, h, "exec-1")

	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJjZGVmZ2g=","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("short write: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("short write: %v", err)
	}
	if body.BytesWritten != 3 {
		t.Fatalf("bytesWritten = %d for a guest that took 3 of 8, want 3", body.BytesWritten)
	}

	// The next write can only start at 3, and the bytes at 3..8 are gone, so
	// anything that needs to write is refused.
	got = h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"aGVsbG8=","offset":3}`))
	if got.Code != http.StatusBadRequest || errorCode(t, got) != CodeCommandStdinUnavailable {
		t.Fatalf("write after a short write: status = %d, code = %q; want 400 %q",
			got.Code, errorCode(t, got), CodeCommandStdinUnavailable)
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
	if code := errorCode(t, got); code != CodeCommandNotFound {
		t.Fatalf("error.code = %q, want %q", code, CodeCommandNotFound)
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
	if code := errorCode(t, got); code != CodeSandboxStopped {
		t.Fatalf("error.code = %q, want %q", code, CodeSandboxStopped)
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
	if code := errorCode(t, got); code != CodeSandboxNotFound {
		t.Fatalf("error.code = %q, want %q", code, CodeSandboxNotFound)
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

// TestStdinResponseHasTheExactlyTwoKeys: CommandStdinResponse is {command,
// bytesWritten} (validators.js:162 and api-client.js:49). A renamed or extra key
// breaks the SDK's parse.
func TestStdinResponseHasExactlyTheTwoKeys(t *testing.T) {
	h, _ := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJj","offset":0}`))
	keys := topLevelKeys(t, got)
	if len(keys) != 2 || keys[0] != "command" || keys[1] != "bytesWritten" {
		t.Fatalf("response keys = %v, want [command bytesWritten]", keys)
	}
}

// TestStdinRouteGoneOrResumeCodeWalk: whatever the stdin route answers for its
// failure paths, it must answer something a client can act on. A 410 carrying
// sandbox_stopped is the resume signal (the sandbox stopped; resume it), and
// any other 410/422 must carry a code in that same set — never a made-up one.
func TestStdinRouteGoneOrResumeCodeWalk(t *testing.T) {
	for _, target := range []string{
		"/v2/sandboxes/sessions/sess_live/cmd/c1/stdin",
		"/v2/sandboxes/sessions/sess_stopped/cmd/c1/stdin",
		"/v2/sandboxes/sessions/sess_ghost/cmd/c1/stdin",
	} {
		h, _ := newStdinHarness(t)
		h.create(t, "stopped")
		h.stop(t, "sess_stopped")
		rec := h.post(t, target, []byte(`{}`))
		switch rec.Code {
		case http.StatusGone, http.StatusUnprocessableEntity:
			if code := errorCode(t, rec); !resumeSignalCodes[code] {
				t.Errorf("%s: %d carries %q, which is not a resume signal", target, rec.Code, code)
			}
		}
	}
}
