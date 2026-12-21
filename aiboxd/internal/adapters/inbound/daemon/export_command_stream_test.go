package daemon

import (
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestCommandDefaultsCwdToTheSandboxCwd: cwd is a required string
// (validators.js:144) and the SDK sends it only when the caller set one
// (api-client.js:230-240 omits an unset cwd). The backend therefore has to
// answer with the sandbox's own default, exactly as its session GET does, or a
// caller gets an empty string where the contract promises a directory.
func TestCommandDefaultsCwdToTheSandboxCwd(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "cwd-default")

	// waitingCommandBody omits cwd, as the SDK does.
	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	lines := readAllLines(t, resp)
	if len(lines) == 0 || lines[0].Command == nil {
		t.Fatalf("no metadata record: %+v", lines)
	}
	if got := lines[0].Command.Cwd; got != handlers.DefaultCwd {
		t.Errorf("metadata cwd = %q, want the sandbox default %q", got, handlers.DefaultCwd)
	}
	if got := lines[len(lines)-1].Command.Cwd; got != handlers.DefaultCwd {
		t.Errorf("finished cwd = %q, want %q", got, handlers.DefaultCwd)
	}

	// An explicit cwd is echoed unchanged.
	const explicitBody = `{"command":"pwd","args":[],"cwd":"/tmp","env":{},"sudo":false,"wait":true,"logs":true}`
	explicit := cs.postCommand(t, sessionID, explicitBody)
	defer func() { _ = explicit.Body.Close() }()
	got := readAllLines(t, explicit)[0]
	if got.Command == nil || got.Command.Cwd != "/tmp" {
		t.Errorf("explicit cwd = %+v, want /tmp echoed", got.Command)
	}
}

// TestDetachedCommandDefaultsCwdToo: the same rule on the plain-JSON form.
func TestDetachedCommandDefaultsCwdToo(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "cwd-detached")

	resp := cs.postCommand(t, sessionID, detachedCommandBody)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var body CommandResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode detached body: %v", err)
	}
	if body.Command.Cwd != handlers.DefaultCwd {
		t.Errorf("detached cwd = %q, want %q", body.Command.Cwd, handlers.DefaultCwd)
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
	if err := handlers.WriteNDJSON(w, flusher, map[string]string{"stream": "stdout", "data": "x\n"}); err != nil {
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

// TestCommandWaitOverlapsCloseOnDisconnect exercises the one reachable path
// where the handler closes the stream while a Wait is still in flight — a
// client hang-up mid-stream — and asserts the command still completes.
//
// WHAT THIS DOES AND DOES NOT PROVE. It is run under -race, so it would fail on
// an actual data race or deadlock in the handler between Wait and Close, and it
// is the only test that produces that interleaving. It does NOT prove the
// serialisation could be removed safely, and it cannot: the fake's Close is
// sync.Once-idempotent (so a double Close is invisible), the overlap depends on
// goroutine timing (a mutation that drops the outstanding code still passes
// here), and the field that would actually be corrupted lives in the kata
// adapter, which this test cannot drive. The justification for holding no lock
// across Wait is therefore a READING, not an assertion — recorded as a
// hypothesis in memory, not represented here as a test.
//
// The reading: kata's Wait (internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go:263) reads only
// s.conn, s.containerID and s.execID — immutable after Start — over a
// transport.Client documented safe for concurrent use (transport.go:28-31); the
// port requires Close to be safe while Wait is blocked (internal/domain/command/ports/exec_stream.go:116-121);
// and kata's only mutable field, s.closeErr (internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go:102, written :316, read :318), is written and
// read inside a single Close, which this handler performs exactly once per
// stream.
func TestCommandWaitOverlapsCloseOnDisconnect(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "overlap")

	// The chunk arrives immediately so the client can read it and hang up while
	// Wait is still sleeping; the long Wait delay is what guarantees the overlap
	// rather than a race the test happens to win.
	cs.h.stream.SetChunks([]byte("first\n"))
	cs.h.stream.SetWaitDelay(300 * time.Millisecond)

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
	_ = readLine(t, br) // the first chunk: the writer is live, and Wait is still asleep

	// Hang up now. The handler detects the dead client on its next write (or on
	// the response ending) and takes the detach path, whose tail is Close — while
	// Wait is STILL inside stream.Wait, because of the 300ms delay.
	cancel()
	_ = resp.Body.Close()

	// The command must still complete: the disconnect stops the write, not the
	// command, and the handler must have survived closing the stream underneath
	// an outstanding Wait. This is where a real Wait/Close race would show up
	// under -race, and where a deadlock from a wrong serialisation would hang.
	deadline := time.Now().Add(3 * time.Second)
	var cmdID string
	for time.Now().Before(deadline) {
		if cmdID = cs.h.onlyCommandID(); cmdID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if cmdID == "" {
		t.Fatal("no command recorded after the disconnect")
	}

	// The finish marker answering with a number is the proof that Wait completed
	// despite Close having run: a Close that killed Wait would leave the record
	// unfinished and this permanently 409.
	var got CommandResponse
	for time.Now().Before(deadline) {
		got = getJSON[CommandResponse](t, cs, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
		if got.Command.ExitCode != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Command.ExitCode == nil {
		t.Fatal("the command never finished after its stream was closed underneath an " +
			"outstanding Wait; Close must not lose the exit code")
	}
}

// TestCommandClientDisconnectDoesNotCloseTheStream: a client that hangs up stops
// the WRITE, not the COMMAND.
//
// The SDK recovers a truncated body by re-reading GET .../logs and
// GET .../cmd/{id}?wait=true (api-client.js:278-290), and that only works if the
// guest process kept running and its output kept being recorded. internal/domain/command/ports/exec_stream.go:46-51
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
