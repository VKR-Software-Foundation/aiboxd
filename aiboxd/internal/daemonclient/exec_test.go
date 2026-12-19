package daemonclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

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
	c.interval = time.Millisecond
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
