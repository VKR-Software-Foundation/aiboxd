package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/contexts/command"
	"aiboxd/internal/contexts/sandbox"
)

// TestRunCommandDelegatesToTheStreamer: the use case resolves the sandbox,
// reaches its machine and starts the stream. It does no I/O of its own.
func TestRunCommandDelegatesToTheStreamer(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	uc := command.NewRunCommand(h.deps(), h.repo)

	st, err := uc.RunCommand(context.Background(), sb.ID(), command.Command{Path: "/bin/echo", Args: []string{"hi"}})
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if st == nil {
		t.Fatal("RunCommand returned a nil stream with a nil error")
	}

	starts := h.stream.Starts()
	if len(starts) != 1 {
		t.Fatalf("Start calls = %d, want 1", len(starts))
	}
	if starts[0].Path != "/bin/echo" {
		t.Errorf("started %q, want /bin/echo", starts[0].Path)
	}
}

// TestRunCommandOnStoppedSandboxIsSandboxStopped: a stopped sandbox still
// describes itself, and the cost is paid here: running a command against it is a
// typed refusal, never a nil stream.
func TestRunCommandOnStoppedSandboxIsSandboxStopped(t *testing.T) {
	h := newHarness()
	sb, repo := h.stoppedSandbox(t)

	_, err := command.NewRunCommand(h.deps(), repo).RunCommand(context.Background(), sb.ID(), command.Command{Path: "/bin/true"})
	if !errors.Is(err, sandbox.ErrSandboxStopped) {
		t.Fatalf("err = %v, want ErrSandboxStopped", err)
	}
	if got := len(h.stream.Starts()); got != 0 {
		t.Fatalf("Start calls = %d, want 0; a stopped sandbox must not reach the guest", got)
	}
}

// TestRunCommandUnknownSandboxIsNotFound: an unknown id is the domain's not-found
// sentinel, not a panic and not a nil stream.
func TestRunCommandUnknownSandboxIsNotFound(t *testing.T) {
	h := newHarness()
	_, err := command.NewRunCommand(h.deps(), sandbox.NewRepo()).RunCommand(context.Background(), "ghost", command.Command{Path: "/bin/true"})
	if !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxNotFound", err)
	}
}

// TestRunCommandStartErrorIsReturned: a Start failure means the command never
// ran, so it is an error and not an exit code.
func TestRunCommandStartErrorIsReturned(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	want := errors.New("dial refused")
	h.stream.FailStart(want)

	_, err := command.NewRunCommand(h.deps(), h.repo).RunCommand(context.Background(), sb.ID(), command.Command{Path: "/bin/true"})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want the streamer's error", err)
	}
}

// TestRunCommandAnswersTheStateRefusalWhenTheGuestCallFails drives the rule
// through the VERB rather than the helper: a guest call that fails because the
// sandbox stopped underneath it must answer ErrSandboxStopping, not the transport
// error.
func TestRunCommandAnswersTheStateRefusalWhenTheGuestCallFails(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	run := command.NewRunCommand(h.deps(), h.repo)

	h.agent.FailExec(errors.New("vsock closed"))
	if err := sb.Advance(sandbox.StateStopping); err != nil {
		t.Fatalf("Ready → Stopping: %v", err)
	}

	_, err := run.RunCommand(context.Background(), sb.ID(), command.Command{})
	if !errors.Is(err, sandbox.ErrSandboxStopping) {
		t.Fatalf("RunCommand = %v, want ErrSandboxStopping: the state refusal must win over the "+
			"transport error", err)
	}
}
