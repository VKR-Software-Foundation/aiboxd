package tests

import (
	"encoding/json"
	"net/http"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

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
	var body daemon.CommandStdinResponse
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
	var body daemon.CommandStdinResponse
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
	var body daemon.CommandStdinResponse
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
	if code := errorCode(t, got); code != httpx.CodeCommandStdinUnavailable {
		t.Fatalf("error.code = %q, want %q", code, httpx.CodeCommandStdinUnavailable)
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
	var body daemon.CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("short write: %v", err)
	}
	if body.BytesWritten != 3 {
		t.Fatalf("bytesWritten = %d for a guest that took 3 of 8, want 3", body.BytesWritten)
	}

	// The next write can only start at 3, and the bytes at 3..8 are gone, so
	// anything that needs to write is refused.
	got = h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"aGVsbG8=","offset":3}`))
	if got.Code != http.StatusBadRequest || errorCode(t, got) != httpx.CodeCommandStdinUnavailable {
		t.Fatalf("write after a short write: status = %d, code = %q; want 400 %q",
			got.Code, errorCode(t, got), httpx.CodeCommandStdinUnavailable)
	}
}

// TestStdinResponseHasExactlyTheTwoKeys: CommandStdinResponse is {command,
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
