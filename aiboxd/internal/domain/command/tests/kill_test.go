package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// killRecord builds a registry holding one command record, bound to execID when
// it is non-empty. The registry is only needed to mint a record the same way
// the route does; the kill use case reads the record, not the registry.
func killRecord(t *testing.T, sandboxID, execID string) *command.CommandRecord {
	t.Helper()
	reg := command.NewCommandRegistry()
	rec := reg.Put(sandboxID, command.Meta{ID: "cmd_1"})
	if execID == "" {
		return rec
	}
	if err := reg.BindStdin(rec, execID); err != nil {
		t.Fatalf("BindStdin: %v", err)
	}
	return rec
}

// TestKillPassesExplicitSignalThrough: the use case sends the command's exec id
// and the caller's signal to the signaller, on the sandbox's machine.
func TestKillPassesExplicitSignalThrough(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	rec := killRecord(t, sb.ID(), "exec-7")

	uc := command.NewKillCommand(h.deps(), h.repo)
	if err := uc.KillCommand(context.Background(), sb.ID(), rec, 9); err != nil {
		t.Fatalf("KillCommand: %v", err)
	}
	calls := h.agent.Signals()
	if len(calls) != 1 {
		t.Fatalf("Signal calls = %d, want 1", len(calls))
	}
	if calls[0].ExecID != "exec-7" || calls[0].Signal != 9 {
		t.Fatalf("Signal call = %+v, want exec-7 signal 9", calls[0])
	}
}

// TestKillAlreadyFinishedIsIdempotent: a command that already has a terminal
// outcome is a success no-op — no signal is sent, because the process is gone
// and signalling a recycled exec id would hit a different process or nothing.
func TestKillAlreadyFinishedIsIdempotent(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	rec := killRecord(t, sb.ID(), "exec-8")
	rec.Finish(0)

	uc := command.NewKillCommand(h.deps(), h.repo)
	if err := uc.KillCommand(context.Background(), sb.ID(), rec, 15); err != nil {
		t.Fatalf("KillCommand on a finished command = %v, want nil (idempotent success)", err)
	}
	if calls := h.agent.Signals(); len(calls) != 0 {
		t.Fatalf("Signal calls = %+v, want none for a finished command", calls)
	}
}

// TestKillRefusesEmptyExecID: a record with no guest key bound is refused
// before the signaller is called, because an empty ExecId means "all processes"
// at the guest (agent.pb.go:369-372).
func TestKillRefusesEmptyExecID(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	rec := killRecord(t, sb.ID(), "")

	uc := command.NewKillCommand(h.deps(), h.repo)
	err := uc.KillCommand(context.Background(), sb.ID(), rec, 15)
	if !errors.Is(err, command.ErrNoExecID) {
		t.Fatalf("KillCommand with an empty exec id = %v, want ErrNoExecID", err)
	}
	if calls := h.agent.Signals(); len(calls) != 0 {
		t.Fatalf("Signal calls = %+v, want none for an empty exec id", calls)
	}
}

// TestKillOnStoppedSandboxRefusesWithSandboxStopped: the use case resolves the
// sandbox first and returns the state sentinel the HTTP layer maps to 410.
func TestKillOnStoppedSandboxRefusesWithSandboxStopped(t *testing.T) {
	h := newHarness()
	sb, repo := h.stoppedSandbox(t)
	rec := killRecord(t, sb.ID(), "exec-9")

	uc := command.NewKillCommand(h.deps(), repo)
	err := uc.KillCommand(context.Background(), sb.ID(), rec, 15)
	if !errors.Is(err, sandbox.ErrSandboxStopped) {
		t.Fatalf("KillCommand on a stopped sandbox = %v, want ErrSandboxStopped", err)
	}
	if calls := h.agent.Signals(); len(calls) != 0 {
		t.Fatalf("Signal calls = %+v, want none on a stopped sandbox", calls)
	}
}

// TestKillUnknownSandboxIsNotFound: an unknown sandbox id is the domain's
// not-found sentinel, never a signal.
func TestKillUnknownSandboxIsNotFound(t *testing.T) {
	h := newHarness()
	rec := killRecord(t, "ghost", "exec-10")

	uc := command.NewKillCommand(h.deps(), sandbox.NewRepo())
	err := uc.KillCommand(context.Background(), "ghost", rec, 15)
	if !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("KillCommand on an unknown sandbox = %v, want ErrSandboxNotFound", err)
	}
	if calls := h.agent.Signals(); len(calls) != 0 {
		t.Fatalf("Signal calls = %+v, want none", calls)
	}
}

// TestKillSignallerFailureWithALiveStateIsTheAdapterError: when the signaller
// fails and the sandbox is still Ready, the signaller's error is the answer.
func TestKillSignallerFailureWithALiveStateIsTheAdapterError(t *testing.T) {
	boom := errors.New("no such process")
	h := newHarness()
	sb := h.readySandbox(t)
	rec := killRecord(t, sb.ID(), "exec-11")
	h.agent.FailSignal(boom)

	uc := command.NewKillCommand(h.deps(), h.repo)
	err := uc.KillCommand(context.Background(), sb.ID(), rec, 15)
	if !errors.Is(err, boom) {
		t.Fatalf("KillCommand = %v, want the signaller error %v", err, boom)
	}
}
