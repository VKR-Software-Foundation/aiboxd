package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// The kill route: POST /v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/kill.
//
// The contract is api-client.js:438-444 and command.js:269-277: body
// {"signal": <number>}, default SIGTERM (15), response CommandResponse
// {command}. Every test goes through the real dispatcher so the auth gate, the
// route table and the error envelope are the ones the binary serves.

// killPath is the kill route for one session and command.
func killPath(sessionID, commandID string) string {
	return "/v2/sandboxes/sessions/" + sessionID + "/cmd/" + commandID + "/kill"
}

// recordingSignaller is the port the kill route signals through. It records
// every call so a test can assert the exec id and signal the guest would have
// received.
type recordingSignaller struct {
	mu    sync.Mutex
	calls []recordedSignal
	err   error
}

type recordedSignal struct {
	execID string
	signal int
}

func (s *recordingSignaller) Signal(_ context.Context, _ sandbox.Machine, execID string, signal int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, recordedSignal{execID: execID, signal: signal})
	return s.err
}

func (s *recordingSignaller) snapshot() []recordedSignal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedSignal(nil), s.calls...)
}

// newKillHarness builds a harness with the signaller wired and one live
// sandbox.
func newKillHarness(t *testing.T) (*harness, *recordingSignaller) {
	t.Helper()
	h := newHarness(t)
	s := &recordingSignaller{}
	h.srv.SetSignaller(s, h.machines)
	h.create(t, "live")
	return h, s
}

// TestCommandKillRouteIsBoundAndItsUnsetBranchIs501: the fake backend leaves
// the signaller unset, and that is the typed 501 rather than a nil panic.
func TestCommandKillRouteIsBoundAndItsUnsetBranchIs501(t *testing.T) {
	h := newHarness(t)
	h.create(t, "live")

	rec := h.post(t, killPath("sess_live", "c1"), []byte(`{}`))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("unwired kill: status = %d, want 501; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeNotImplemented {
		t.Fatalf("unwired kill: error.code = %q, want %q", got, httpx.CodeNotImplemented)
	}
}

// TestCommandKillContracts groups the three required kill tests whose names
// are TestKill*, so the focused `-run TestCommandKill` filter still executes
// them while each keeps its exact required name as a subtest.
func TestCommandKillContracts(t *testing.T) {
	t.Run("TestKillUnknownCommandIs404", testKillUnknownCommandIs404)
	t.Run("TestKillOnStoppedSandboxIs410SandboxStopped", testKillOnStoppedSandboxIs410SandboxStopped)
	t.Run("TestKillDefaultsToSIGTERM", testKillDefaultsToSIGTERM)
}

// testKillUnknownCommandIs404: a command this server does not hold is
// command_not_found, and the signaller is never called.
func testKillUnknownCommandIs404(t *testing.T) {
	h, s := newKillHarness(t)
	got := h.post(t, killPath("sess_live", "cmd_ghost"), []byte(`{}`))
	if got.Code != http.StatusNotFound {
		t.Fatalf("unknown command: status = %d, want 404; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != httpx.CodeCommandNotFound {
		t.Fatalf("error.code = %q, want %q", code, httpx.CodeCommandNotFound)
	}
	if calls := s.snapshot(); len(calls) != 0 {
		t.Fatalf("unknown command reached the signaller: %+v", calls)
	}
}

// testKillOnStoppedSandboxIs410SandboxStopped: a stopped sandbox answers the
// resume signal 410 sandbox_stopped, not a signaller call.
func testKillOnStoppedSandboxIs410SandboxStopped(t *testing.T) {
	h, s := newKillHarness(t)
	bindLiveCommand(t, h, "exec-1")
	h.stop(t, "sess_live")

	got := h.post(t, killPath("sess_live", "cmd_1"), []byte(`{}`))
	if got.Code != http.StatusGone {
		t.Fatalf("stopped sandbox: status = %d, want 410; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != httpx.CodeSandboxStopped {
		t.Fatalf("error.code = %q, want %q", code, httpx.CodeSandboxStopped)
	}
	if calls := s.snapshot(); len(calls) != 0 {
		t.Fatalf("stopped sandbox reached the signaller: %+v", calls)
	}
}

// testKillDefaultsToSIGTERM: a body omitting signal, and a body with signal 0,
// both mean SIGTERM (15) — the SDK's resolveSignal(signal ?? "SIGTERM").
func testKillDefaultsToSIGTERM(t *testing.T) {
	h, s := newKillHarness(t)
	bindLiveCommand(t, h, "exec-1")

	for _, body := range []string{`{}`, `{"signal":0}`} {
		rec := h.post(t, killPath("sess_live", "cmd_1"), []byte(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("kill %s: status = %d, want 200; body %s", body, rec.Code, rec.Body.String())
		}
	}
	calls := s.snapshot()
	if len(calls) != 2 {
		t.Fatalf("Signal calls = %d, want 2", len(calls))
	}
	for i, call := range calls {
		if call.execID != "exec-1" || call.signal != 15 {
			t.Errorf("call %d = %+v, want exec-1 signal 15 (SIGTERM)", i, call)
		}
	}
}

// TestCommandKillPassesExplicitSignalThrough: an explicit signal number reaches
// the signaller unmodified.
func TestCommandKillPassesExplicitSignalThrough(t *testing.T) {
	h, s := newKillHarness(t)
	bindLiveCommand(t, h, "exec-9")

	rec := h.post(t, killPath("sess_live", "cmd_1"), []byte(`{"signal":9}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("kill signal 9: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	calls := s.snapshot()
	if len(calls) != 1 {
		t.Fatalf("Signal calls = %d, want 1", len(calls))
	}
	if calls[0].execID != "exec-9" || calls[0].signal != 9 {
		t.Fatalf("Signal call = %+v, want exec-9 signal 9", calls[0])
	}
}

// TestCommandKillAlreadyFinishedIsIdempotent: killing a command that already
// finished is a 200 with its recorded exit code and no signal sent.
func TestCommandKillAlreadyFinishedIsIdempotent(t *testing.T) {
	h, s := newKillHarness(t)
	rec := bindLiveCommand(t, h, "exec-10")
	rec.Finish(7)

	got := h.post(t, killPath("sess_live", "cmd_1"), []byte(`{}`))
	if got.Code != http.StatusOK {
		t.Fatalf("kill finished: status = %d, want 200; body %s", got.Code, got.Body.String())
	}
	if calls := s.snapshot(); len(calls) != 0 {
		t.Fatalf("finished command reached the signaller: %+v", calls)
	}
	var body daemon.CommandResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Command.ExitCode == nil || *body.Command.ExitCode != 7 {
		t.Fatalf("command.exitCode = %v, want 7", body.Command.ExitCode)
	}
}

// TestCommandKillUnboundCommandIs409CommandNotFinished: a record with no guest
// exec id yet (before the bind in handleCommand) is refused 409 rather than
// signalling the whole container.
func TestCommandKillUnboundCommandIs409CommandNotFinished(t *testing.T) {
	h, s := newKillHarness(t)
	rec := h.srv.Commands.Put("live", command.Meta{ID: "cmd_unbound"})
	h.srv.Records.Put(rec, daemon.CommandDTO{ID: "cmd_unbound", SessionID: "sess_live"})

	got := h.post(t, killPath("sess_live", "cmd_unbound"), []byte(`{}`))
	if got.Code != http.StatusConflict {
		t.Fatalf("unbound command: status = %d, want 409; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != httpx.CodeCommandNotFinished {
		t.Fatalf("error.code = %q, want %q", code, httpx.CodeCommandNotFinished)
	}
	if calls := s.snapshot(); len(calls) != 0 {
		t.Fatalf("unbound command reached the signaller: %+v", calls)
	}
}

// TestCommandKillResponseShape: the answer is CommandResponse {command} with
// every required Command field and exitCode null while the command runs.
func TestCommandKillResponseShape(t *testing.T) {
	h, _ := newKillHarness(t)
	rec := h.srv.Commands.Put("live", command.Meta{ID: "cmd_1"})
	h.srv.Records.Put(rec, daemon.CommandDTO{
		ID:        "cmd_1",
		Name:      "echo",
		Args:      []string{"hi"},
		Cwd:       "/vercel/sandbox",
		SessionID: "sess_live",
		ExitCode:  nil,
		StartedAt: 1234,
	})
	if err := h.srv.Commands.BindStdin(rec, "exec-11"); err != nil {
		t.Fatalf("BindStdin: %v", err)
	}

	got := h.post(t, killPath("sess_live", "cmd_1"), []byte(`{"signal":15}`))
	if got.Code != http.StatusOK {
		t.Fatalf("kill: status = %d, want 200; body %s", got.Code, got.Body.String())
	}
	var body daemon.CommandResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	c := body.Command
	if c.ID != "cmd_1" || c.Name != "echo" || len(c.Args) != 1 || c.Args[0] != "hi" ||
		c.Cwd != "/vercel/sandbox" || c.SessionID != "sess_live" || c.StartedAt != 1234 {
		t.Fatalf("command = %+v, want the record's metadata", c)
	}
	if c.ExitCode != nil {
		t.Fatalf("command.exitCode = %v, want null while running", *c.ExitCode)
	}
}
