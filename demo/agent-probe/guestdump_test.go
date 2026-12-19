package main

import (
	"strings"
	"testing"

	tptypes "kata-agent-probe/internal/kata/protocols"
)

// The live M5 failure: the dump printed nothing at all, so the log could not
// say whether `ip` was missing, refused the flag, or wrote to stderr that the
// probe discarded. The dump is now a sequence, and every command reports its
// own exit code with stdout and stderr merged.
func TestGuestInterfaceDumpScriptListsEveryCommand(t *testing.T) {
	script := guestInterfaceDumpScript()

	for _, want := range []string{
		`printf '$ %s  (exit %s)\n' "ip addr show" "$?"`,
		`printf '$ %s  (exit %s)\n' "ip addr show dev eth0" "$?"`,
		`printf '$ %s  (exit %s)\n' "ip -o addr show" "$?"`,
		`printf '$ %s  (exit %s)\n' "ip link show dev eth0" "$?"`,
		`printf '$ %s  (exit %s)\n' "cat /sys/class/net/eth0/address" "$?"`,
		`printf '$ %s  (exit %s)\n' "cat /sys/class/net/eth0/mtu" "$?"`,
		`printf '$ %s  (exit %s)\n' "cat /proc/net/route" "$?"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("dump script %q is missing %q", script, want)
		}
	}

	// Nothing may abort the dump: no errexit, and no command may be joined to
	// its neighbour with && (which would skip the rest after a failure).
	if strings.Contains(script, "set -e") {
		t.Errorf("dump script must not enable errexit: %q", script)
	}
	if strings.Contains(script, " && ") {
		t.Errorf("dump script must not chain commands with &&; each runs regardless: %q", script)
	}
	// stdout and stderr are merged per command, so a headline error from `ip`
	// cannot be swallowed the way it was in the live run.
	for _, cmd := range guestInterfaceDumpCommands() {
		joined := cmd + " 2>&1\n"
		if !strings.Contains(script, joined) {
			t.Errorf("dump script %q does not merge stderr into %q", script, cmd)
		}
	}
}

// The header is the line an operator greps for, and it must say up front that
// the block is informational: its absence is not a failure.
func TestFormatGuestDumpHeader(t *testing.T) {
	const header = "M5 --- guest interface dump (informational) ---"
	out := formatGuestDump("$ ip addr show  (exit 0)\n1: lo: ...\n")

	if !strings.HasPrefix(out, header) {
		t.Fatalf("dump = %q, want prefix %q", out, header)
	}
	if !strings.Contains(out, "$ ip addr show  (exit 0)") {
		t.Fatalf("dump %q lost the command output", out)
	}
}

// An empty guest answer must still print the header, so the log proves the dump
// ran instead of leaving a silent gap.
func TestFormatGuestDumpEmptyStillPrintsHeader(t *testing.T) {
	out := formatGuestDump("   \n")
	if !strings.Contains(out, "M5 --- guest interface dump (informational) ---") {
		t.Fatalf("dump %q dropped the header for empty guest output", out)
	}
	if !strings.Contains(out, "<no output>") {
		t.Fatalf("dump %q should mark empty guest output, got %q", out, out)
	}
}

// The agent's UpdateInterface reply is the state that was actually applied.
// The MTU must be visible there: it is the field whose 0 caused the EINVAL.
func TestFormatGuestInterfaceReply(t *testing.T) {
	iface := &tptypes.Interface{
		Device: "eth0",
		Name:   "eth0",
		HwAddr: "aa:fc:00:00:00:01",
		Mtu:    1500,
		IPAddresses: []*tptypes.IPAddress{
			{Family: tptypes.IPFamily_v4, Address: "10.0.0.2", Mask: "30"},
		},
	}
	got := formatGuestInterfaceReply(iface)

	for _, want := range []string{
		`name="eth0"`,
		`device="eth0"`,
		`hwAddr="aa:fc:00:00:00:01"`,
		"mtu=1500",
		"10.0.0.2/30",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("reply line %q is missing %q", got, want)
		}
	}
	if !strings.HasPrefix(got, "M3a agent UpdateInterface reply:") {
		t.Errorf("reply line %q must carry the M3a label", got)
	}
}

// A nil reply (an agent that answers with an empty message) must not panic.
func TestFormatGuestInterfaceReplyNil(t *testing.T) {
	got := formatGuestInterfaceReply(nil)
	if !strings.Contains(got, "(none)") {
		t.Fatalf("nil reply = %q, want an explicit (none) marker", got)
	}
}
