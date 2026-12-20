package tests

import (
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"strings"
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

// The adapter seam: New validates its config and the exec runner runs a context-bound command.

// newAdapter builds an adapter over the testkit.Runner with the demo's values.
func newAdapter(t *testing.T, rec network.Runner, mutate func(*network.Config)) *network.Network {
	t.Helper()
	cfg := network.Config{
		Runner:   rec,
		NetNSDir: "/var/run/netns",
		VMMUID:   provenUID,
		VMMGID:   provenGID,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	n, err := network.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n
}

// attachOK attaches with a runner that reports carrier immediately.
func attachOK(t *testing.T, rec *testkit.Runner) model.Attachment {
	t.Helper()
	rec.LinkLines = []string{linkCarrier}
	n := newAdapter(t, rec, nil)
	att, err := n.Attach(context.Background(), "sb-1")
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	return att
}

// TestNewRejectsAnIncompleteConfig: a missing runner or a non-absolute netns
// dir is a configuration error at construction, not a surprise at the first
// create. An EMPTY dir is not an error: it defaults to /var/run/netns, the one
// place `ip netns` looks (run.sh:574).
func TestNewRejectsAnIncompleteConfig(t *testing.T) {
	good := network.Config{Runner: &testkit.Runner{}, NetNSDir: "/var/run/netns", VMMUID: provenUID, VMMGID: provenGID}
	tests := map[string]func(*network.Config){
		"no runner":          func(c *network.Config) { c.Runner = nil },
		"relative netns dir": func(c *network.Config) { c.NetNSDir = "netns" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := good
			mutate(&cfg)
			if _, err := network.New(cfg); err == nil {
				t.Fatal("New = nil error, want a rejection")
			} else if !errors.Is(err, network.ErrInvalidConfig) {
				t.Fatalf("New err = %v, want ErrInvalidConfig", err)
			}
		})
	}

	// The empty default is /var/run/netns, not a silently relative path.
	n, err := network.New(network.Config{Runner: &testkit.Runner{}, VMMUID: provenUID, VMMGID: provenGID})
	if err != nil {
		t.Fatalf("New with an empty netns dir: %v", err)
	}
	if got := n.NetNSPath("x"); got != "/var/run/netns/x" {
		t.Fatalf("netns path = %q, want /var/run/netns/x", got)
	}
}

// TestExecRunnerRunsCommandContext proves the production runner is a real
// os/exec seam and not a second abstraction: it runs a command and returns its
// stdout, and it surfaces a failure with the command's stderr.
func TestExecRunnerRunsCommandContext(t *testing.T) {
	out, err := network.ExecRunner{}.Run(context.Background(), "sh", "-c", "printf hello")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if string(out) != "hello" {
		t.Fatalf("stdout = %q, want hello", out)
	}

	_, err = network.ExecRunner{}.Run(context.Background(), "sh", "-c", "printf boom >&2; exit 3")
	if err == nil {
		t.Fatal("Run of a failing command = nil error")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error %q does not carry stderr", err)
	}
}

// TestImplementsPort keeps the adapter and the port from drifting apart.
func TestImplementsPort(t *testing.T) {
	var _ ports.Network = (*network.Network)(nil)
}
