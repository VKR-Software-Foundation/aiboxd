package httpapi

import (
	"context"
	"net/http"
	"testing"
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

	record := h.srv.commands.get("live", cmdID)
	if record == nil {
		t.Fatalf("no record for command %q", cmdID)
	}
	execID := record.stdinExecID()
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

	h.srv.commands.mu.Lock()
	var execIDs []string
	for _, r := range h.srv.commands.m {
		execIDs = append(execIDs, r.stdinExecID())
	}
	h.srv.commands.mu.Unlock()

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
	record := h.srv.commands.get("live", cmdID)
	if record == nil || record.stdinExecID() == "" {
		t.Fatal("a command started before SetStdinWriter is unbound; a later wiring would never reach it")
	}
	_ = context.Background
}
