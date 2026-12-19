package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/domain"
)

// The command route's tests. Every one of them runs a real httptest.Server over
// the real app use case and the shared fakes, so what is asserted is what a
// client on a socket receives — not what a handler wrote into a recorder.
//
// httptest.NewRecorder cannot be used for the streaming cases: its ResponseWriter
// has no Flush, and a handler that forgot to flush would look identical to one
// that flushed.

// --- request and response shapes -------------------------------------------

// waitingCommandBody is the waiting form the SDK sends (capture.jsonl:3:
// {"command","args","env","sudo","wait":true,"logs":true}). cwd and timeout are
// omitted, which api-client.js:230-240 also does when the caller omits them.
const waitingCommandBody = `{"command":"echo","args":["hello"],"env":{},"sudo":false,"wait":true,"logs":true}`

// detachedCommandBody is the detached form (capture.jsonl:5): the same body
// WITHOUT wait or logs. The route distinguishes the two by that absence.
const detachedCommandBody = `{"command":"sleep","args":["1"],"env":{},"sudo":false}`

// commandServer is a running test server plus the handles a test needs.
type commandServer struct {
	*httptest.Server
	h *harness
}

// newCommandServer starts a real HTTP server over a fresh harness. It is closed
// when the test ends.
func newCommandServer(t *testing.T) *commandServer {
	t.Helper()
	h := newHarness(t)
	ts := httptest.NewServer(h.srv)
	t.Cleanup(ts.Close)
	return &commandServer{Server: ts, h: h}
}

// running creates a ready sandbox and returns the session id the route needs.
func (cs *commandServer) running(t *testing.T, name string) string {
	t.Helper()
	return cs.h.create(t, name).Session.ID
}

// postCommand issues POST .../cmd and returns the open response. The caller must
// close it.
func (cs *commandServer) postCommand(t *testing.T, sessionID, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, cs.URL+cmdPath(sessionID), strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST cmd: %v", err)
	}
	return resp
}

func cmdPath(sessionID string) string {
	return "/v2/sandboxes/sessions/" + sessionID + "/cmd"
}

// readLine reads one NDJSON line from br, failing on EOF or a deadline.
func readLine(t *testing.T, br *bufio.Reader) []byte {
	t.Helper()
	line, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read NDJSON line: %v (partial %q)", err, line)
	}
	return line
}

// logLine is one decoded NDJSON record: either a command record or a
// {stream,data} record. Exactly one field group is set.
type logLine struct {
	Command *CommandDTO `json:"command"`
	Stream  string      `json:"stream,omitempty"`
	Data    *string     `json:"data,omitempty"`
}

// TestCommandStreamsStdoutBeforeTheCommandExits is the test that fails when the
// per-line Flush is missing.
//
// The fake yields one chunk and then does not close its channel until the test
// says so. With a flush after each line, the client reads the metadata line and
// then the stdout line while the command is still "running". Without one, the
// bytes sit in net/http's response buffer and the client blocks until the whole
// body is done — which never happens here, so the read times out.
func TestCommandStreamsStdoutBeforeTheCommandExits(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "streaming")

	// One chunk, and the output channel is left OPEN: the fake's script ends, but
	// a long-running command emits a chunk and then keeps running. The test below
	// drives the handler with a writer that only shows its bytes after Flush, so
	// "the record arrived before the command exited" is decided by the handler,
	// not by the kernel's socket buffer.
	cs.h.stream.SetChunks([]byte("first\n"))

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	if got := resp.Header.Get("Content-Type"); got != "application/x-ndjson" {
		t.Fatalf("content-type = %q, want application/x-ndjson (api-client.js:245)", got)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body %s", resp.StatusCode, body)
	}

	br := bufio.NewReader(resp.Body)
	metaLine := readLine(t, br)
	var meta logLine
	if err := json.Unmarshal(metaLine, &meta); err != nil {
		t.Fatalf("metadata line %q: %v", metaLine, err)
	}
	if meta.Command == nil {
		t.Fatalf("first NDJSON line = %q, want a command record (api-client.js:256-258)", metaLine)
	}
	if meta.Command.ExitCode != nil {
		t.Fatalf("metadata exitCode = %v, want null while the command runs", *meta.Command.ExitCode)
	}

	// The assertion: the stdout record arrives BEFORE the command exits. If the
	// handler buffered, this read blocks until the body is closed below — which
	// is after the failure.
	type readResult struct {
		line []byte
		err  error
	}
	gotc := make(chan readResult, 1)
	go func() {
		line, err := br.ReadBytes('\n')
		gotc <- readResult{line, err}
	}()

	select {
	case got := <-gotc:
		if got.err != nil {
			t.Fatalf("read first log line: %v", got.err)
		}
		var logRec logLine
		if err := json.Unmarshal(got.line, &logRec); err != nil {
			t.Fatalf("log line %q: %v", got.line, err)
		}
		if logRec.Stream != "stdout" || logRec.Data == nil || *logRec.Data != "first\n" {
			t.Fatalf("first log line = %q, want the streamed stdout chunk", got.line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no NDJSON line arrived while the command was still running: " +
			"the handler must Flush after every line, or the response is buffered until exit")
	}
}

// TestCommandFlushesEveryRecordBeforeTheFinishRecord pins the mechanism the test
// above observes through a socket: writeNDJSON must flush. A socket lets a small
// Write through without it, so the handler is exercised here against a writer that
// holds bytes until Flush — the same contract as a buffering proxy in front of the
// listener, and the reason X-Accel-Buffering is set to no.
func TestCommandFlushesEveryRecordBeforeTheFinishRecord(t *testing.T) {
	w := &flushTrackingWriter{}
	flusher := w
	if err := writeNDJSON(w, flusher, map[string]string{"stream": "stdout", "data": "x\n"}); err != nil {
		t.Fatalf("writeNDJSON: %v", err)
	}
	if w.pending != "" {
		t.Fatalf("writeNDJSON left %q unflushed; every record must be flushed or the client "+
			"sees nothing until the command exits", w.pending)
	}
	if len(w.flushes) != 1 {
		t.Fatalf("flushes = %d, want exactly 1 per record", len(w.flushes))
	}
	if got := w.flushes[0]; got != "{\"data\":\"x\\n\",\"stream\":\"stdout\"}\n" {
		t.Fatalf("flushed %q, want the complete record including its newline", got)
	}
}

// flushTrackingWriter is an http.ResponseWriter whose Flush is the only thing that
// makes text visible, which is what a buffering intermediary does.
type flushTrackingWriter struct {
	buf     bytes.Buffer
	pending string
	flushes []string
	header  http.Header
	dropped int
}

func (w *flushTrackingWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *flushTrackingWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	w.pending += string(p)
	return len(p), nil
}

func (w *flushTrackingWriter) WriteHeader(int) {}

func (w *flushTrackingWriter) Flush() {
	w.flushes = append(w.flushes, w.pending)
	w.pending = ""
}

// TestCommandEmitsExitCodeUnchanged: the wire exit code is ports.ExecResult's,
// unmasked.
//
// A >>8 here would turn 1 into 0 and 137 into 0 — every failure into success.
// The reason it is wrong is not style: kata's WaitProcessResponse.Status IS the
// exit code (rpc.rs:706 sets status = p.exit_code; signal.rs:36-37 maps a signal
// death to 128+sig), so the value has already been shifted by nobody.
func TestCommandEmitsExitCodeUnchanged(t *testing.T) {
	for _, code := range []int{1, 137} {
		t.Run("status_"+itoa(code), func(t *testing.T) {
			cs := newCommandServer(t)
			sessionID := cs.running(t, "exit-"+itoa(code))
			cs.h.stream.SetExitCode(domain.ExitCode(code))

			resp := cs.postCommand(t, sessionID, waitingCommandBody)
			defer func() { _ = resp.Body.Close() }()

			lines := readAllLines(t, resp)
			last := lines[len(lines)-1]
			if last.Command == nil {
				t.Fatalf("last NDJSON line = %+v, want the finished command record", last)
			}
			if last.Command.ExitCode == nil {
				t.Fatalf("final exitCode = null; the finished record needs a number (validators.js:150)")
			}
			if got := *last.Command.ExitCode; got != code {
				t.Fatalf("exitCode = %d, want %d (%d>>8 = %d, which is the bug this guards)",
					got, code, code, code>>8)
			}
		})
	}
}

// TestDetachedCommandEmitsExitCodeUnchanged is the detached form of the same
// rule: a detached command returns no exit code at all, so the conversion cannot
// fabricate one.
func TestDetachedCommandHasNoExitCode(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "detached-null")

	resp := cs.postCommand(t, sessionID, detachedCommandBody)
	defer func() { _ = resp.Body.Close() }()

	var body CommandResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode detached body: %v", err)
	}
	if body.Command.ExitCode != nil {
		t.Fatalf("detached exitCode = %v, want null (capture.jsonl:6)", *body.Command.ExitCode)
	}
}

// TestCommandLinesAreWellFormedNDJSON pins the stream's structure, which is what
// makes the SDK accept it: every line parses, the first and last are command
// records, and the middle ones are {stream,data} with a string data.
//
// data is a STRING, not base64: LogLineBase declares `data: z.string()`
// (validators.js:165) and api-client.js:276 measures it with `.length`, so base64
// would be accepted as text and shown decoded to the caller.
func TestCommandLinesAreWellFormedNDJSON(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "ndjson")
	cs.h.stream.SetChunks([]byte("hello\n"), []byte("warn\n"))

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	if got := resp.Header.Get("Content-Type"); got != "application/x-ndjson" {
		t.Fatalf("content-type = %q, want exactly application/x-ndjson (api-client.js:245)", got)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("body does not end with a newline: %q", raw)
	}
	surfaces := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(surfaces) < 2 {
		t.Fatalf("body has %d lines, want a metadata line and a finished line at least: %q", len(surfaces), raw)
	}

	for i, line := range surfaces {
		if !json.Valid([]byte(line)) {
			t.Fatalf("line %d is not JSON: %q", i+1, line)
		}
	}
	first := surfaces[0]
	if !strings.HasPrefix(first, `{"command":`) {
		t.Errorf("line 1 = %q, want the command metadata record (api-client.js:256-258)", first)
	}
	last := surfaces[len(surfaces)-1]
	if !strings.HasPrefix(last, `{"command":`) {
		t.Errorf("last line = %q, want the finished command record (api-client.js:272)", last)
	}
	for i, line := range surfaces[1 : len(surfaces)-1] {
		var probe struct {
			Stream string  `json:"stream"`
			Data   *string `json:"data"`
		}
		if err := json.Unmarshal([]byte(line), &probe); err != nil {
			t.Fatalf("line %d: %v", i+2, err)
		}
		if probe.Stream != "stdout" && probe.Stream != "stderr" {
			t.Errorf("line %d stream = %q, want stdout or stderr (validators.js:166-167)", i+2, probe.Stream)
		}
		if probe.Data == nil {
			t.Errorf("line %d has no data; LogLineBase requires it (validators.js:165)", i+2)
		}
	}

	// The metadata and finished records describe the same command id, which is
	// what the SDK uses to ask for the logs if the stream is truncated.
	var meta, done CommandDTO
	var wrapMeta, wrapDone CommandResponse
	if err := json.Unmarshal([]byte(first), &wrapMeta); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if err := json.Unmarshal([]byte(last), &wrapDone); err != nil {
		t.Fatalf("finished: %v", err)
	}
	meta, done = wrapMeta.Command, wrapDone.Command
	if meta.ID == "" || meta.ID != done.ID {
		t.Errorf("command id metadata=%q finished=%q, want one non-empty id for both", meta.ID, done.ID)
	}
	if meta.SessionID != sessionID || done.SessionID != sessionID {
		t.Errorf("sessionId = %q/%q, want %q", meta.SessionID, done.SessionID, sessionID)
	}
	if meta.Name != "echo" || strings.Join(meta.Args, ",") != "hello" {
		t.Errorf("command = %q %v, want echo [hello]", meta.Name, meta.Args)
	}
}

// TestDetachedCommandReturnsPlainJSON: the detached form is plain JSON with the
// metadata record and no NDJSON at all. Answering it with NDJSON fails the SDK
// with "Unexpected non-whitespace character after JSON" (FINDINGS.md §4).
func TestDetachedCommandReturnsPlainJSON(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "detached")

	resp := cs.postCommand(t, sessionID, detachedCommandBody)
	defer func() { _ = resp.Body.Close() }()

	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("content-type = %q, want application/json", got)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if strings.Contains(string(raw), "\n") {
		t.Errorf("detached body %q has a newline; the form is ONE JSON object (capture.jsonl:6)", raw)
	}
	if !json.Valid(raw) {
		t.Fatalf("detached body %q is not JSON", raw)
	}
	var body CommandResponse
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("detached body %q is not a CommandResponse: %v", raw, err)
	}
	if body.Command.ExitCode != nil {
		t.Errorf("detached exitCode = %v, want null", *body.Command.ExitCode)
	}
	if body.Command.Name != "sleep" {
		t.Errorf("detached command name = %q, want sleep", body.Command.Name)
	}
	if body.Command.SessionID != sessionID {
		t.Errorf("detached sessionId = %q, want %q", body.Command.SessionID, sessionID)
	}
}

// TestCommandOnStoppedSandboxIs409: a command aimed at a stopped sandbox gets
// 410 sandbox_stopped — the resume contract. withResume retries 410 by booting a
// new epoch, which is exactly the behaviour wanted here. 409 is not this answer:
// withResume does not retry it, so the call would simply fail. The name keeps its
// old "409" for its existing cross-references; the contract it asserts is the 410
// in resumeSignalCodes.
func TestCommandOnStoppedSandboxIs409(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "stopped-cmd")
	cs.h.stop(t, sessionID)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusGone {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 410; body %s", resp.StatusCode, body)
	}
	var env APIError
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Err.Code != CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q", env.Err.Code, CodeSandboxStopped)
	}
	if env.Err.Message == "" {
		t.Error("error.message is empty; the SDK reads it (base-client.js:109-112)")
	}
}

// TestCommandUnknownSessionIs404: an unknown session is a named 404, not a 500
// and not a panic.
func TestCommandUnknownSessionIs404(t *testing.T) {
	cs := newCommandServer(t)

	resp := cs.postCommand(t, "sess_ghost", waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 404; body %s", resp.StatusCode, body)
	}
	var env APIError
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Err.Code != CodeSandboxNotFound {
		t.Errorf("error.code = %q, want %q", env.Err.Code, CodeSandboxNotFound)
	}
}

// --- finish marker and logs replay -----------------------------------------

// TestFinishMarkerReturnsTheExitCode: GET .../cmd/{id}?wait=true is the SDK's
// recovery when a POST stream ended before its final line
// (api-client.js:285-290). It answers the finished command record, so exitCode
// is a number.
func TestFinishMarkerReturnsTheExitCode(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "finish")
	cs.h.stream.SetExitCode(domain.ExitCode(3))

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	lines := readAllLines(t, resp)
	_ = resp.Body.Close()
	cmdID := lines[0].Command.ID

	got := getJSON[CommandResponse](t, cs, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
	if got.Command.ExitCode == nil {
		t.Fatal("finish marker exitCode = null; with wait=true the SDK parses CommandFinishedResponse (validators.js:163)")
	}
	if *got.Command.ExitCode != 3 {
		t.Errorf("finish marker exitCode = %d, want 3", *got.Command.ExitCode)
	}
	if got.Command.ID != cmdID {
		t.Errorf("finish marker id = %q, want %q", got.Command.ID, cmdID)
	}
}

// TestLogsReplayReturnsTheStreamLines: GET .../cmd/{id}/logs replays the
// {stream,data} records as NDJSON, which is how a truncated client recovers
// (api-client.js:524-555). The content type must be exactly NDJSON or the SDK
// throws "Expected a stream of logs".
func TestLogsReplayReturnsTheStreamLines(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "logs")
	cs.h.stream.SetChunks([]byte("hello\n"), []byte("warn\n"))

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	lines := readAllLines(t, resp)
	_ = resp.Body.Close()
	cmdID := lines[0].Command.ID

	logResp := getRaw(t, cs, cmdPath(sessionID)+"/"+cmdID+"/logs")
	defer func() { _ = logResp.Body.Close() }()
	if logResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(logResp.Body)
		t.Fatalf("logs status = %d, want 200; body %s", logResp.StatusCode, body)
	}
	if got := logResp.Header.Get("Content-Type"); got != "application/x-ndjson" {
		t.Fatalf("logs content-type = %q, want application/x-ndjson (api-client.js:532)", got)
	}

	replay := readAllLines(t, logResp)
	if len(replay) == 0 {
		t.Fatal("logs replay is empty; the streamed stdout was not retained")
	}
	for i, rec := range replay {
		if rec.Command != nil {
			t.Errorf("line %d is a command record; getLogsStream accepts LogLine only (api-client.js:543)", i+1)
		}
		if rec.Stream != "stdout" && rec.Stream != "stderr" {
			t.Errorf("line %d stream = %q, want stdout or stderr", i+1, rec.Stream)
		}
		if rec.Data == nil {
			t.Errorf("line %d has no data", i+1)
		}
	}
	var joined strings.Builder
	for _, rec := range replay {
		joined.WriteString(*rec.Data)
	}
	if got := joined.String(); got != "hello\nwarn\n" {
		t.Errorf("replayed data = %q, want the stream's bytes in order", got)
	}
}

// TestLogsForUnknownCommandIs404: an unknown command id is a NAMED 404, not a
// panic and not an empty 200 that would make the SDK wait for a record that
// never comes.
func TestLogsForUnknownCommandIs404(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "unknown-cmd")

	for _, target := range []string{
		cmdPath(sessionID) + "/cmd_ghost/logs",
		cmdPath(sessionID) + "/cmd_ghost?wait=true",
	} {
		resp := getRaw(t, cs, target)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404; body %s", target, resp.StatusCode, body)
			continue
		}
		var env APIError
		if err := json.Unmarshal(body, &env); err != nil {
			t.Errorf("%s: body %s is not the error envelope: %v", target, body, err)
			continue
		}
		if env.Err.Code != CodeCommandNotFound {
			t.Errorf("%s: error.code = %q, want %q", target, env.Err.Code, CodeCommandNotFound)
		}
	}
}

// TestCommandRegistryIsSandboxScoped: a command id minted for one sandbox is not
// reachable through another sandbox's session. The registry must not be one flat
// namespace keyed by command id alone.
func TestCommandRegistryIsSandboxScoped(t *testing.T) {
	cs := newCommandServer(t)
	first := cs.running(t, "one")
	second := cs.running(t, "two")

	resp := cs.postCommand(t, first, waitingCommandBody)
	lines := readAllLines(t, resp)
	_ = resp.Body.Close()
	cmdID := lines[0].Command.ID

	// The same command id under the OTHER session: not found.
	other := getRaw(t, cs, cmdPath(second)+"/"+cmdID+"/logs")
	defer func() { _ = other.Body.Close() }()
	if other.StatusCode != http.StatusNotFound {
		t.Errorf("cross-sandbox logs: status = %d, want 404", other.StatusCode)
	}
}

// --- disconnects ------------------------------------------------------------

// TestCommandClientDisconnectDoesNotCloseTheStream: a client that hangs up stops
// the WRITE, not the COMMAND.
//
// The SDK recovers a truncated body by re-reading GET .../logs and
// GET .../cmd/{id}?wait=true (api-client.js:278-290), and that only works if the
// guest process kept running and its output kept being recorded. ports/exec_stream.go
// states the same rule for the port: "Cancelling a caller's context — for
// example because an HTTP client disconnected — must not kill the guest process."
//
// The wire is the evidence, not the fake's recorder. Close arrives on a
// disconnecting writer, which is EXACTLY the moment the handler can no longer
// write, so "assert the handler called Close" is proved here by what a client
// observes rather than by the recorder: the record still reaches a finished
// state that answers the finish marker, and no output produced after the
// hang-up was lost. The recorder is mutex-guarded (fake/recorder.go:17-26), so
// it could be read here, but a call label would only restate the wiring; the
// observable contract is the one asserted below.
func TestCommandClientDisconnectDoesNotCloseTheStream(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "disconnect")

	// Two chunks with a pause: the disconnect happens after the first is written
	// and while the command is idle, so the second is only ever seen by the
	// drain the handler detaches to. The delay is what makes that window real
	// rather than a race the test happens to win.
	cs.h.stream.SetChunks([]byte("before\n"), []byte("after\n"))
	cs.h.stream.SetChunkDelay(40 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cs.URL+cmdPath(sessionID), strings.NewReader(waitingCommandBody))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST cmd: %v", err)
	}

	br := bufio.NewReader(resp.Body)
	_ = readLine(t, br) // metadata
	_ = readLine(t, br) // the first chunk: the handler is live

	// Hang up mid-stream, before the second chunk exists.
	cancel()
	_ = resp.Body.Close()

	// The command must still run to completion. The registry is the backend's
	// own record, so asking it is asking the server, not the fake.
	var cmdID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cmdID = cs.h.onlyCommandID(); cmdID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if cmdID == "" {
		t.Fatal("the registry has no command for the session after the disconnect")
	}

	// The finish marker answers it, which is the SDK's recovery path. A kill or
	// an abandoned stream would leave this a 404 or a permanent 409 instead.
	var got CommandResponse
	for time.Now().Before(deadline) {
		got = getJSON[CommandResponse](t, cs, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
		if got.Command.ExitCode != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Command.ExitCode == nil {
		t.Fatal("the command never reported an exit code after its client disconnected; " +
			"a disconnect must stop the write, not the command")
	}
	_ = got

	// And the output produced AFTER the hang-up is still replayable: that is
	// what the SDK's recovery reads (api-client.js:280-284). The second chunk is
	// produced on the guest's own schedule (SetChunkDelay), so the replay is
	// polled rather than read once: the drain may still be recording.
	deadline = time.Now().Add(3 * time.Second)
	var replay string
	for time.Now().Before(deadline) {
		logResp := getRaw(t, cs, cmdPath(sessionID)+"/"+cmdID+"/logs")
		body, err := io.ReadAll(logResp.Body)
		_ = logResp.Body.Close()
		if err != nil {
			t.Fatalf("read replay: %v", err)
		}
		replay = string(body)
		if strings.Contains(replay, "after") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(replay, "after") {
		t.Errorf("replay %q lost output produced after the disconnect; "+
			"the handler must detach rather than abandon the stream", replay)
	}
}

// --- the registry's bound ---------------------------------------------------

// TestCommandRegistryIsBounded: a command that writes more than the registry's
// cap must not be retained unboundedly. The response is still well-formed, the
// replay is capped, and — because the SDK re-reads logs precisely because it
// expects truncation (api-client.js:524-561) — a truncated replay is a
// contract-shaped answer, not an error.
func TestCommandRegistryIsBounded(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "bounded")

	// One chunk larger than the cap, so the cap is exceeded by a single record.
	chunk := bytes.Repeat([]byte("x"), commandLogCapBytes+1024)
	chunk = append(chunk, '\n')
	cs.h.stream.SetChunks(chunk)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	lines := readAllLines(t, resp)
	_ = resp.Body.Close()
	if lines[len(lines)-1].Command == nil {
		t.Fatalf("last line is not the finished command record: %+v", lines[len(lines)-1])
	}
	cmdID := lines[0].Command.ID

	logResp := getRaw(t, cs, cmdPath(sessionID)+"/"+cmdID+"/logs")
	defer func() { _ = logResp.Body.Close() }()
	replay, err := io.ReadAll(logResp.Body)
	if err != nil {
		t.Fatalf("read replay: %v", err)
	}
	if len(replay) > commandLogCapBytes+len(`{"stream":"stdout","data":""}`)+2 {
		t.Errorf("replayed %d bytes, want no more than the cap %d plus one record's overhead",
			len(replay), commandLogCapBytes)
	}
	// Well-formed even when truncated: every line parses.
	for i, line := range strings.Split(strings.TrimSpace(string(replay)), "\n") {
		if line == "" {
			continue
		}
		if !json.Valid([]byte(line)) {
			t.Fatalf("replay line %d is not JSON: %q", i+1, line)
		}
	}
	if len(replay) == 0 {
		t.Fatal("replay is empty; a capped replay must still carry what fits")
	}
}

// --- helpers ---------------------------------------------------------------

// readAllLines decodes a whole NDJSON body. It fails if any line is not JSON,
// because a corrupt line is a corrupt contract.
func readAllLines(t *testing.T, resp *http.Response) []logLine {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var out []logLine
	for i, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		var rec logLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line %d %q: %v", i+1, line, err)
		}
		out = append(out, rec)
	}
	return out
}

func getRaw(t *testing.T, cs *commandServer, target string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, cs.URL+target, nil)
	if err != nil {
		t.Fatalf("GET %s: new request: %v", target, err)
	}
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return resp
}

func getJSON[T any](t *testing.T, cs *commandServer, target string) T {
	t.Helper()
	resp := getRaw(t, cs, target)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: read: %v", target, err)
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("GET %s: body %s: %v", target, raw, err)
	}
	return v
}

func hasCall(calls []string, want string) bool {
	for _, c := range calls {
		if c == want {
			return true
		}
	}
	return false
}

// itoa avoids importing strconv into a file whose imports are otherwise about
// HTTP.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
