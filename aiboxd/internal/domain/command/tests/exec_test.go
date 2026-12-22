package tests

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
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
func TestExecCommandsDoNotSerialiseOnTheOperationLock(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)

	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	uc := command.NewExecProcess(h.deps(), h.repo)
	for i := 0; i < 4; i++ {
		if _, err := uc.ExecProcess(context.Background(), sb.ID(), command.Command{Path: "/bin/true"}); err != nil {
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

	st, err := command.NewRunCommand(h.deps(), h.repo).RunCommand(context.Background(), sb.ID(),
		command.Command{Path: "/bin/echo"})
	if err != nil {
		t.Fatalf("RunCommand while the operation lock is held: %v; a command does not take that lock", err)
	}
	if _, err := st.Wait(context.Background()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// TestStopCompletesWhileALongExecIsInFlight: a command with its Wait still
// outstanding is in flight, and a stop must not park behind it.
func TestStopCompletesWhileALongExecIsInFlight(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	waitStarted := make(chan struct{})
	waitRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(waitRelease) }) }
	t.Cleanup(release)

	deps := h.deps()
	deps.Stream = &gatedWaitStreamer{
		inner:       h.stream,
		waitStarted: waitStarted,
		waitRelease: waitRelease,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := command.NewRunCommand(deps, h.repo).RunCommand(ctx, sb.ID(), command.Command{Path: "/bin/cat"})
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	defer st.Close()

	waitDone := make(chan error, 1)
	go func() {
		_, err := st.Wait(context.Background())
		waitDone <- err
	}()
	select {
	case <-waitStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait never started: the command was not in flight")
	}

	done := make(chan error, 1)
	go func() {
		done <- sandbox.NewStopSandbox(h.lifecycleDeps(), h.repo).StopSandbox(context.Background(), sb.ID())
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stop during a live command: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stop parked behind an in-flight command: a command must not hold the sandbox lock")
	}

	release()
	if err := <-waitDone; err != nil {
		t.Fatalf("Wait after release: %v", err)
	}
}

// TestExecLostHandleDuringStartAnswersWithTheState: the handle can vanish between
// the Ready check and Machines.Get — a stop dropped it after the handler's state
// check. The use case re-reads the aggregate and answers with the same table the
// HTTP session routes use.
func TestExecLostHandleDuringStartAnswersWithTheState(t *testing.T) {
	t.Run("stopped with a preserved disk/exec", func(t *testing.T) {
		h := newHarness()
		sb, repo := h.stoppedSandbox(t)
		h.machines.Drop(sb.MachineRef())

		_, err := command.NewExecProcess(h.deps(), repo).ExecProcess(context.Background(), sb.ID(),
			command.Command{Path: "/bin/true"})
		if !errors.Is(err, sandbox.ErrSandboxStopped) {
			t.Fatalf("ExecProcess = %v, want ErrSandboxStopped (410: the resume signal)", err)
		}
	})
	t.Run("stopped with a preserved disk/run", func(t *testing.T) {
		h := newHarness()
		sb, repo := h.stoppedSandbox(t)
		h.machines.Drop(sb.MachineRef())

		_, err := command.NewRunCommand(h.deps(), repo).RunCommand(context.Background(), sb.ID(),
			command.Command{Path: "/bin/echo"})
		if !errors.Is(err, sandbox.ErrSandboxStopped) {
			t.Fatalf("RunCommand = %v, want ErrSandboxStopped (410: the resume signal)", err)
		}
	})

	cases := []struct {
		name string
		to   sandbox.State
		want error
		why  string
	}{
		{"stopping", sandbox.StateStopping, sandbox.ErrSandboxStopping, "422: transient, retried"},
		{"snapshotting", sandbox.StateSnapshotting, sandbox.ErrSandboxSnapshotting, "422: transient, retried"},
		{"failed", sandbox.StateFailed, sandbox.ErrSandboxNotResumable, "409: terminal, no retry"},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/exec", func(t *testing.T) {
			h := newHarness()
			sb := h.readySandbox(t)
			h.machines.Drop(sb.MachineRef())
			moveState(t, sb, tc.to)

			_, err := command.NewExecProcess(h.deps(), h.repo).ExecProcess(context.Background(), sb.ID(),
				command.Command{Path: "/bin/true"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("ExecProcess = %v, want %v (%s)", err, tc.want, tc.why)
			}
		})
		t.Run(tc.name+"/run", func(t *testing.T) {
			h := newHarness()
			sb := h.readySandbox(t)
			h.machines.Drop(sb.MachineRef())
			moveState(t, sb, tc.to)

			_, err := command.NewRunCommand(h.deps(), h.repo).RunCommand(context.Background(), sb.ID(),
				command.Command{Path: "/bin/echo"})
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
	for _, to := range []sandbox.State{sandbox.StatePending, sandbox.StateBooting} {
		t.Run(to.String()+"/exec", func(t *testing.T) {
			h := newHarness()
			sb := sandboxIn(t, to)
			h.repo.Put(sb)
			h.rec.Reset()

			_, err := command.NewExecProcess(h.deps(), h.repo).ExecProcess(context.Background(), sb.ID(),
				command.Command{Path: "/bin/true"})
			if !errors.Is(err, sandbox.ErrNotReady) {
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
// attempted, and it fails because the VM died in the meantime.
func TestExecGuestVanishedAnswersWithTheState(t *testing.T) {
	boom := errors.New("guest connection reset")
	cases := []struct {
		name string
		to   sandbox.State
		want error
	}{
		{"stopping", sandbox.StateStopping, sandbox.ErrSandboxStopping},
		{"snapshotting", sandbox.StateSnapshotting, sandbox.ErrSandboxSnapshotting},
		{"failed", sandbox.StateFailed, sandbox.ErrSandboxNotResumable},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/exec", func(t *testing.T) {
			h := newHarness()
			sb := h.readySandbox(t)
			h.agent.FailExec(boom)
			if tc.to == sandbox.StateFailed {
				moveState(t, sb, sandbox.StateStopping)
			}
			moveState(t, sb, tc.to)

			_, err := command.NewExecProcess(h.deps(), h.repo).ExecProcess(context.Background(), sb.ID(),
				command.Command{Path: "/bin/true"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("ExecProcess = %v, want %v", err, tc.want)
			}
		})
	}

	t.Run("stopped with a preserved disk/exec", func(t *testing.T) {
		h := newHarness()
		sb, repo := h.stoppedSandbox(t)
		h.machines.Drop(sb.MachineRef())
		h.agent.FailExec(boom)

		_, err := command.NewExecProcess(h.deps(), repo).ExecProcess(context.Background(), sb.ID(),
			command.Command{Path: "/bin/true"})
		if !errors.Is(err, sandbox.ErrSandboxStopped) {
			t.Fatalf("ExecProcess = %v, want ErrSandboxStopped", err)
		}
	})
}

// TestExecGuestFailureWithALiveStateIsTheAdapterError: the guest call failed and
// the sandbox is STILL Ready — no state to report, so the adapter's own error is
// the answer.
func TestExecGuestFailureWithALiveStateIsTheAdapterError(t *testing.T) {
	boom := errors.New("command not found")
	h := newHarness()
	sb := h.readySandbox(t)
	h.agent.FailExec(boom)

	_, err := command.NewExecProcess(h.deps(), h.repo).ExecProcess(context.Background(), sb.ID(),
		command.Command{Path: "/bin/nope"})
	if !errors.Is(err, boom) {
		t.Fatalf("ExecProcess = %v, want the adapter error %v", err, boom)
	}
	if errors.Is(err, sandbox.ErrSandboxStopped) || errors.Is(err, sandbox.ErrSandboxStopping) ||
		errors.Is(err, sandbox.ErrSandboxSnapshotting) || errors.Is(err, sandbox.ErrSandboxNotResumable) {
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

	_, err := command.NewRunCommand(h.deps(), h.repo).RunCommand(context.Background(), sb.ID(),
		command.Command{Path: "/bin/echo"})
	if !errors.Is(err, boom) {
		t.Fatalf("RunCommand = %v, want the adapter error %v", err, boom)
	}
}

// TestExecLostHandleOnAReadySandboxStaysMachineNotFound: a handle missing while
// the aggregate STILL says Ready names no state. It is a wiring fault and keeps
// its own sentinel.
func TestExecLostHandleOnAReadySandboxStaysMachineNotFound(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	h.machines.Drop(sb.MachineRef())

	_, err := command.NewExecProcess(h.deps(), h.repo).ExecProcess(context.Background(), sb.ID(),
		command.Command{Path: "/bin/true"})
	if !errors.Is(err, sandbox.ErrMachineNotFound) {
		t.Fatalf("err = %v, want ErrMachineNotFound", err)
	}
}

// TestExecOfAVanishedSandboxIsNotFound: a sandbox the repo no longer holds is the
// not-found answer.
func TestExecOfAVanishedSandboxIsNotFound(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)

	_, err := command.NewExecProcess(h.deps(), sandbox.NewRepo()).ExecProcess(context.Background(), sb.ID(),
		command.Command{Path: "/bin/true"})
	if !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want ErrSandboxNotFound", err)
	}
}
