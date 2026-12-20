package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/contexts/command"
	"aiboxd/internal/contexts/sandbox"
)

// The delegating half of ExecProcess: it does no I/O of its own, so what it
// returns is the agent's result verbatim and what it passes on is the command
// unchanged.

func TestExecProcessDelegatesToAgent(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	h.rec.Reset()
	h.agent.SetExecResult(command.ExecResult{ExitCode: 3, Stdout: []byte("out"), Stderr: []byte("err")})

	uc := command.NewExecProcess(h.deps(), repoWith(sb))
	res, err := uc.ExecProcess(context.Background(), sb.ID(), command.Command{Path: "/bin/sh", Args: []string{"-c", "exit 3"}})
	if err != nil {
		t.Fatalf("ExecProcess: %v", err)
	}
	if res.ExitCode != 3 {
		t.Fatalf("exit code = %v, want 3", res.ExitCode)
	}
	if string(res.Stdout) != "out" || string(res.Stderr) != "err" {
		t.Fatalf("result = %+v, want the agent's result verbatim", res)
	}
	if got := h.calls(); len(got) != 1 || got[0] != "agent.Exec" {
		t.Fatalf("calls = %v, want exactly [agent.Exec]", got)
	}
	execs := h.agent.Execs()
	if len(execs) != 1 || execs[0].Path != "/bin/sh" {
		t.Fatalf("agent received %+v, want the command verbatim", execs)
	}
}

func TestExecProcessNonZeroExitIsNotAnError(t *testing.T) {
	// A non-zero exit is a result. Reporting it as an error would make every
	// failing guest command look like a control-plane failure.
	h := newHarness()
	sb := h.readySandbox(t)
	h.agent.SetExecResult(command.ExecResult{ExitCode: 127})

	uc := command.NewExecProcess(h.deps(), repoWith(sb))
	res, err := uc.ExecProcess(context.Background(), sb.ID(), command.Command{Path: "/nope"})
	if err != nil {
		t.Fatalf("ExecProcess with exit 127 returned error %v, want nil", err)
	}
	if res.ExitCode != 127 {
		t.Fatalf("exit code = %v, want 127", res.ExitCode)
	}
}

func TestExecProcessRequiresReady(t *testing.T) {
	tests := []struct {
		name string
		to   sandbox.State
		want error
	}{
		{name: "pending", to: sandbox.StatePending, want: sandbox.ErrNotReady},
		{name: "booting", to: sandbox.StateBooting, want: sandbox.ErrNotReady},
		// A verb that changes the VM yields a retryable 422 rather than the generic
		// not-ready, so the client acts on the state instead of retrying blind.
		{name: "stopping", to: sandbox.StateStopping, want: sandbox.ErrSandboxStopping},
		{name: "snapshotting", to: sandbox.StateSnapshotting, want: sandbox.ErrSandboxSnapshotting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness()
			sb := sandboxIn(t, tt.to)
			h.rec.Reset()

			uc := command.NewExecProcess(h.deps(), repoWith(sb))
			_, err := uc.ExecProcess(context.Background(), sb.ID(), command.Command{Path: "/bin/true"})
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("agent was called for a non-ready sandbox: %v", got)
			}
		})
	}
}

func TestExecProcessTerminalStates(t *testing.T) {
	t.Run("stopped", func(t *testing.T) {
		h := newHarness()
		sb := sandboxIn(t, sandbox.StateStopped)
		uc := command.NewExecProcess(h.deps(), repoWith(sb))
		if _, err := uc.ExecProcess(context.Background(), sb.ID(), command.Command{Path: "/bin/true"}); !errors.Is(err, sandbox.ErrSandboxNotResumable) {
			t.Fatalf("err = %v, want ErrSandboxNotResumable", err)
		}
	})
	t.Run("failed", func(t *testing.T) {
		h := newHarness()
		sb := sandboxIn(t, sandbox.StateFailed)
		uc := command.NewExecProcess(h.deps(), repoWith(sb))
		if _, err := uc.ExecProcess(context.Background(), sb.ID(), command.Command{Path: "/bin/true"}); !errors.Is(err, sandbox.ErrSandboxNotResumable) {
			t.Fatalf("err = %v, want ErrSandboxNotResumable", err)
		}
	})
}

func TestExecProcessUnknownSandbox(t *testing.T) {
	h := newHarness()
	uc := command.NewExecProcess(h.deps(), sandbox.NewRepo())
	_, err := uc.ExecProcess(context.Background(), "missing", command.Command{Path: "/bin/true"})
	if !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want ErrSandboxNotFound", err)
	}
}

func TestExecProcessAgentErrorIsReturned(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	boom := errors.New("channel died")
	h.agent.FailExec(boom)

	uc := command.NewExecProcess(h.deps(), repoWith(sb))
	_, err := uc.ExecProcess(context.Background(), sb.ID(), command.Command{Path: "/bin/true"})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
}
