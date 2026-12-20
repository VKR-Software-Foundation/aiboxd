package client

// Behaviour that needs an unexported identifier: the two seams the poll loop and
// the request timeout are driven through.
//
// Everything else about this package is checked from internal/adapters/outbound/client/tests,
// against the wire. The three tests here are the exception because they are
// ABOUT the seam rather than about the wire:
//
//   - TestStartDetachedIsBoundedByTheClientTimeout shortens the request timeout
//     so a stalled server is proven to be bounded in 50ms instead of 2 minutes.
//   - TestExecPollsTheFinishMarkerInsteadOfReadingATruncatedStream and
//     TestExecFailsFastOnAnErrorRecordInTheStream shorten the poll interval so
//     the retry loop completes inside the test.
//
// The cap is two files (this one and harness_test.go) — internal/adapters/outbound/client/tests/
// imports_test.go enforces it — and this is the only one, because the seams are
// the only unexported surface the wire tests genuinely cannot reach.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// setTimeout shortens the per-request timeout, so a test can prove a stalled
// daemon is bounded without waiting out the production default.
func (c *Client) setTimeout(d time.Duration) { c.timeout = d }

// setPollInterval shortens the wait between finish-marker polls, so the retry
// loop finishes inside a test.
func (c *Client) setPollInterval(d time.Duration) { c.interval = d }

// newClient starts a server and returns a client pointed at it, the same shape
// internal/adapters/outbound/client/tests' helper has. It is duplicated rather than shared because
// an external test package cannot import an in-package test file.
func newClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(srv.URL, "test-token", srv.Client())
}

// This file pins Exec, which is the one method with a PROTOCOL rather than a
// single request: POST with wait:true opens the NDJSON stream
// (handlers_command.go:150-156, 159-325), the records on it are
// {stream,data} lines (command_registry.go:46-49), and the finish record is the
// last line. The SDK's own client reads it that way (api-client.js:256-288), and
// this is the simpler client for a human.
//
// The server below is a hand-written stand-in for that handler, with one
// deliberate property: the log record BEFORE the finish record, with the two
// separated by a rendezvous. That is what lets the incremental test be causal
// rather than racy — see TestExecWritesEachLogRecordAsItArrives.

// streamServer is a fake POST .../cmd that answers the waiting form.
//
// gate, when non-nil, BLOCKS the server after the first log record until the test
// releases it. That is what makes the incremental assertion causal: the client is
// still reading the body, the command has not finished, and the test can look at
// what the client has already written. A test that instead observed from the
// server's own goroutine would race the client's read and could pass for a
// buffering client by luck.
type streamServer struct {
	mu      sync.Mutex
	gotPath string
	gotBody map[string]any
	logs    []string // the raw NDJSON lines, in order
	gate    chan struct{}
}

// handler is the stand-in for handleCommand's waiting form.
func (s *streamServer) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.gotPath = r.URL.Path
		_ = jsonDecode(r.Body, &s.gotBody)
		s.mu.Unlock()

		fl, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		write := func(line string) {
			io.WriteString(w, line+"\n")
			if fl != nil {
				fl.Flush()
			}
			s.mu.Lock()
			s.logs = append(s.logs, line)
			s.mu.Unlock()
		}

		// Line 1: the metadata record, exitCode null (validators.js:146).
		write(`{"command":{"id":"cmd_1","name":"/bin/sh","args":["-c","echo hi"],` +
			`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":null,"startedAt":1}}`)
		// The output, before anything says the command is over.
		write(`{"stream":"stdout","data":"hello from the guest\n"}`)
		if s.gate != nil {
			// Hold the stream open: the command has NOT finished, and a client
			// that writes as it reads has already handed the line to its writer.
			<-s.gate
		}
		write(`{"stream":"stderr","data":"a warning\n"}`)
		// The finish record: the same command, now with a number.
		write(`{"command":{"id":"cmd_1","name":"/bin/sh","args":["-c","echo hi"],` +
			`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":7,"startedAt":1}}`)
	}
}

// jsonDecode is a one-line helper so the handler reads as wire work.
func jsonDecode(r io.Reader, v any) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// TestExecStreamsEachLogRecordAsItArrives is the INCREMENTAL requirement, made
// causal instead of timing-based.
//
// The server holds the stream open after the first log record and BEFORE the
// finish record. A goroutine running Exec is therefore still blocked reading the
// body, the command has not finished, and the test looks at what the client's
// writer already holds. A client that collected the records and wrote them once the
// body ended has an empty writer there, and the user would see nothing until the
// guest exited — the defect streaming exists to prevent, and the one `sandbox exec`
// was rewritten to stop doing on the in-process path (sandbox.go:1029-1041).
//
// MUTATION: buffer the log records and write them after the body ends → red here,
// because stdout is empty while the server is gated.
func TestExecStreamsEachLogRecordAsItArrives(t *testing.T) {
	srv := &streamServer{gate: make(chan struct{})}
	c := newClient(t, srv.handler())

	var stdout = signalWriter{wrote: make(chan struct{})}
	var stderr signalWriter
	done := make(chan struct{})
	var code int
	var execErr error
	go func() {
		defer close(done)
		code, execErr = c.Exec(context.Background(), "sess_sb-7",
			[]string{"/bin/sh", "-c", "echo hi"}, &stdout, &stderr)
	}()

	// Wait for the first record to reach the writer. This is the ONLY timing in the
	// test, and it is a wait with a deadline rather than a sleep: if the client
	// never writes while the stream is open, the timeout fires and the failure says
	// so.
	select {
	case <-stdout.wrote:
	case <-time.After(5 * time.Second):
		close(srv.gate)
		<-done
		t.Fatalf("nothing reached stdout while the stream was still open; the client " +
			"buffered the body instead of writing each record as it arrives")
	}

	if got, want := stdout.String(), "hello from the guest\n"; got != want {
		t.Errorf("stdout held %q while the stream was still open, want %q", got, want)
	}

	// Release the rest: the warning and the finish record.
	close(srv.gate)
	<-done
	if execErr != nil {
		t.Fatalf("Exec: %v", execErr)
	}
	if code != 7 {
		t.Fatalf("Exec returned exit code %d, want 7 (the finish record's number)", code)
	}
	if got, want := stderr.String(), "a warning\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

// signalWriter records what was written and closes wrote on the FIRST write, so a
// test can observe the writer's state while the stream is still open without a
// sleep and without a race. A nil wrote means "record only".
type signalWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wrote chan struct{}
	once  sync.Once
}

func (s *signalWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.buf.Write(p)
	if s.wrote != nil {
		s.once.Do(func() { close(s.wrote) })
	}
	return n, err
}

func (s *signalWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// TestExecRoutesEachStreamToItsOwnWriter is the second half of "write data to the
// matching writer": stdout's records must not land on stderr and vice versa.
//
// MUTATION: write every record to stdout → red on the stderr assertion.
func TestExecRoutesEachStreamToItsOwnWriter(t *testing.T) {
	srv := &streamServer{}
	c := newClient(t, srv.handler())

	var stdout, stderr bytes.Buffer
	if _, err := c.Exec(context.Background(), "sess_sb-7", []string{"/bin/sh"}, &stdout, &stderr); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got, want := stdout.String(), "hello from the guest\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got, want := stderr.String(), "a warning\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

// TestExecReturnsTheCommandsExitCode is the pass-through rule. A zero exit is a
// legitimate answer for SOME commands and is why "always 0" must be caught by a
// non-zero fixture rather than by the presence of a number.
//
// MUTATION: always return 0 → red (got 0, want 7).
func TestExecReturnsTheCommandsExitCode(t *testing.T) {
	srv := &streamServer{}
	c := newClient(t, srv.handler())

	code, err := c.Exec(context.Background(), "sess_sb-7", []string{"/bin/sh"}, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if code != 7 {
		t.Errorf("Exec returned %d, want 7: the command's own status is what the CLI must "+
			"exit with", code)
	}
}

// TestExecSendsWaitTrueAndTheServerRequestBody pins the request: the route
// selects the NDJSON form by the PRESENCE of `wait` (handlers_command.go:150,
// 45-48), so a client that omitted it would receive the detached metadata and a
// 200 that streams nothing at all. The names are the server's
// commandRequest (handlers_command.go:39-56), whose decodeJSON rejects unknown
// fields.
//
// MUTATION: omit wait (send the detached form) → the stand-in still streams, so
// this test's own guard is the body assertion; additionally assert the first
// element of args → red if the argv is flattened differently.
func TestExecSendsWaitTrueAndTheServerRequestBody(t *testing.T) {
	srv := &streamServer{}
	c := newClient(t, srv.handler())

	if _, err := c.Exec(context.Background(), "sess_sb-7", []string{"/bin/sh", "-c", "echo hi"},
		io.Discard, io.Discard); err != nil {
		t.Fatalf("Exec: %v", err)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.gotPath != "/v2/sandboxes/sessions/sess_sb-7/cmd" {
		t.Errorf("Exec sent %s, want /v2/sandboxes/sessions/sess_sb-7/cmd", srv.gotPath)
	}
	if srv.gotBody["wait"] != true {
		t.Errorf("the cmd request has wait=%v; without wait:true the daemon answers the "+
			"detached form and nothing is streamed", srv.gotBody["wait"])
	}
	if srv.gotBody["command"] != "/bin/sh" {
		t.Errorf("the cmd request has command=%v, want %v", srv.gotBody["command"], "/bin/sh")
	}
	args, ok := srv.gotBody["args"].([]any)
	if !ok || len(args) != 2 || args[0] != "-c" || args[1] != "echo hi" {
		t.Errorf("the cmd request has args=%v, want [-c echo hi]; the name was taken from "+
			"argv[0] and must not be repeated in args", srv.gotBody["args"])
	}
}

// TestExecRefusesWhenNoFinishRecordArrives is the "do not invent a 0" rule: a
// stream that ends without an exit code is a failure of this client, not a
// command that exited zero. A fake that returns 0 there would make a daemon that
// died mid-stream look like a successful command in a pipeline.
//
// MUTATION: return 0 when the loop ends without an exit code → red.
func TestExecRefusesWhenNoFinishRecordArrives(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, `{"command":{"id":"cmd_1","name":"/bin/sh","args":[],"cwd":"/",`+
			`"sessionId":"sess_sb-7","exitCode":null,"startedAt":1}}`+"\n")
		io.WriteString(w, `{"stream":"stdout","data":"partial\n"}`+"\n")
		// The body simply ends: no finish record.
	})

	var stdout bytes.Buffer
	code, err := c.Exec(context.Background(), "sess_sb-7", []string{"/bin/sh"}, &stdout, io.Discard)
	if err == nil {
		t.Fatalf("a stream with no finish record reported success with code %d; a truncated "+
			"stream must be an error, never a fake 0", code)
	}
	if code != -1 {
		t.Errorf("Exec returned code %d with an error, want -1: the caller must not be able "+
			"to mistake a truncated stream for a status", code)
	}
}

// TestExecPollsTheFinishMarkerInsteadOfReadingABluetoothStream pins the two-step
// protocol from the brief: when the POST's stream carries no finish record, the
// client asks the finish marker GET .../cmd/{id} rather than giving up. The
// server here answers the POST with metadata and one log line and NOTHING else —
// the truncated-stream shape the SDK recovers from (api-client.js:278-290) — and
// the marker carries the number.
//
// MUTATION: ignore the marker (never poll) → red, because the stream alone has no
// exit code. Use the POST's id rather than the one the marker is addressed with →
// red on the requested path.
func TestExecPollsTheFinishMarkerInsteadOfReadingATruncatedStream(t *testing.T) {
	var mu sync.Mutex
	var pollPaths []string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/cmd" {
			w.Header().Set("Content-Type", "application/x-ndjson")
			io.WriteString(w, `{"command":{"id":"cmd_9","name":"/bin/sh","args":[],"cwd":"/",`+
				`"sessionId":"sess_sb-7","exitCode":null,"startedAt":1}}`+"\n")
			io.WriteString(w, `{"stream":"stdout","data":"ok\n"}`+"\n")
			return
		}
		mu.Lock()
		pollPaths = append(pollPaths, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		// The finish marker: exitCode is a NUMBER here (handlers_command.go:448).
		io.WriteString(w, `{"command":{"id":"cmd_9","name":"/bin/sh","args":[],"cwd":"/",`+
			`"sessionId":"sess_sb-7","exitCode":3,"startedAt":1}}`)
	})

	var stdout bytes.Buffer
	c.setPollInterval(time.Millisecond)
	code, err := c.Exec(context.Background(), "sess_sb-7", []string{"/bin/sh"}, &stdout, io.Discard)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if code != 3 {
		t.Errorf("Exec returned %d, want 3 (the finish marker's number)", code)
	}
	if stdout.String() != "ok\n" {
		t.Errorf("stdout = %q, want %q: the stream's output still has to reach the writer",
			stdout.String(), "ok\n")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(pollPaths) == 0 {
		t.Fatal("the client never asked the finish marker for the exit code")
	}
	if want := "/v2/sandboxes/sessions/sess_sb-7/cmd/cmd_9?wait=true"; pollPaths[len(pollPaths)-1] != want {
		t.Errorf("the last poll asked %s, want %s", pollPaths[len(pollPaths)-1], want)
	}
}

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
// hang is guarded in internal/adapters/inbound/daemon/tests (TestFinishMarkerAnswersTheFailureNot409).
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

// TestStartDetachedIsBoundedByTheClientTimeout is the anti-hang rule: starting a
// detached command is a small request/response, so a daemon that accepts the
// connection and never answers must fail the call rather than hang it forever.
//
// THE CALL USES context.Background() DELIBERATELY, the way the CLI does. A client
// that cleared its Timeout for every request would leave nothing bounding this
// one — the caller supplied no deadline, and the probe-level guard here is the
// only one there is.
//
// MUTATION: clear the client Timeout on this path (httpc.Timeout = 0) → red,
// because the call hangs until the test's own 5s context gives up instead of
// returning a timeout error at ~50ms.
func TestStartDetachedIsBoundedByTheClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Longer than the client's timeout, so the client must give up first. The
		// server stops early when the client hangs up, so the 2s is an upper
		// bound on the HANDLER's wait, not on the assertion: the test asserts on
		// how fast the CLIENT returns, below.
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)

	c := New(srv.URL, "test-token", srv.Client())
	c.setTimeout(50 * time.Millisecond)

	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := c.StartDetached(context.Background(), "sess_sb-7", []string{"/bin/sh"}, false)
		done <- err
	}()

	select {
	case err := <-done:
		// The CLIENT returned; the server's own wait is not what was measured.
		// Anything near the 2s handler wait means the call was not bounded.
		if el := time.Since(start); el > time.Second {
			t.Errorf("StartDetached took %s to give up on a stalled daemon with a 50ms "+
				"client timeout; the timeout is not applied to this path", el)
		}
		if err == nil {
			t.Fatal("a stalled daemon was reported as a started command")
		}
		if !errors.Is(err, context.DeadlineExceeded) && !isTimeout(err) {
			t.Errorf("StartDetached failed with %v, want a timeout: the call must be bounded "+
				"by the client timeout rather than wait for a daemon that never answers", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StartDetached hung: a plain request/response call with no caller deadline " +
			"must still be bounded by the client's own timeout")
	}
}

// isTimeout reports whether err is a net timeout, which is how http.Client
// surfaces its own Timeout firing (`net.Error.Timeout() == true`).
func isTimeout(err error) bool {
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) {
		return ne.Timeout()
	}
	return false
}

// This file pins StartDetached, the one method whose request body must OMIT the
// `wait` key. The route selects the detached form by the PRESENCE of that key,
// not its value (handlers_command.go:150 `if req.Wait == nil`), so a client that
// sent `wait:false` would receive a stream and a status that never terminates —
// the exact inversion of what `exec` needs. Asserting the key is ABSENT is
// therefore the assertion, not a stylistic detail.

// detachBody is the 200 body the detached form answers (handlers_command.go:152,
// CommandResponse): the command metadata with exitCode null, since nothing has
// run to completion yet (validators.js:146).
const detachBody = `{"command":{"id":"cmd_det_1","name":"/bin/sh","args":["-c","sleep 60"],` +
	`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":null,"startedAt":1700000000000}}`

// TestStartDetachedOmitsWaitAndUnwrapsTheCommand is the whole contract in one
// test: the path, the ABSENT wait key, and the unwrap.
//
// MUTATION: set Wait to &false instead of nil → red, because the key is then
// present and the daemon streams instead of detaching. Decode the body flat
// without the command unwrap → red, because the ID is "".
func TestStartDetachedOmitsWaitAndUnwrapsTheCommand(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, detachBody)
	})

	cmd, err := c.StartDetached(context.Background(), "sess_sb-7",
		[]string{"/bin/sh", "-c", "sleep 60"}, false)
	if err != nil {
		t.Fatalf("StartDetached: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/sandboxes/sessions/sess_sb-7/cmd" {
		t.Errorf("StartDetached sent %s %s, want POST /v2/sandboxes/sessions/sess_sb-7/cmd",
			gotMethod, gotPath)
	}
	// THE KEY IS ABSENT, not false. Presence is what selects the waiting form
	// (handlers_command.go:150), so the value is irrelevant and only the absence
	// proves the client asked for the detached form.
	if _, present := gotBody["wait"]; present {
		t.Errorf("the detached request carries wait=%v; the route selects the detached "+
			"form by the ABSENCE of that key, so this request would stream instead of "+
			"detach", gotBody["wait"])
	}
	if gotBody["command"] != "/bin/sh" {
		t.Errorf("the detached request has command=%v, want /bin/sh", gotBody["command"])
	}
	args, ok := gotBody["args"].([]any)
	if !ok || len(args) != 2 || args[0] != "-c" || args[1] != "sleep 60" {
		t.Errorf("the detached request has args=%v, want [-c sleep 60]", gotBody["args"])
	}
	if cmd.ID != "cmd_det_1" {
		t.Errorf("StartDetached returned id %q, want cmd_det_1: the client unwraps the body's "+
			"command key", cmd.ID)
	}
	if cmd.SessionID != "sess_sb-7" {
		t.Errorf("StartDetached returned sessionId %q, want sess_sb-7", cmd.SessionID)
	}
	if cmd.ExitCode != nil {
		t.Errorf("StartDetached returned exitCode %v on a running command; it is null until "+
			"the command finishes", *cmd.ExitCode)
	}
	if cmd.StartedAt != 1700000000000 {
		t.Errorf("StartDetached returned startedAt %d, want 1700000000000", cmd.StartedAt)
	}
}

// TestStartDetachedAttachesStdinOnlyWhenAsked pins the one optional key. The
// server models attachStdin as a *bool (handlers_command.go:54), so it must be
// SENT only when a caller asked for it: an always-present `false` would be a
// second, noisier spelling of a request nobody made.
//
// MUTATION: send attachStdin unconditionally → red on the false case.
func TestStartDetachedAttachesStdinOnlyWhenAsked(t *testing.T) {
	for _, attach := range []bool{true, false} {
		var gotBody map[string]any
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			io.WriteString(w, detachBody)
		})

		if _, err := c.StartDetached(context.Background(), "sess_sb-7",
			[]string{"/bin/cat"}, attach); err != nil {
			t.Fatalf("StartDetached(attachStdin=%v): %v", attach, err)
		}
		got, present := gotBody["attachStdin"]
		if attach && !present {
			t.Errorf("attachStdin=true was not sent: %v", gotBody)
		}
		if !attach && present {
			t.Errorf("attachStdin=%v was sent though the caller asked for no stdin: %v",
				got, gotBody)
		}
	}
}

// TestStartDetachedSurfacesTheDaemonCode keeps the non-2xx rule: a refused start
// is a *Error carrying the daemon's code, and never a zero Command presented as a
// started one.
//
// MUTATION: return the zero Command with a nil error on a 4xx → red.
func TestStartDetachedSurfacesTheDaemonCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":{"code":"sandbox_stopped","message":"the sandbox is stopped"}}`)
	})

	cmd, err := c.StartDetached(context.Background(), "sess_sb-7", []string{"/bin/sh"}, false)
	if err == nil {
		t.Fatalf("a 409 was reported as a started command: %+v", cmd)
	}
	if cmd.ID != "" {
		t.Errorf("a refused StartDetached returned a command id %q", cmd.ID)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("the error is %T (%v), not a *daemonclient.Error", err, err)
	}
	if apiErr.Code != "sandbox_stopped" {
		t.Errorf("Error.Code = %q, want sandbox_stopped", apiErr.Code)
	}
	if !strings.Contains(apiErr.Message, "stopped") {
		t.Errorf("Error.Message = %q; the daemon's message was dropped", apiErr.Message)
	}
}

// TestStartDetachedRefusesAnEmptyArgv is the same guard Exec keeps: there is no
// command to start, and posting one would let the server answer a 400 for an
// error this client can name.
//
// MUTATION: drop the guard → the request is sent → red on the sent-path assertion.
func TestStartDetachedRefusesAnEmptyArgv(t *testing.T) {
	var sent bool
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		sent = true
		io.WriteString(w, detachBody)
	})

	if _, err := c.StartDetached(context.Background(), "sess_sb-7", nil, false); err == nil {
		t.Fatal("StartDetached(nil argv) reported success")
	}
	if sent {
		t.Error("an empty argv still reached the daemon; the client should refuse it itself")
	}
}
