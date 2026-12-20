package network

import (
	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/infra/network/naming"
	"aiboxd/internal/infra/network/testkit"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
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

// The carrier wait keys on LOWER_UP, not UP: a tap that is up but has no peer must not be treated as ready.

// isLinkShow reports whether c is the carrier observation command:
// ip netns exec <ns> ip -o link show dev <tap> (run.sh:701).
func isLinkShow(c testkit.Cmd) bool {
	return c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "exec") && hasPrefixArgs(c.Args[3:], "ip", "-o", "link", "show")
}

// linkShowLine is the exact shape `ip -o link show dev tap0` prints, with the
// flag list as the demo's own parser reads it: everything between '<' and '>'
// (run.sh:503-508). Only the flags differ between the cases below.
func linkShowLine(flags string) string {
	return "3: tap0: <" + flags + "> mtu 1500 qdisc fq_codel state UNKNOWN mode DEFAULT group default qlen 1000\\    link/ether " + provenMAC + " brd ff:ff:ff:ff:ff:ff"
}

// errNoOpinion makes a response func say "not my command".
var errNoOpinion = testkit.ErrNoOpinion

// linkUp is a TAP that is administratively up on purpose (run.sh:484) but has
// no process holding its tun fd yet: no carrier.
var linkUp = linkShowLine("BROADCAST,MULTICAST,UP")

// linkCarrier is the same link once Firecracker holds the tap fd (run.sh:705).
var linkCarrier = linkShowLine("BROADCAST,MULTICAST,UP,LOWER_UP")

// TestCarrierRequiresLowerUpNotUp is the carrier rule, expressed against the
// POST-BOOT step.
//
// A TAP we set up ourselves reports UP unconditionally from that moment
// (run.sh:690-696). Matching the token "UP" therefore proves nothing, and it
// matches "LOWER_UP" as a substring too, which is how such a check looks right
// while being unable to fail. LOWER_UP is the signal: it is set only while
// some process holds the tun fd (run.sh:704-707).
//
// It is NOT part of Attach. Attach runs before sandbox.Runtime.Boot
// (app/create.go:124 then :134), and nothing holds the tun fd yet, so a poll
// there could only time out. Attach's own test asserts it returns with the link
// administratively up and does not wait for carrier.
//
// Two halves: a link that reports only UP must be polled past, and only
// succeeds on the line that carries LOWER_UP; a link that never reports
// LOWER_UP must time out with the named carrier error rather than hang or
// silently succeed.
func TestCarrierRequiresLowerUpNotUp(t *testing.T) {
	const pollBudget = 50 * time.Millisecond

	// The attachment Attach would have returned.
	later, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1", TAP: "tap-sb-1", IP: provenGuestIP, PrefixLen: provenPrefix, MAC: provenMAC,
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}

	t.Run("keeps polling past UP and succeeds on LOWER_UP", func(t *testing.T) {
		rec := &testkit.Runner{}
		// Two carrier-less observations, then carrier.
		rec.LinkLines = []string{linkUp, linkUp, linkCarrier}
		n := newAdapter(t, rec, func(c *Config) {
			c.CarrierTimeout = pollBudget
			c.PollInterval = time.Millisecond
		})

		if err := n.Carrier(context.Background(), later); err != nil {
			t.Fatalf("Carrier: %v", err)
		}

		linkShows := 0
		for _, l := range rec.Lines() {
			if strings.Contains(l, "ip -o link show") {
				linkShows++
			}
		}
		// Three observations: two without carrier, one with. A check that
		// matched "UP" would have stopped after the first.
		if linkShows != 3 {
			t.Fatalf("polled the link %d times, want 3 (two without LOWER_UP, then one with); a check matching UP stops at 1", linkShows)
		}
	})

	t.Run("times out when only UP is ever reported", func(t *testing.T) {
		rec := &testkit.Runner{}
		rec.LinkLines = []string{linkUp}
		n := newAdapter(t, rec, func(c *Config) {
			c.CarrierTimeout = pollBudget
			c.PollInterval = time.Millisecond
		})

		err := n.Carrier(context.Background(), later)
		if err == nil {
			t.Fatal("Carrier succeeded on a link that never reported LOWER_UP; UP is not carrier")
		}
		if !errors.Is(err, ErrCarrierTimeout) {
			t.Fatalf("err = %v, want ErrCarrierTimeout", err)
		}
		if !strings.Contains(err.Error(), naming.TapName("sb-1")) {
			t.Fatalf("carrier timeout error %q does not name the TAP %q", err, naming.TapName("sb-1"))
		}

		// It must have actually polled more than once: one link show and then
		// an immediate give-up is a timeout in name only.
		linkShows := 0
		for _, l := range rec.Lines() {
			if strings.Contains(l, "ip -o link show") {
				linkShows++
			}
		}
		if linkShows < 2 {
			t.Fatalf("polled the link %d time(s) before timing out, want repeated polling", linkShows)
		}
	})

	// The rule has to hold at the flag level, not just end-to-end: LOWER_UP
	// contains the substring "UP", so a naive strings.Contains for UP is true
	// for both lists and cannot distinguish a link with carrier from one
	// without. hasFlag compares whole comma-separated flags instead.
	t.Run("whole-flag matching keeps UP and LOWER_UP distinguishable", func(t *testing.T) {
		carrierless := "BROADCAST,MULTICAST,UP"
		carrier := "BROADCAST,MULTICAST,UP,LOWER_UP"

		if hasFlag(carrierless, "LOWER_UP") {
			t.Fatal("the carrier-less flag list matched LOWER_UP")
		}
		if strings.Contains(carrierless, "LOWER_UP") {
			t.Fatal("premise broken: the carrier-less list should not even contain the substring")
		}
		if !hasFlag(carrier, "LOWER_UP") {
			t.Fatal("the carrier flag list did not match LOWER_UP")
		}
		// The trap: both lists match UP, so UP proves nothing.
		if !hasFlag(carrierless, "UP") || !hasFlag(carrier, "UP") {
			t.Fatal("expected UP in both lists: that is exactly why UP is not the carrier signal")
		}
		// And a naive substring test for UP is true for LOWER_UP too, which is
		// the failure this whole rule exists to prevent.
		if !strings.Contains(carrier, "UP") || !strings.Contains("BROADCAST,MULTICAST,UP,LOWER_UP", "LOWER_UP") {
			t.Fatal("premise broken: LOWER_UP must contain the substring UP")
		}
	})
}

// TestAttachDoesNotWaitForCarrier is the constraint that Attach runs before the
// VMM exists. Attach must return on a link that only ever reports UP, which is
// exactly the state of a real TAP before Firecracker attaches to it.
func TestAttachDoesNotWaitForCarrier(t *testing.T) {
	rec := &testkit.Runner{}
	// A link with no carrier, as it will be at Attach time.
	rec.LinkLines = []string{linkUp}
	n := newAdapter(t, rec, func(c *Config) {
		// A budget so short that any poll would fail, to prove none happens.
		c.CarrierTimeout = time.Millisecond
		c.PollInterval = time.Millisecond
	})

	done := make(chan error, 1)
	go func() {
		_, err := n.Attach(context.Background(), "sb-1")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Attach on a carrier-less TAP: %v; the VMM cannot have attached yet", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Attach blocked waiting for carrier, which cannot exist before Boot")
	}

	for _, l := range rec.Lines() {
		if strings.Contains(l, "ip -o link show") {
			t.Fatalf("Attach ran %q; carrier is a post-boot observation", l)
		}
	}
}
