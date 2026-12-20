package tests

import (
	"io"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/kata"
)

// TestCommandDoesNotFinishWithExitZeroWhenTheStreamWasTruncated pins requirement
// 2 of the lost-output fix at the HTTP boundary.
//
// The adapter surfaces a reader failure through Wait (kata.ErrStreamReadFailed);
// the handler must then refuse to write a finish record, because the CLI trusts
// the finish record and would print nothing and exit 0 (daemonclient/client.go:
// 520-526). A truncated stream must never carry exitCode 0.
//
// The fake's Wait is made to fail, which is exactly the shape the real adapter
// produces when readStreamChunks fails: the output channels still reach EOF, and
// Wait returns an error instead of a code.
//
// The record-level form of this assertion is in handlers_command_failed_test.go;
// this one pins the body alone, so a regression that reintroduced a finish
// record fails here even if the envelope below it survived.
func TestCommandDoesNotFinishWithExitZeroWhenTheStreamWasTruncated(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "truncated")
	// Output arrived before the reader failed, so the failure lands on the
	// finish record rather than on an empty body.
	cs.h.stream.SetChunks([]byte("partial\n"))
	// The code is 0: without the fix this is what the finish record would carry.
	cs.h.stream.SetExitCode(0)
	cs.h.stream.FailWait(kata.ErrStreamReadFailed)

	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if strings.Contains(string(raw), `"exitCode":0`) {
		t.Fatalf("a record carries exitCode 0 over a truncated stream: the client trusts it "+
			"and exits 0 with no output\nbody: %s", raw)
	}
	// The error envelope is the other half: the handler must say the exit code
	// could not be obtained, so a client that reads past the output is not told
	// the command finished cleanly.
	if !strings.Contains(string(raw), "exit code could not be obtained") {
		t.Fatalf("no error record after the truncated stream; a client would see the body end "+
			"with no explanation\nbody: %s", raw)
	}
}
