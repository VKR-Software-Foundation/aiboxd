package app

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// readySandbox registers a Ready sandbox in a fresh repo, wired to the harness's
// fakes, so a command has something to run against.
func readySandbox(t *testing.T, h *harness) (*Repo, string) {
	t.Helper()
	sb, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	repo := NewRepo()
	repo.Put(sb)
	return repo, sb.ID()
}

// TestRunCommandDelegatesToTheStreamer: the use case resolves the sandbox,
// reaches its machine and starts the stream. It does no I/O of its own — the
// ports are the only thing that touches a guest.
func TestRunCommandDelegatesToTheStreamer(t *testing.T) {
	h := newHarness()
	repo, id := readySandbox(t, h)
	uc := NewRunCommand(h.deps(), repo)

	st, err := uc.RunCommand(context.Background(), id, ports.Command{Path: "/bin/echo", Args: []string{"hi"}})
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
// describes itself (GET is 200, decision #1989), and the cost of that is paid
// here: running a command against it is a typed refusal, never a nil stream.
func TestRunCommandOnStoppedSandboxIsSandboxStopped(t *testing.T) {
	h := newHarness()
	repo, id := readySandbox(t, h)
	if err := NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), id); err != nil {
		t.Fatalf("stop: %v", err)
	}

	_, err := NewRunCommand(h.deps(), repo).RunCommand(context.Background(), id, ports.Command{Path: "/bin/true"})
	if !errors.Is(err, ErrSandboxStopped) {
		t.Fatalf("err = %v, want ErrSandboxStopped", err)
	}
	// No stream may be started for a sandbox that cannot run anything.
	if got := len(h.stream.Starts()); got != 0 {
		t.Fatalf("Start calls = %d, want 0; a stopped sandbox must not reach the guest", got)
	}
}

// TestRunCommandUnknownSandboxIsNotFound: an unknown id is the domain's not-found
// sentinel, not a panic and not a nil stream.
func TestRunCommandUnknownSandboxIsNotFound(t *testing.T) {
	h := newHarness()
	_, err := NewRunCommand(h.deps(), NewRepo()).RunCommand(context.Background(), "ghost", ports.Command{Path: "/bin/true"})
	if !errors.Is(err, domain.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want domain.ErrSandboxNotFound", err)
	}
}

// TestRunCommandStartErrorIsReturned: a Start failure means the command never
// ran, so it is an error and not an exit code. The HTTP layer turns it into a
// 5xx; it must never be reported as a completed command.
//
// Detachment is deliberately NOT a parameter here: it is an HTTP concern —
// whether the handler keeps reading after it has answered — so the use case
// always returns a live stream and the caller decides.
func TestRunCommandStartErrorIsReturned(t *testing.T) {
	h := newHarness()
	repo, id := readySandbox(t, h)
	want := errors.New("dial refused")
	h.stream.FailStart(want)

	_, err := NewRunCommand(h.deps(), repo).RunCommand(context.Background(), id, ports.Command{Path: "/bin/true"})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want the streamer's error", err)
	}
}
