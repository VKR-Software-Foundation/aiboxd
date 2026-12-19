package network

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// ctxProbeRunner wraps the recorder and fails every command whose context is
// already done, exactly as ExecRunner does through exec.CommandContext. It also
// records how many commands ran with a live context and how many with a dead one,
// so a test can tell "cleanup ran on a detached context" from "cleanup ran and
// was refused by the cancelled caller".
type ctxProbeRunner struct {
	*recorder
	mu        sync.Mutex
	live      int
	cancelled int
}

func (r *ctxProbeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	if ctx.Err() != nil {
		r.cancelled++
		r.mu.Unlock()
		return nil, errors.New("context canceled before running " + name)
	}
	r.live++
	r.mu.Unlock()
	return r.recorder.Run(ctx, name, args...)
}

func (r *ctxProbeRunner) counts() (live, cancelled int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live, r.cancelled
}

// TestDetachRunsOnACancelledContext pins the teardown contract.
//
// Every command runs through n.cfg.Runner.Run(ctx, ...), and the production
// runner is exec.CommandContext, which refuses to start once ctx is done. Detach
// is compensation: app.stop calls it while the request that started the sandbox
// may already have been cancelled, and a stop that skips the netns delete leaks
// the namespace, the TAP and the veth. The cleanup must therefore run on a
// context detached from the caller's cancellation.
//
// The runner below reproduces the production behaviour (a dead ctx fails the
// command), so a Detach that forwarded the cancelled caller context removes
// NOTHING and this test sees zero live cleanup commands.
func TestDetachRunsOnACancelledContext(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)

	probe := &ctxProbeRunner{recorder: rec}
	n := newAdapter(t, probe, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := n.Detach(ctx, att); err != nil {
		t.Fatalf("Detach with a cancelled caller context: %v", err)
	}

	live, cancelled := probe.counts()
	if cancelled != 0 {
		t.Fatalf("%d cleanup commands ran with an already-cancelled context; the production runner "+
			"would refuse them, so the namespace and TAP survive a stop whose request was cancelled", cancelled)
	}
	if live == 0 {
		t.Fatal("Detach ran no command at all on a cancelled caller context: the namespace was never deleted")
	}
}

// TestAttachCleanupRunsOnACancelledContext pins the create-failure cleanup. When
// Attach fails after `ip netns add` (here the TAP creation is refused), the
// namespace it created must be removed even though the caller's context is
// cancelled by the time cleanup runs: an attachment nobody was told about is one
// nobody will Detach, so this cleanup is the only thing that removes it.
//
// The cancellation is applied AFTER the namespace is created, which is the only
// point where it matters: a context cancelled before `ip netns add` fails that
// step and there is no namespace to remove.
func TestAttachCleanupRunsOnACancelledContext(t *testing.T) {
	rec := &recorder{}
	rec.linkLines = []string{linkCarrier}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Cancel the caller's context the moment the namespace exists, and refuse the
	// TAP creation so Attach fails and must clean the namespace up on a context
	// the caller has already cancelled.
	rec.onRun = func(c cmd, _ int) {
		if hasArgs(c, "netns", "add") {
			cancel()
		}
	}
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		if hasArgs(c, "tuntap", "add") {
			return nil, errors.New("operation not permitted")
		}
		return nil, errNoOpinion
	}

	probe := &ctxProbeRunner{recorder: rec}
	n := newAdapter(t, probe, nil)

	if _, err := n.Attach(ctx, "sb-1"); err == nil {
		t.Fatal("Attach with a refused TAP creation = nil error, want a failure")
	}

	// The cleanup, not the creation steps, is what must survive cancellation:
	// those run on the caller's context by design (a cancelled create should
	// fail fast). What must not happen is the netns delete inheriting that
	// cancellation.
	if !containsLine(rec.lines(), "ip netns del ") {
		t.Fatalf("the failed Attach did not remove the netns it created; commands: %v", rec.lines())
	}
	live, _ := probe.counts()
	if live == 0 {
		t.Fatal("no command ran with a live context after a cancelled-ctx Attach failure: " +
			"the cleanup inherited the caller's cancellation")
	}
}

func hasArgs(c cmd, want ...string) bool {
	for _, w := range want {
		found := false
		for _, a := range c.args {
			if a == w {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func containsLine(lines []string, substr string) bool {
	for _, l := range lines {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}
