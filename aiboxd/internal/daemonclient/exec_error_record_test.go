package daemonclient

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// TestExecFailsFastOnAnErrorRecordInTheStream pins the client half of the
// truncated-stream fix.
//
// When a reader fails, the daemon cannot produce an exit code, so it ends the
// NDJSON body with the SDK's in-band error record (validators.js:168-179):
//
//	{"stream":"error","data":{"code":"internal_error","message":"..."}}
//
// which the SDK throws as StreamError (api-client.js:273-274). This client must
// do the same, AT ONCE. Two regressions are guarded here:
//
//   - the record shapes. `stream` is a string field, but this record's `data` is
//     an OBJECT, unlike a log line's string. A decoder that assumes the log shape
//     (data string) rejects the record as malformed instead of reporting the
//     daemon's own code and message.
//   - the timing. Ignoring the record and falling through to the finish marker is
//     the original defect. Against the REAL daemon the marker answers the same
//     internal_error, non-blocking, so that alone would not hang — but the record
//     is the daemon's own terminal statement and must end the call without a
//     second round trip at all.
//
// MUTATION (what actually goes red, and how — VERIFIED by running each). The
// mock marker below answers 200 with a DISTINCT error body and counts its hits.
// Both plausible regressions fail on the SAME decode error, because the record's
// object `data` cannot be read as a log line's string `data`:
//
//   - removing the "stream == error" arm (the pre-HIGH-2 client): the record
//     falls into the log branch and Exec fails with
//     `decode a log record: json: cannot unmarshal object into ... logRecord.data of type string`.
//   - mutating the arm to skip the record: identical, because the record still
//     reaches the log branch.
//
// So the shape and the timing are guarded together, not independently, and the
// test does NOT prove `markerHits == 0` on a path the client could reach today —
// `markerHits` is a guard for any future mutation that handles the record
// without returning. It also does not reproduce a 5-minute hang: the marker
// answers 200, so pollFinish would return on its first answer. The 409-forever
// hang is guarded in httpapi (TestFinishMarkerAnswersTheFailureNot409).
func TestExecFailsFastOnAnErrorRecordInTheStream(t *testing.T) {
	var markerHits atomic.Int32
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, `{"command":{"id":"cmd_1","name":"/bin/sh","args":[],"cwd":"/",`+
				`"sessionId":"sess_sb-7","exitCode":null,"startedAt":1}}`+"\n")
			io.WriteString(w, `{"stream":"stdout","data":"partial\n"}`+"\n")
			// The terminal failure record, in the SDK's exact shape.
			io.WriteString(w, `{"stream":"error","data":{"code":"internal_error","message":`+
				`"command \"cmd_1\": the exit code could not be obtained"}}`+"\n")
			return
		}
		markerHits.Add(1)
		// A DISTINCT body: if the client wrongly polls, the failure it reports is
		// this one, and the hit count proves it went there at all.
		io.WriteString(w, `{"error":{"code":"internal_error","message":"marker was asked"}}`)
	})

	var stdout bytes.Buffer
	c.interval = time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	start := time.Now()
	code, err := c.Exec(ctx, "sess_sb-7", []string{"/bin/sh"}, &stdout, io.Discard)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("Exec reported success with code %d; an error record names a failure, "+
			"so it must never be read as a clean finish", code)
	}
	if code != -1 {
		t.Errorf("Exec returned code %d with an error, want -1", code)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("Exec error = %v (%T), want a *Error carrying the daemon's code and message: "+
			"the stream record was not read as the failure it declares", err, err)
	}
	if apiErr.Code != "internal_error" {
		t.Errorf("error code = %q, want %q", apiErr.Code, "internal_error")
	}
	if want := `command "cmd_1": the exit code could not be obtained`; apiErr.Message != want {
		t.Errorf("error message = %q, want the stream record's own message %q: the marker's "+
			"body would be a different string", apiErr.Message, want)
	}
	if hits := markerHits.Load(); hits != 0 {
		t.Errorf("the finish marker was asked %d times; an error record is already final", hits)
	}
	if elapsed >= time.Second {
		t.Errorf("Exec took %s; an error record must end the call immediately", elapsed)
	}
	if stdout.String() != "partial\n" {
		t.Errorf("stdout = %q, want %q: the output read before the failure still belongs "+
			"to the user", stdout.String(), "partial\n")
	}
}

// TestExecReportsTheSDKErrorRecordEvenWithoutOutput: the failure is reportable
// when it is the FIRST record after the metadata, not only when a chunk preceded
// it. A daemon that fails before producing output must still name the failure.
func TestExecReportsTheSDKErrorRecordEvenWithoutOutput(t *testing.T) {
	var markerHits atomic.Int32
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, `{"command":{"id":"cmd_2","name":"/bin/sh","args":[],"cwd":"/",`+
				`"sessionId":"sess_sb-7","exitCode":null,"startedAt":1}}`+"\n")
			io.WriteString(w, `{"stream":"error","data":{"code":"internal_error","message":`+
				`"command \"cmd_2\": the exit code could not be obtained"}}`+"\n")
			return
		}
		markerHits.Add(1)
		io.WriteString(w, `{"error":{"code":"internal_error","message":"marker was asked"}}`)
	})

	code, err := c.Exec(context.Background(), "sess_sb-7", []string{"/bin/sh"}, io.Discard, io.Discard)
	if err == nil || code != -1 {
		t.Fatalf("Exec returned (%d, %v), want (-1, an error)", code, err)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "internal_error" {
		t.Fatalf("error = %v, want *Error with code internal_error", err)
	}
	if hits := markerHits.Load(); hits != 0 {
		t.Errorf("the finish marker was asked %d times", hits)
	}
}
