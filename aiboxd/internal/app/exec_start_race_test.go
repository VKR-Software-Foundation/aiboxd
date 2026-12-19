package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// Exec and RunCommand do NOT take the per-sandbox operation lock. Concurrent
// commands in one sandbox are ordinary — a build and a tail — and serializing
// them would make one long `cat` reject every other command. What they must do is
// answer a machine that vanished under them with the STATE the sandbox is
// actually in, so a stop that dropped the handle reads as 410/409/422 rather
// than a 500.

// TestExecCommandsDoNotSerialiseOnTheOperationLock: the contention that used to
// answer 409 is a verb holding the per-sandbox lock. While it is held, a command
// still reaches the guest — the lock guards stop/snapshot/resume, not commands, so
// a build and a tail in one sandbox do not exclude each other.
//
// The assertion is deterministic on purpose: the fake Agent is not safe for
// concurrent use, and what the contract pins is "the lock is not consulted", which
// holding it proves exactly.
func TestExecCommandsDoNotSerialiseOnTheOperationLock(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)

	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	uc := NewExecProcess(h.deps(), repoWith(sb))
	for i := 0; i < 4; i++ {
		if _, err := uc.ExecProcess(context.Background(), sb.ID(), ports.Command{Path: "/bin/true"}); err != nil {
			t.Fatalf("exec %d while a verb holds the lock: %v; concurrent commands must not be refused", i, err)
		}
	}
}

// TestRunCommandWhileTheOperationLockIsHeld: the lock serializes the verbs that
// change the VM (stop, snapshot, resume), not commands. A Ready sandbox serves a
// command no matter who else holds that lock.
func TestRunCommandWhileTheOperationLockIsHeld(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)

	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	st, err := NewRunCommand(h.deps(), repoWith(sb)).RunCommand(context.Background(), sb.ID(),
		ports.Command{Path: "/bin/echo"})
	if err != nil {
		t.Fatalf("RunCommand while the operation lock is held: %v; a command does not take that lock", err)
	}
	if _, err := st.Wait(context.Background()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// TestStopCompletesWhileALongExecIsInFlight: a command with its Wait still
// outstanding is in flight, and a stop must not park behind it. The command does
// not hold the lock, so the stop's own Acquire returns at once.
func TestStopCompletesWhileALongExecIsInFlight(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	h.stream.SetWaitDelay(2 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := NewRunCommand(h.deps(), repoWith(sb)).RunCommand(ctx, sb.ID(), ports.Command{Path: "/bin/cat"})
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	defer st.Close()

	done := make(chan error, 1)
	go func() { done <- NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stop during a live command: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("the stop parked behind an in-flight command: a command must not hold the sandbox lock")
	}
}

// TestExecLostHandleDuringStartAnswersWithTheState: the handle can vanish between
// the Ready check and Machines.Get — a stop dropped it after the handler's state
// check. The use case re-reads the aggregate and answers with the same table the
// HTTP session routes use, so the client gets a resume signal or a state code and
// never a bare "machine not found".
func TestExecLostHandleDuringStartAnswersWithTheState(t *testing.T) {
	t.Run("stopped with a preserved disk/exec", func(t *testing.T) {
		h := newHarness()
		sb, repo := h.stoppedSandbox(t) // a real stop: the disk is preserved
		h.machines.Drop(sb.MachineRef())

		_, err := NewExecProcess(h.deps(), repo).ExecProcess(context.Background(), sb.ID(),
			ports.Command{Path: "/bin/true"})
		if !errors.Is(err, ErrSandboxStopped) {
			t.Fatalf("ExecProcess = %v, want ErrSandboxStopped (410: the resume signal)", err)
		}
	})
	t.Run("stopped with a preserved disk/run", func(t *testing.T) {
		h := newHarness()
		sb, repo := h.stoppedSandbox(t)
		h.machines.Drop(sb.MachineRef())

		_, err := NewRunCommand(h.deps(), repo).RunCommand(context.Background(), sb.ID(),
			ports.Command{Path: "/bin/echo"})
		if !errors.Is(err, ErrSandboxStopped) {
			t.Fatalf("RunCommand = %v, want ErrSandboxStopped (410: the resume signal)", err)
		}
	})

	// Every other state is reachable from a Ready sandbox by legal transitions,
	// with the handle dropped so the read below resolves the state, not a handle.
	cases := []struct {
		name string
		to   domain.State
		want error
		why  string
	}{
		{"stopping", domain.StateStopping, ErrSandboxStopping, "422: transient, retried"},
		{"snapshotting", domain.StateSnapshotting, ErrSandboxSnapshotting, "422: transient, retried"},
		{"failed", domain.StateFailed, ErrSandboxNotResumable, "409: terminal, no retry"},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/exec", func(t *testing.T) {
			h := newHarness()
			sb := h.readySandbox(t)
			h.machines.Drop(sb.MachineRef())
			moveState(t, sb, tc.to)

			_, err := NewExecProcess(h.deps(), repoWith(sb)).ExecProcess(context.Background(), sb.ID(),
				ports.Command{Path: "/bin/true"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("ExecProcess = %v, want %v (%s)", err, tc.want, tc.why)
			}
		})
		t.Run(tc.name+"/run", func(t *testing.T) {
			h := newHarness()
			sb := h.readySandbox(t)
			h.machines.Drop(sb.MachineRef())
			moveState(t, sb, tc.to)

			_, err := NewRunCommand(h.deps(), repoWith(sb)).RunCommand(context.Background(), sb.ID(),
				ports.Command{Path: "/bin/echo"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("RunCommand = %v, want %v (%s)", err, tc.want, tc.why)
			}
		})
	}
}

// TestExecOnANotReadySandboxNeverReachesTheGuest: a sandbox that is Pending or
// Booting has no handle to lose; the state refusal is the answer, and the guest is
// never opened.
func TestExecOnANotReadySandboxNeverReachesTheGuest(t *testing.T) {
	for _, to := range []domain.State{domain.StatePending, domain.StateBooting} {
		t.Run(to.String()+"/exec", func(t *testing.T) {
			h := newHarness()
			sb := sandboxIn(t, to)
			h.rec.Reset()

			_, err := NewExecProcess(h.deps(), repoWith(sb)).ExecProcess(context.Background(), sb.ID(),
				ports.Command{Path: "/bin/true"})
			if !errors.Is(err, domain.ErrNotReady) {
				t.Fatalf("ExecProcess = %v, want ErrNotReady", err)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("the guest was reached for a %v sandbox: %v", to, got)
			}
		})
	}
}

// TestExecGuestVanishedAnswersWithTheState: the same table on the OTHER half of
// the race — the sandbox was Ready when the use case read it, so the guest call is
// attempted, and it fails because the VM died in the meantime. The use case
// re-reads the aggregate instead of surfacing the adapter's transport error, and
// carries both: the state the client acts on and the cause a log names.
func TestExecGuestVanishedAnswersWithTheState(t *testing.T) {
	boom := errors.New("guest connection reset")
	cases := []struct {
		name string
		to   domain.State
		want error
	}{
		{"stopping", domain.StateStopping, ErrSandboxStopping},
		{"snapshotting", domain.StateSnapshotting, ErrSandboxSnapshotting},
		{"failed", domain.StateFailed, ErrSandboxNotResumable},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/exec", func(t *testing.T) {
			h := newHarness()
			sb := h.readySandbox(t)
			h.agent.FailExec(boom)
			if tc.to == domain.StateFailed {
				// Ready→Failed is not a legal edge; the path is through Stopping.
				moveState(t, sb, domain.StateStopping)
			}
			moveState(t, sb, tc.to)

			_, err := NewExecProcess(h.deps(), repoWith(sb)).ExecProcess(context.Background(), sb.ID(),
				ports.Command{Path: "/bin/true"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("ExecProcess = %v, want %v", err, tc.want)
			}
		})
	}

	// A real stop preserves the writable, so the state that a guest failure then
	// races into is the resume signal (410), not the discarded-disk conflict.
	t.Run("stopped with a preserved disk/exec", func(t *testing.T) {
		h := newHarness()
		sb, repo := h.stoppedSandbox(t)
		h.machines.Drop(sb.MachineRef())
		h.agent.FailExec(boom)

		_, err := NewExecProcess(h.deps(), repo).ExecProcess(context.Background(), sb.ID(),
			ports.Command{Path: "/bin/true"})
		if !errors.Is(err, ErrSandboxStopped) {
			t.Fatalf("ExecProcess = %v, want ErrSandboxStopped", err)
		}
	})
}

// TestExecGuestFailureWithALiveStateIsTheAdapterError: the guest call failed and
// the sandbox is STILL Ready — the VM is alive, the command is not. There is no
// state to report, so the adapter's own error is the answer, not a 410/409/422
// invented out of a transport failure.
func TestExecGuestFailureWithALiveStateIsTheAdapterError(t *testing.T) {
	boom := errors.New("command not found")
	h := newHarness()
	sb := h.readySandbox(t)
	h.agent.FailExec(boom)

	_, err := NewExecProcess(h.deps(), repoWith(sb)).ExecProcess(context.Background(), sb.ID(),
		ports.Command{Path: "/bin/nope"})
	if !errors.Is(err, boom) {
		t.Fatalf("ExecProcess = %v, want the adapter error %v", err, boom)
	}
	if errors.Is(err, ErrSandboxStopped) || errors.Is(err, ErrSandboxStopping) ||
		errors.Is(err, ErrSandboxSnapshotting) || errors.Is(err, ErrSandboxNotResumable) {
		t.Fatalf("ExecProcess = %v invented a state refusal for a live sandbox", err)
	}
}

// TestRunCommandGuestFailureWithALiveStateIsTheAdapterError is the same rule for
// the streaming port.
func TestRunCommandGuestFailureWithALiveStateIsTheAdapterError(t *testing.T) {
	boom := errors.New("spawn refused")
	h := newHarness()
	sb := h.readySandbox(t)
	h.stream.FailStart(boom)

	_, err := NewRunCommand(h.deps(), repoWith(sb)).RunCommand(context.Background(), sb.ID(),
		ports.Command{Path: "/bin/echo"})
	if !errors.Is(err, boom) {
		t.Fatalf("RunCommand = %v, want the adapter error %v", err, boom)
	}
}

// TestExecLostHandleOnAReadySandboxStaysMachineNotFound: a handle missing while
// the aggregate STILL says Ready names no state. It is a wiring fault and keeps
// its own sentinel so the adapter answers the managed 409 and a log can name it.
func TestExecLostHandleOnAReadySandboxStaysMachineNotFound(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	h.machines.Drop(sb.MachineRef())

	_, err := NewExecProcess(h.deps(), repoWith(sb)).ExecProcess(context.Background(), sb.ID(),
		ports.Command{Path: "/bin/true"})
	if !errors.Is(err, domain.ErrMachineNotFound) {
		t.Fatalf("err = %v, want ErrMachineNotFound", err)
	}
}

// TestExecOfAVanishedSandboxIsNotFound: a sandbox the repo no longer holds is the
// not-found answer, not a state code for something that is gone.
func TestExecOfAVanishedSandboxIsNotFound(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)

	_, err := NewExecProcess(h.deps(), NewRepo()).ExecProcess(context.Background(), sb.ID(),
		ports.Command{Path: "/bin/true"})
	if !errors.Is(err, domain.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want ErrSandboxNotFound", err)
	}
}
