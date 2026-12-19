package httpapi

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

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
// The reading: kata's Wait (internal/adapters/kata/stream.go:170-184) reads only
// s.conn, s.containerID and s.execID — immutable after Start — over a
// transport.Client documented safe for concurrent use (transport.go:28-31); the
// port requires Close to be safe while Wait is blocked (ports/exec_stream.go);
// and kata's only mutable field, s.closeErr (stream.go:201/:203), is written and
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
