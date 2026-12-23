package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// TestCommandStartBindsTheStreamsExecID pins the capture the stdin route depends
// on, and it is the one binding that cannot be added later: the command handler
// calls stream.Close on every path before it returns, so an exec id read after
// the response is gone.
//
// MUTATION this turns red: dropping the bindStdin call from handleCommand (or
// binding after the response is written, which is the same thing). The second
// half of the test is what makes the first meaningful: a bound exec id is only
// worth capturing if the stdin route can then write to it.
//
// The fake streamer mints its own exec ids (fake/stream.go), so the value is
// asserted to be non-empty and distinct per command rather than to a literal.
func TestCommandStartBindsTheStreamsExecID(t *testing.T) {
	h := newHarness(t)
	w := &recordingStdin{}
	h.srv.SetStdinWriter(w, h.machines)
	h.create(t, "live")

	// A detached command: the handler answers the metadata and keeps running, so
	// the record survives the request. That is the shape the stdin route is for.
	rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"cat","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("start command: status = %d; body %s", rec.Code, rec.Body.String())
	}
	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("the command handler recorded no command")
	}

	execID := h.execIDOf(cmdID)
	if execID == "" {
		t.Fatal("the command is not bound to an exec id; the stdin route has no process to address, " +
			"and the stream that could have named it is closed by the time the handler returns")
	}

	// The captured id is the one the guest is addressed with.
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/"+cmdID+"/stdin", []byte(`{"data":"eA==","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("stdin after start: status = %d; body %s", got.Code, got.Body.String())
	}
	writes, _ := w.snapshot()
	if len(writes) != 1 || writes[0].execID != execID {
		t.Fatalf("guest received %+v, want one write addressed to the bound exec %q", writes, execID)
	}
}

// TestCommandStartBindsEachCommandToItsOwnExecID guards the case the registry key
// cannot: two commands in one sandbox must not share an exec id, or one client's
// stdin is delivered to the other's process.
func TestCommandStartBindsEachCommandToItsOwnExecID(t *testing.T) {
	h := newHarness(t)
	h.create(t, "live")

	for _, name := range []string{"first", "second"} {
		rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"cat","args":[]}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("start %s: status = %d; body %s", name, rec.Code, rec.Body.String())
		}
	}

	var execIDs []string
	for _, id := range h.srv.Records.IDs() {
		execIDs = append(execIDs, h.execIDOf(id))
	}

	if len(execIDs) != 2 {
		t.Fatalf("the registry holds %d commands, want 2", len(execIDs))
	}
	if execIDs[0] == "" || execIDs[1] == "" {
		t.Fatalf("exec ids = %v; both commands must be bound", execIDs)
	}
	if execIDs[0] == execIDs[1] {
		t.Fatalf("both commands share exec id %q; their stdin would cross", execIDs[0])
	}
}

// TestCommandStartWithoutAStdinWriterStillBinds: the bind is not conditional on
// the stdin route being wired. A server that later gets SetStdinWriter (the
// composition root does both, in that order) must not be left with records from
// before that call carrying no exec id.
func TestCommandStartWithoutAStdinWriterStillBinds(t *testing.T) {
	h := newHarness(t)
	h.create(t, "live")

	rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"cat","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("start: status = %d; body %s", rec.Code, rec.Body.String())
	}
	cmdID := h.onlyCommandID()
	if h.execIDOf(cmdID) == "" {
		t.Fatal("a command started before SetStdinWriter is unbound; a later wiring would never reach it")
	}
}

// emptyExecIDStream hides the inner stream's exec id, producing the wiring bug
// BindStdin refuses: a command recorded with no guest process to address.
type emptyExecIDStream struct {
	command.ExecStream
}

func (s *emptyExecIDStream) ExecID() string { return "" }

// TestCommandBindFailureMarksRecordFailed pins the failure path's terminal
// state. The record is already in the registry when BindStdin refuses; without
// Fail it stays unfinished forever and the finish marker answers 409 until
// eviction.
func TestCommandBindFailureMarksRecordFailed(t *testing.T) {
	h := newHarness(t)
	h.create(t, "live")
	h.wireStreamer(streamerFunc(func(ctx context.Context, m sandbox.Machine, c command.Command) (command.ExecStream, error) {
		st, err := h.stream.Start(ctx, m, c)
		if err != nil {
			return nil, err
		}
		return &emptyExecIDStream{ExecStream: st}, nil
	}))

	rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"cat","args":[]}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST cmd with an unbound exec id: status = %d, want 500; body = %s",
			rec.Code, rec.Body.String())
	}

	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("the command handler recorded no command")
	}
	record := h.srv.Commands.Get("live", cmdID)
	if record == nil {
		t.Fatalf("command %q is not in the registry", cmdID)
	}
	failure := record.Failure()
	if failure == nil {
		t.Fatal("BindStdin failure left the record without a terminal failure")
	}
	var env httpx.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode bind failure body %q: %v", rec.Body.String(), err)
	}
	if failure.Code != env.Err.Code || failure.Code != httpx.CodeInternal {
		t.Errorf("record failure code = %q, want %q (the code the client saw)", failure.Code, env.Err.Code)
	}
	if failure.Message != env.Err.Message || failure.Message == "" {
		t.Errorf("record failure message = %q, want %q (the message the client saw)", failure.Message, env.Err.Message)
	}
	if _, _, finished := record.Snapshot(); !finished {
		t.Fatal("BindStdin failure left the record unfinished; the finish marker would answer 409")
	}
}
