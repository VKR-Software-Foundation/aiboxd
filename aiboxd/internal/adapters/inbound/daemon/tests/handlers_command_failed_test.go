package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/kata"
	"aiboxd/internal/domain/sandbox"
)

// The command route's FAILED form: the exit code could not be obtained away
// from Wait, so the command has a terminal outcome that is not an exit code.
//
// Three properties, all of them what a client needs to stop waiting:
//
//  1. the NDJSON body ends with the SDK's in-band error record, not a finish
//     record (a finish record is what the client trusts, and there is no number
//     to give it);
//  2. the finish marker answers that error — not 409 command_not_finished,
//     which a polling client retries until it gives up;
//  3. the output that WAS read is still replayable, because the logs replay is
//     the SDK's recovery path for a truncated stream (api-client.js:278-290).
//
// # The record's shape is the pinned SDK's, not ours
//
// validators.js:168-179 declares the ONLY error a log stream may carry:
//
//	const LogError = z.object({
//		stream: z.literal("error"),
//		data: z.object({ code: z.string(), message: z.string() })
//	});
//
// and api-client.js:273-274 parses every recorded line with LogLine.parse,
// then throws `new StreamError(parsed.data.code, parsed.data.message, ...)`
// when `parsed.stream === "error"`. A body shaped {"error":{...}} fails the
// discriminated union and the SDK throws a ZodError instead — losing both the
// code and the message, and skipping the handler below it.

// failedCommandStream is a harness whose stream's Wait fails: the shape the
// kata adapter produces when a reader fails mid-stream (kata.ErrStreamReadFailed)
// or when the connection dies under Wait. The output channels still reach a clean
// EOF, so only Wait carries the failure.
func failedCommandStream(t *testing.T) (*commandServer, string) {
	t.Helper()
	cs := newCommandServer(t)
	sessionID := cs.running(t, "failed")
	cs.h.stream.SetChunks([]byte("partial\n"))
	cs.h.stream.SetExitCode(0) // what a swallowed failure would have reported
	cs.h.stream.FailWait(kata.ErrStreamReadFailed)
	return cs, sessionID
}

// TestCommandStreamEndsWithTheSDKErrorRecord is the mutation guard for the error
// record's SHAPE.
//
// It pins the exact wire object, so the two ways to get it wrong both fail:
// emitting {"error":{"code","message"}} (the envelope, which the SDK's union
// rejects) and emitting a finish record with a code. The key sets are pinned too,
// because validators.js:168-179 declares an exact object with exactly
// stream + data{code,message}.
func TestCommandStreamEndsWithTheSDKErrorRecord(t *testing.T) {
	cs, sessionID := failedCommandStream(t)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	body := string(raw)
	if strings.Contains(body, `"exitCode":0`) {
		t.Fatalf("a record carries exitCode 0 over a stream whose code is unknown\nbody: %s", body)
	}
	// The envelope is NOT a log record: the SDK's discriminated union has no such
	// member, so this line would be parsed as a ZodError mid-stream.
	if strings.Contains(body, `{"error":`) {
		t.Fatalf("the body carries the {error} envelope, which the SDK's LogLine union "+
			"rejects (validators.js:168-179)\nbody: %s", body)
	}

	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	last := lines[len(lines)-1]
	var rec map[string]json.RawMessage
	if err := json.Unmarshal([]byte(last), &rec); err != nil {
		t.Fatalf("last record %q: %v", last, err)
	}
	// Exactly the two keys LogError declares.
	if got := keysOf(rec); len(got) != 2 || !hasKey(got, "stream") || !hasKey(got, "data") {
		t.Fatalf("error record has keys %v, want exactly [stream data]; the SDK's LogError "+
			"is an exact object", keysOf(rec))
	}
	var stream string
	if err := json.Unmarshal(rec["stream"], &stream); err != nil || stream != "error" {
		t.Fatalf(`stream = %s, want "error" (the log stream that means "the command failed")`,
			rec["stream"])
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(rec["data"], &data); err != nil {
		// A string here is a LOG line's data, and LogError.data is an object.
		t.Fatalf("data = %s, want an OBJECT {code,message}: LogError.data is not a string "+
			"(validators.js:170-173)", rec["data"])
	}
	if got := keysOf(data); len(got) != 2 || !hasKey(got, "code") || !hasKey(got, "message") {
		t.Fatalf("error data has keys %v, want exactly [code message]", keysOf(data))
	}
	var code, message string
	if err := json.Unmarshal(data["code"], &code); err != nil {
		t.Fatalf("data.code = %s, want a string", data["code"])
	}
	if err := json.Unmarshal(data["message"], &message); err != nil {
		t.Fatalf("data.message = %s, want a string", data["message"])
	}
	if code != httpx.CodeInternal {
		t.Errorf("data.code = %q, want %q", code, httpx.CodeInternal)
	}
	if !strings.Contains(message, "exit code could not be obtained") {
		t.Errorf("data.message = %q, want it to state that the exit code could not be obtained",
			message)
	}
}

// hasKey reports whether names contains want. keysOf is unsorted, so key-set
// assertions use this rather than indexing.
func hasKey(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// TestFinishMarkerAnswersTheFailureNot409: the recovery endpoint must carry the
// terminal outcome. A 409 here is the defect's real cost — pollFinish treats it
// as "not yet" and retries until pollTimeout (5 minutes), so `aiboxd exec` would
// hang on a command whose failure the daemon already knew.
func TestFinishMarkerAnswersTheFailureNot409(t *testing.T) {
	cs, sessionID := failedCommandStream(t)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	cmdID := firstCommandID(t, raw)

	// The drain that records the failed Wait is tracked background work: the
	// handler returns as soon as it writes the body's error record, so wait for
	// the drain before asserting the finish marker's terminal state.
	if err := cs.h.srv.Drain(context.Background()); err != nil {
		t.Fatalf("drain the failed command stream: %v", err)
	}

	got := getRaw(t, cs, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
	defer func() { _ = got.Body.Close() }()
	body, err := io.ReadAll(got.Body)
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if got.StatusCode == http.StatusConflict {
		t.Fatalf("the finish marker answered 409 for a command that already failed; a client "+
			"retries that until pollTimeout\nbody: %s", body)
	}
	if got.StatusCode != http.StatusInternalServerError {
		t.Fatalf("finish marker status = %d, want 500 (the exit code could not be obtained); "+
			"body: %s", got.StatusCode, body)
	}
	var env httpx.APIError
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode marker error %q: %v", body, err)
	}
	if env.Err.Code != httpx.CodeInternal {
		t.Errorf("marker error code = %q, want %q", env.Err.Code, httpx.CodeInternal)
	}
	if !strings.Contains(env.Err.Message, cmdID) {
		t.Errorf("marker message = %q, want it to name command %q", env.Err.Message, cmdID)
	}
	if !strings.Contains(env.Err.Message, "exit code could not be obtained") {
		t.Errorf("marker message = %q, want it to state that the exit code could not be obtained",
			env.Err.Message)
	}

	sandboxID, _, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		t.Fatalf("session id %q does not parse", sessionID)
	}
	record := cs.h.srv.Commands.Get(sandboxID, cmdID)
	if record == nil {
		t.Fatalf("command %q is not in the registry", cmdID)
	}
	failure := record.Failure()
	if failure == nil {
		t.Fatal("failed Wait left the record without a terminal failure")
	}
	if failure.Code != env.Err.Code {
		t.Errorf("record failure code = %q, want %q (the code the client saw)", failure.Code, env.Err.Code)
	}
	if failure.Message != env.Err.Message {
		t.Errorf("record failure message = %q, want %q (the message the client saw)", failure.Message, env.Err.Message)
	}
}

// TestFailedCommandStillReplaysItsOutput: the logs replay is the SDK's recovery
// path for a truncated stream, and a failed command's partial output is exactly
// what it has to recover.
func TestFailedCommandStillReplaysItsOutput(t *testing.T) {
	cs, sessionID := failedCommandStream(t)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	cmdID := firstCommandID(t, raw)

	// The remaining output is appended by the tracked drain after the handler
	// returns, so wait for it before asserting the logs replay.
	if err := cs.h.srv.Drain(context.Background()); err != nil {
		t.Fatalf("drain the failed command stream: %v", err)
	}

	logResp := getRaw(t, cs, cmdPath(sessionID)+"/"+cmdID+"/logs")
	defer func() { _ = logResp.Body.Close() }()
	logs, err := io.ReadAll(logResp.Body)
	if err != nil {
		t.Fatalf("read logs: %v", err)
	}
	if logResp.StatusCode != http.StatusOK {
		t.Fatalf("logs status = %d, want 200; body: %s", logResp.StatusCode, logs)
	}
	if !strings.Contains(string(logs), "partial") {
		t.Fatalf("the failed command's output is not replayable; logs: %s", logs)
	}
}

// firstCommandID extracts the id from the metadata record, the first NDJSON line
// of a command response. It fails the test if that line is not a command record.
func firstCommandID(t *testing.T, raw []byte) string {
	t.Helper()
	line, _, _ := strings.Cut(string(raw), "\n")
	var rec logLine
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("metadata line %q: %v", line, err)
	}
	if rec.Command == nil {
		t.Fatalf("first line %q is not a command record", line)
	}
	return rec.Command.ID
}
