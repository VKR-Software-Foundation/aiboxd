package app

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// readySandbox creates a sandbox through the real use case, so Exec and Stop
// are exercised against an aggregate that a real Create produced.
func (h *harness) readySandbox(t *testing.T) *domain.Sandbox {
	t.Helper()
	sb, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return sb
}

func TestExecProcessDelegatesToAgent(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	h.rec.Reset()
	h.agent.SetExecResult(ports.ExecResult{ExitCode: 3, Stdout: []byte("out"), Stderr: []byte("err")})

	uc := NewExecProcess(h.deps(), repoWith(sb))
	res, err := uc.ExecProcess(context.Background(), sb.ID(), ports.Command{Path: "/bin/sh", Args: []string{"-c", "exit 3"}})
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
	h.agent.SetExecResult(ports.ExecResult{ExitCode: 127})

	uc := NewExecProcess(h.deps(), repoWith(sb))
	res, err := uc.ExecProcess(context.Background(), sb.ID(), ports.Command{Path: "/nope"})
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
		to   domain.State
		want error
	}{
		{name: "pending", to: domain.StatePending, want: domain.ErrNotReady},
		{name: "booting", to: domain.StateBooting, want: domain.ErrNotReady},
		// A verb that changes the VM yields a retryable 422 rather than the generic
		// not-ready, so the client acts on the state instead of retrying blind.
		{name: "stopping", to: domain.StateStopping, want: ErrSandboxStopping},
		{name: "snapshotting", to: domain.StateSnapshotting, want: ErrSandboxSnapshotting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness()
			sb := sandboxIn(t, tt.to)
			h.rec.Reset()

			uc := NewExecProcess(h.deps(), repoWith(sb))
			_, err := uc.ExecProcess(context.Background(), sb.ID(), ports.Command{Path: "/bin/true"})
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
		sb := sandboxIn(t, domain.StateStopped)
		uc := NewExecProcess(h.deps(), repoWith(sb))
		if _, err := uc.ExecProcess(context.Background(), sb.ID(), ports.Command{Path: "/bin/true"}); !errors.Is(err, ErrSandboxNotResumable) {
			t.Fatalf("err = %v, want ErrSandboxNotResumable", err)
		}
	})
	t.Run("failed", func(t *testing.T) {
		h := newHarness()
		sb := sandboxIn(t, domain.StateFailed)
		uc := NewExecProcess(h.deps(), repoWith(sb))
		if _, err := uc.ExecProcess(context.Background(), sb.ID(), ports.Command{Path: "/bin/true"}); !errors.Is(err, ErrSandboxNotResumable) {
			t.Fatalf("err = %v, want ErrSandboxNotResumable", err)
		}
	})
}

func TestExecProcessUnknownSandbox(t *testing.T) {
	h := newHarness()
	uc := NewExecProcess(h.deps(), NewRepo())
	_, err := uc.ExecProcess(context.Background(), "missing", ports.Command{Path: "/bin/true"})
	if !errors.Is(err, domain.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want ErrSandboxNotFound", err)
	}
}

func TestExecProcessAgentErrorIsReturned(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	boom := errors.New("channel died")
	h.agent.FailExec(boom)

	uc := NewExecProcess(h.deps(), repoWith(sb))
	_, err := uc.ExecProcess(context.Background(), sb.ID(), ports.Command{Path: "/bin/true"})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
}

func repoWith(sb *domain.Sandbox) *Repo {
	r := NewRepo()
	r.Put(sb)
	return r
}

// moveState walks a sandbox forward to want through legal transitions only, or
// builds a fresh one already in want when want is behind the current state.
//
// A sandbox handed in may already be Ready (the snapshot tests take one from the
// real create) or Booting (a test that jumped the aggregate forward itself), so
// each step is taken only when the sandbox is not already past it: a Ready
// sandbox does not re-enter Booting, and a Booting one does not enter it again.
func moveState(t *testing.T, sb *domain.Sandbox, want domain.State) {
	t.Helper()
	if sb.State() == want {
		return
	}
	path, ok := map[domain.State][]domain.State{
		domain.StateBooting:      {domain.StateBooting},
		domain.StateReady:        {domain.StateBooting, domain.StateReady},
		domain.StateStopping:     {domain.StateBooting, domain.StateReady, domain.StateStopping},
		domain.StateStopped:      {domain.StateBooting, domain.StateReady, domain.StateStopping, domain.StateStopped},
		domain.StateSnapshotting: {domain.StateBooting, domain.StateReady, domain.StateSnapshotting},
		domain.StateFailed:       {domain.StateFailed},
	}[want]
	if !ok {
		t.Fatalf("moveState: no path to %v", want)
	}
	// START FROM THE SANDBOX'S OWN STATE: a sandbox handed in Ready is past
	// Booting, and re-entering it is illegal, so the path is trimmed to the
	// states that lie after the current one.
	for i, s := range path {
		if s == sb.State() {
			path = path[i+1:]
			break
		}
	}
	for _, s := range path {
		if err := sb.Advance(s); err != nil {
			t.Fatalf("Advance(%v) from %v: %v", s, sb.State(), err)
		}
	}
	if sb.State() != want {
		t.Fatalf("state = %v, want %v", sb.State(), want)
	}
}

// sandboxIn builds a fresh aggregate already in state want, so tests can cover
// states that Create never produces on its own (Pending, Booting) and states
// behind an already-created sandbox.
func sandboxIn(t *testing.T, state domain.State) *domain.Sandbox {
	t.Helper()
	img, err := domain.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := domain.NewMemoryMiB(domain.MinMemoryMiB)
	if err != nil {
		t.Fatal(err)
	}
	vcpu, err := domain.NewVCPUs(1)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := domain.NewSandbox("sb-fixed", img, mem, vcpu)
	if err != nil {
		t.Fatal(err)
	}
	moveState(t, sb, state)
	return sb
}
