package network

import (
	"aiboxd/internal/infra/network/testkit"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// The proven values, copied field by field from demo/jailer-net/run.sh and
// written as literals here so the adapter cannot be made to pass by changing
// both sides together.
//
//	run.sh:52  NETNS=jn-demo
//	run.sh:56  TAP=tap0
//	run.sh:57  GUEST_MAC=aa:fc:00:00:00:01
//	run.sh:58  HOST_IP=10.0.0.1
//	run.sh:59  GUEST_IP=10.0.0.2
//	run.sh:60  RUN_UID=1000
//	run.sh:61  RUN_GID=1000

// Detach reverses exactly what Attach built, tolerates a missing netns, and runs on a cancelled caller context.

// TestDetachIsIdempotent is the compensation contract: app calls Detach from
// every failed create and from stop, and a second call must not error.
func TestDetachIsIdempotent(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t, rec)
	n := newAdapter(t, rec, nil)

	ctx := context.Background()
	if err := n.Detach(ctx, att); err != nil {
		t.Fatalf("first Detach: %v", err)
	}
	if err := n.Detach(ctx, att); err != nil {
		t.Fatalf("second Detach: %v", err)
	}
}

// TestDetachReversesTheDemoOrder pins the teardown sequence.
//
// The demo deletes the netns and only then chases a host-visible TAP it might
// have leaked (run.sh:203-206): deleting the netns destroys the TAP inside it,
// so the TAP deletion is a best-effort sweep, not a required step. It must not
// be inverted, or a real TAP inside a live netns is left to the netns.
func TestDetachReversesTheDemoOrder(t *testing.T) {
	rec := &testkit.Runner{}
	rec.LinkLines = []string{linkCarrier}
	n := newAdapter(t, rec, nil)
	ctx := context.Background()
	att, err := n.Attach(ctx, "sb-1")
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	before := len(rec.Lines())
	if err := n.Detach(ctx, att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	lines := rec.Lines()[before:]

	want := []string{
		"ip netns del " + att.NetworkID(), // run.sh:203
		"ip link del " + att.TAP(),        // run.sh:206
	}
	if !equalLines(lines, want) {
		t.Fatalf("Detach ran\n  %s\nwant\n  %s", strings.Join(lines, "\n  "), strings.Join(want, "\n  "))
	}
}

// TestDetachIsSafeForAMissingNetns: a netns that is already gone is not an
// error. `ip netns del` exits non-zero for a name that does not exist, and a
// create that failed before the namespace was made calls Detach anyway.
func TestDetachIsSafeForAMissingNetns(t *testing.T) {
	rec := &testkit.Runner{}
	rec.LinkLines = []string{linkCarrier}
	att := attachOK(t, rec)
	n := newAdapter(t, rec, nil)

	// From here on every removal reports the namespace is gone.
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		switch {
		case c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "del"):
			return nil, errors.New("Cannot remove namespace file \"/var/run/netns/" + provenNetNS + "\": No such file or directory")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "link", "del"):
			return nil, errors.New("Cannot find device \"" + provenTAP + "\"")
		}
		return nil, errNoOpinion
	}

	if err := n.Detach(context.Background(), att); err != nil {
		t.Fatalf("Detach of a missing netns: %v", err)
	}
	if err := n.Detach(context.Background(), att); err != nil {
		t.Fatalf("second Detach of a missing netns: %v", err)
	}
}

func hasPrefixArgs(args []string, prefix ...string) bool {
	if len(args) < len(prefix) {
		return false
	}
	for i := range prefix {
		if args[i] != prefix[i] {
			return false
		}
	}
	return true
}

// TestDetachReportsAnUnexpectedFailure: swallowing every error would make a
// genuinely stuck namespace look detached. A failure that is not "already
// gone" is reported and named.
func TestDetachReportsAnUnexpectedFailure(t *testing.T) {
	rec := &testkit.Runner{}
	rec.LinkLines = []string{linkCarrier}
	att := attachOK(t, rec)
	n := newAdapter(t, rec, nil)

	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "del") {
			return nil, errors.New("Operation not permitted")
		}
		return nil, errNoOpinion
	}

	err := n.Detach(context.Background(), att)
	if err == nil {
		t.Fatal("Detach with an EPERM netns deletion = nil error")
	}
	if !strings.Contains(err.Error(), "Operation not permitted") {
		t.Fatalf("error %q does not carry the command's stderr", err)
	}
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
	rec := &testkit.Runner{}
	att := attachOK(t, rec)

	probe := &ctxProbeRunner{Runner: rec}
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

// ctxProbeRunner wraps the testkit.Runner and fails every command whose context is
// already done, exactly as ExecRunner does through exec.CommandContext. It also
// records how many commands ran with a live context and how many with a dead one,
// so a test can tell "cleanup ran on a detached context" from "cleanup ran and
// was refused by the cancelled caller".
type ctxProbeRunner struct {
	*testkit.Runner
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
	return r.Runner.Run(ctx, name, args...)
}

func (r *ctxProbeRunner) counts() (live, cancelled int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live, r.cancelled
}
