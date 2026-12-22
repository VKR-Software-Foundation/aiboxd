package tests

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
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

	// Both chunks are queued and both output channels are closed, so the waiter
	// can report the exit code before the readers have drained them. The exit
	// code racing the output is the normal case, not a contrived one.
	outCh := make(chan []byte, 2)
	outCh <- []byte("one\n")
	outCh <- []byte("two\n")
	close(outCh)
	errCh := make(chan []byte)
	close(errCh)
	release := make(chan struct{})
	close(release)
	stream := &gatedStream{
		stdout:      outCh,
		stderr:      errCh,
		waitRelease: release,
	}
	cs.h.wireOneStream(stream)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	br := bufio.NewReader(resp.Body)
	// Line 1 is the metadata record; the SDK reads it as daemon.CommandResponse before
	// it starts looking for logs (api-client.js:256-258).
	if line, err := readLineWithin(t, br, 5*time.Second); err != nil {
		t.Fatalf("metadata line: %v", err)
	} else if !strings.Contains(string(line), `"command"`) {
		t.Fatalf("first line = %q, want the metadata record", line)
	}

	var stdout []string
	sawFinish := false
	for i := 0; i < 10; i++ {
		line, err := readLineWithin(t, br, 5*time.Second)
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
