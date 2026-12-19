package httpapi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestCommandLogLinesArriveBeforeTheExitCode is the ordered-stream test.
//
// The SDK does not stop reading when it has what it needs: it iterates every
// record until a `command` record arrives (api-client.js:267-277), and any
// ConnectionError there sends it into the logs-recovery path (:278-290). So the
// server has TWO obligations, in this order:
//
//  1. every {stream,data} record is written AND flushed before the finish
//     record, and
//  2. the finish record is written, and the body ended, only after the readers
//     have drained.
//
// A handler that calls Close() once the exit code is known fails (1) the moment
// the exit code beats the readers — which is what the fake does, since Wait
// returns immediately — and the client is left with metadata and nothing else.
// That is the defect this test pins: the earlier "streams stdout before the
// command exits" test proved line 2 arrives, and never proved line 3 does.
func TestCommandLogLinesArriveBeforeTheExitCode(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "ordered")

	// Two chunks on stdout, delivered with a pause so they cannot be coalesced
	// into one read. The exit code is available immediately: the exit code
	// racing the output is the normal case, not a contrived one.
	cs.h.stream.SetChunks([]byte("one\n"), []byte("two\n"))
	cs.h.stream.SetChunkDelay(5 * time.Millisecond)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	br := bufio.NewReader(resp.Body)
	// Line 1 is the metadata record; the SDK reads it as CommandResponse before
	// it starts looking for logs (api-client.js:256-258).
	if line, err := readLineWithin(t, br, 2*time.Second); err != nil {
		t.Fatalf("metadata line: %v", err)
	} else if !strings.Contains(string(line), `"command"`) {
		t.Fatalf("first line = %q, want the metadata record", line)
	}

	var stdout []string
	sawFinish := false
	for i := 0; i < 10; i++ {
		line, err := readLineWithin(t, br, 2*time.Second)
		if err != nil {
			t.Fatalf("line %d after metadata: %v (records seen: %q)", i+2, err, stdout)
		}
		if strings.Contains(string(line), `"command"`) {
			sawFinish = true
			break
		}
		var rec logLine
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("line %d %q: %v", i+1, line, err)
		}
		if rec.Data != nil {
			stdout = append(stdout, *rec.Data)
		}
	}
	if !sawFinish {
		t.Fatalf("no finish record among the first 10 lines; got %q", stdout)
	}
	if got := strings.Join(stdout, ""); got != "one\ntwo\n" {
		t.Fatalf("records before the finish record = %q, want %q; the handler must flush "+
			"every output record before it writes the exit code, or a client sees metadata "+
			"and nothing else (api-client.js:267-277)", got, "one\ntwo\n")
	}

	// Nothing may follow the finish record: the SDK stops there, and trailing
	// bytes would be read by nobody.
	rest, err := io.ReadAll(br)
	if err != nil {
		t.Fatalf("read after finish: %v", err)
	}
	if len(rest) != 0 {
		t.Errorf("bytes after the finish record: %q", rest)
	}
}

// readLineWithin reads one newline-terminated line and fails the TEST (not a
// goroutine) if it does not arrive promptly. A plain ReadBytes would block for
// the client's whole idle timeout and turn "the handler stalled" into an opaque
// hang.
func readLineWithin(t *testing.T, br *bufio.Reader, d time.Duration) ([]byte, error) {
	t.Helper()
	type res struct {
		line []byte
		err  error
	}
	c := make(chan res, 1)
	go func() {
		line, err := br.ReadBytes('\n')
		c <- res{line, err}
	}()
	select {
	case r := <-c:
		return r.line, r.err
	case <-time.After(d):
		return nil, fmt.Errorf("no NDJSON line within %s", d)
	}
}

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
	if got := lines[0].Command.Cwd; got != defaultCwd {
		t.Errorf("metadata cwd = %q, want the sandbox default %q", got, defaultCwd)
	}
	if got := lines[len(lines)-1].Command.Cwd; got != defaultCwd {
		t.Errorf("finished cwd = %q, want %q", got, defaultCwd)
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
	if body.Command.Cwd != defaultCwd {
		t.Errorf("detached cwd = %q, want %q", body.Command.Cwd, defaultCwd)
	}
}
