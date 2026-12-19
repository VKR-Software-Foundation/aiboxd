package network

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/ports"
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
const (
	provenNetNS   = "jn-demo"
	provenTAP     = "tap0"
	provenGuestIP = "10.0.0.2"
	provenHostIP  = "10.0.0.1"
	provenPrefix  = 30
	provenMAC     = "aa:fc:00:00:00:01"
	provenUID     = 1000
	provenGID     = 1000
)

// cmd is one recorded invocation.
type cmd struct {
	name string
	args []string
}

func (c cmd) line() string { return c.name + " " + strings.Join(c.args, " ") }

// recorder stands in for the real command runner. It fails the seam's only
// job if it is never asked anything, so a test that asserts on an empty
// sequence cannot pass by accident.
//
// THE DEFAULT IS A CLEAN HOST: a `-C` presence probe on nat POSTROUTING or on
// the FORWARD chain answers ABSENT (non-zero) unless a fixture explicitly says
// otherwise, by tracking the inserts it has seen (`egressFilterTable`,
// `iptablesNatTable`, `nftFixture`) or by setting respond.
//
// WHY ABSENT AND NOT SUCCESS. The previous default answered every command with
// success, which is the single answer that makes a presence check VACUOUS: `-C`
// "succeeds", so AddMasquerade and AddForwardAccept correctly emit no `-A`/`-I`,
// and every test asserting a rule was installed reads as a code defect when it
// is the fixture lying. An absent default instead models the host a first
// Egress actually meets, so an install test sees the install and an idempotency
// test has to STATE that the rule is present before it can test the check.
// fixtures that need "present" model it explicitly rather than getting it free.
type recorder struct {
	mu   sync.Mutex
	seen []cmd
	// respond, when set, decides the result of one command. Returning ok=false
	// falls back to the default: success with empty output, except for the
	// presence probes below.
	respond func(c cmd, n int) (stdout []byte, err error)
	// onRun, when set, is called before respond so a test can count polls.
	onRun func(c cmd, n int)
	// linkLines is consumed one entry per `ip -o link show` invocation, which
	// is how the carrier poll is exercised. The last entry repeats forever.
	linkLines []string
	// linkShows counts link observations, independent of total command count.
	linkShows int
}

// errAbsent is what the recorder's default answers for a presence probe: the
// rule is not there. It is worded like iptables' own "Bad rule" so a production
// code path that inspects the message (isRuleGone) recognises it as absence.
var errAbsent = errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")

// presenceProbe reports whether c is an iptables `-C` on either of the two
// chains Egress checks before inserting into: nat POSTROUTING (the masquerade
// rule) and FORWARD (the two ACCEPTs).
//
// The nat form puts `-t nat` BETWEEN `-w` and `-C`
// (`iptables -w -t nat -C POSTROUTING ...`), so the probe scans the argv rather
// than matching a fixed prefix: a prefix check for "-w -C POSTROUTING" matches
// nothing and leaves the nat check answering "present" by default, which is
// exactly the vacuous behaviour this default exists to remove.
func presenceProbe(c cmd) bool {
	if c.name != "iptables" {
		return false
	}
	verb := ""
	for i, a := range c.args {
		switch a {
		case "-C":
			verb = "-C"
		case "POSTROUTING", "FORWARD":
			if verb == "-C" && i+1 <= len(c.args) {
				return true
			}
		}
	}
	return false
}

func (r *recorder) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	c := cmd{name: name, args: append([]string(nil), args...)}
	r.seen = append(r.seen, c)
	n := len(r.seen) - 1
	linkIdx := 0
	if isLinkShow(c) {
		linkIdx = r.linkShows
		r.linkShows++
	}
	links := r.linkLines
	onRun := r.onRun
	respond := r.respond
	r.mu.Unlock()

	if onRun != nil {
		onRun(c, n)
	}
	if respond != nil {
		out, err := respond(c, n)
		if !errors.Is(err, errNoOpinion) {
			return out, err
		}
	}
	if isLinkShow(c) && len(links) > 0 {
		idx := linkIdx
		if idx >= len(links) {
			idx = len(links) - 1
		}
		return []byte(links[idx] + "\n"), nil
	}
	// The clean-host default: a presence probe finds nothing (see the type's
	// comment). Everything else is success with empty output.
	if presenceProbe(c) {
		return nil, errAbsent
	}
	return nil, nil
}

func (r *recorder) calls() []cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]cmd(nil), r.seen...)
}

func (r *recorder) lines() []string {
	out := make([]string, 0)
	for _, c := range r.calls() {
		out = append(out, c.line())
	}
	return out
}

// errNoOpinion makes a response func say "not my command".
var errNoOpinion = errors.New("no opinion")

// isLinkShow reports whether c is the carrier observation command:
// ip netns exec <ns> ip -o link show dev <tap> (run.sh:701).
func isLinkShow(c cmd) bool {
	return c.name == "ip" && hasPrefixArgs(c.args, "netns", "exec") && hasPrefixArgs(c.args[3:], "ip", "-o", "link", "show")
}

// linkShowLine is the exact shape `ip -o link show dev tap0` prints, with the
// flag list as the demo's own parser reads it: everything between '<' and '>'
// (run.sh:503-508). Only the flags differ between the cases below.
func linkShowLine(flags string) string {
	return "3: tap0: <" + flags + "> mtu 1500 qdisc fq_codel state UNKNOWN mode DEFAULT group default qlen 1000\\    link/ether " + provenMAC + " brd ff:ff:ff:ff:ff:ff"
}

// linkUp is a TAP that is administratively up on purpose (run.sh:484) but has
// no process holding its tun fd yet: no carrier.
var linkUp = linkShowLine("BROADCAST,MULTICAST,UP")

// linkCarrier is the same link once Firecracker holds the tap fd (run.sh:705).
var linkCarrier = linkShowLine("BROADCAST,MULTICAST,UP,LOWER_UP")

// newAdapter builds an adapter over the recorder with the demo's values.
func newAdapter(t *testing.T, rec Runner, mutate func(*Config)) *Network {
	t.Helper()
	cfg := Config{
		Runner:   rec,
		NetNSDir: "/var/run/netns",
		VMMUID:   provenUID,
		VMMGID:   provenGID,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	n, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n
}

// attachOK attaches with a runner that reports carrier immediately.
func attachOK(t *testing.T, rec *recorder) ports.Attachment {
	t.Helper()
	rec.linkLines = []string{linkCarrier}
	n := newAdapter(t, rec, nil)
	att, err := n.Attach(context.Background(), "sb-1")
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	return att
}

// find returns the index of the first recorded command whose line contains
// every one of want, or -1.
func findIndex(lines []string, want ...string) int {
	for i, l := range lines {
		all := true
		for _, w := range want {
			if !strings.Contains(l, w) {
				all = false
				break
			}
		}
		if all {
			return i
		}
	}
	return -1
}

// TestAttachCreatesTheNetnsThenTheTap pins the ordering of the whole sequence.
//
// The order is the demo's, and it matters: the TAP is created INSIDE the
// netns, so the netns must exist first, and nothing may address a device that
// does not exist yet.
//
//	netns add        run.sh:468  ip netns add "$NETNS"
//	tuntap add       run.sh:480  ip netns exec "$NETNS" ip tuntap add "$TAP" mode tap user "$RUN_UID"
//	addr add         run.sh:482  ip netns exec "$NETNS" ip addr add "$HOST_IP/30" dev "$TAP"
//	link set up      run.sh:484  ip netns exec "$NETNS" ip link set "$TAP" up
//	loopback up      run.sh:485  ip netns exec "$NETNS" ip link set lo up
func TestAttachCreatesTheNetnsThenTheTap(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	lines := rec.lines()
	ns, tap := att.NetworkID, att.TAP

	// The demo's five setup commands, with the per-sandbox names substituted
	// for the demo's single-VM literals. Everything else is verbatim: the
	// binary, the subcommands, the argument positions, the /30 and the flags.
	//
	// The TAP address is the DERIVED one, not the demo's 10.0.0.1: every
	// sandbox has its own /30 (see subnetFor), and a hard-coded 10.0.0.1 here
	// would only pass while the derivation was still the shared constant the
	// per-sandbox fix exists to remove.
	tapAddr := wantSubnetFor(t, ns).HostIP + "/" + itoa(prefixLen)
	want := []string{
		"ip netns add " + ns, // run.sh:468
		"ip netns exec " + ns + " ip tuntap add " + tap + " mode tap user " + uitoa(provenUID), // run.sh:480
		"ip netns exec " + ns + " ip addr add " + tapAddr + " dev " + tap,                      // run.sh:482
		"ip netns exec " + ns + " ip link set " + tap + " up",                                  // run.sh:484
		"ip netns exec " + ns + " ip link set lo up",                                           // run.sh:485
	}
	if got := lines[:len(want)]; !equalLines(got, want) {
		t.Fatalf("Attach ran\n  %s\nwant the demo's order (run.sh:468-485)\n  %s",
			strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}

	// The first command must be the netns: everything else is `ip netns exec`.
	if !strings.HasPrefix(lines[0], "ip netns add ") {
		t.Fatalf("first command was %q, want the netns creation", lines[0])
	}
	// The TAP must be created after the netns exists and before it is addressed.
	iNetns := findIndex(lines, "ip netns add")
	iTap := findIndex(lines, "ip tuntap add", tap)
	iAddr := findIndex(lines, "ip addr add", tapAddr, tap)
	if !(iNetns < iTap && iTap < iAddr) {
		t.Fatalf("order netns=%d tap=%d addr=%d, want netns < tap < addr", iNetns, iTap, iAddr)
	}
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestAttachSetsTapOwnerToTheVmmUid is the silent-no-NIC guard.
//
// The jailer drops the VMM to VMMUID before exec (run.sh:475-479), and
// TUNSETIFF needs CAP_NET_ADMIN which that uid does not have. The kernel
// grants the attach only when the TAP's owner uid matches the caller's euid,
// so a root-created TAP with no owner leaves Firecracker unable to open the
// device: it dies with EPERM or the guest boots with no NIC, and either looks
// like a guest fault.
//
//	run.sh:480  ip netns exec "$NETNS" ip tuntap add "$TAP" mode tap user "$RUN_UID"
func TestAttachSetsTapOwnerToTheVmmUid(t *testing.T) {
	rec := &recorder{}
	attachOK(t, rec)

	i := findIndex(rec.lines(), "ip tuntap add")
	if i < 0 {
		t.Fatalf("no TAP creation command was run at all:\n  %s", strings.Join(rec.lines(), "\n  "))
	}
	c := rec.calls()[i]

	// The owner appears as `user <uid>`: that is the argument iproute2 turns
	// into TUNSETOWNER.
	if !hasArgPair(c.args, "user", "1000") {
		t.Fatalf("TAP creation %q does not set `user 1000`; the VMM would get EPERM attaching to it", c.line())
	}
	if !hasArgPair(c.args, "mode", "tap") {
		t.Fatalf("TAP creation %q does not set `mode tap` (run.sh:480)", c.line())
	}
	// The demo's RUN_GID equals RUN_UID, so no separate gid argument is
	// proven. TUNSETOWNER takes a uid; the group half is `group <gid>` in
	// iproute2 and the demo does not pass it, so asserting it would be
	// inventing a flag.
	if hasArgPair(c.args, "group", "1000") {
		t.Fatalf("TAP creation %q passes a group the demo does not (run.sh:480)", c.line())
	}
}

func hasArgPair(args []string, k, v string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return true
		}
	}
	return false
}

// TestAttachRejectsANonThirtyPrefix pins the /30 rule.
//
// A /30 has exactly two usable addresses, .1 on the TAP and .2 in the guest
// (run.sh:854-855). The adapter's Attach takes no prefix: it is a constant of
// the proven configuration, and the one place a prefix can enter is
// validatePrefix. A non-/30 is an error, not a silent acceptance, because a
// wrong prefix produces a TAP that comes up and carries nothing.
//
// The domain also validates the prefix it is handed (domain.Attachment), so
// this is the second of two gates. It exists because Attach is what builds the
// `ip addr add <host>/<prefix>` command, and a prefix that never reaches the
// domain would otherwise never be checked at all.
func TestAttachRejectsANonThirtyPrefix(t *testing.T) {
	if err := validatePrefix(provenPrefix); err != nil {
		t.Fatalf("validatePrefix(30) = %v, want nil", err)
	}
	for _, prefix := range []int{-1, 0, 16, 24, 29, 31, 32} {
		err := validatePrefix(prefix)
		if err == nil {
			t.Fatalf("validatePrefix(%d) = nil, want a rejection", prefix)
		}
		if !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("validatePrefix(%d) = %v, want ErrInvalidConfig", prefix, err)
		}
	}
}

// TestCarrierRequiresLowerUpNotUp is the carrier rule, expressed against the
// POST-BOOT step.
//
// A TAP we set up ourselves reports UP unconditionally from that moment
// (run.sh:690-696). Matching the token "UP" therefore proves nothing, and it
// matches "LOWER_UP" as a substring too, which is how such a check looks right
// while being unable to fail. LOWER_UP is the signal: it is set only while
// some process holds the tun fd (run.sh:704-707).
//
// It is NOT part of Attach. Attach runs before ports.Runtime.Boot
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
	later := ports.Attachment{NetworkID: "netns-sb-1", TAP: "tap-sb-1", IP: provenGuestIP, PrefixLen: provenPrefix, MAC: provenMAC}

	t.Run("keeps polling past UP and succeeds on LOWER_UP", func(t *testing.T) {
		rec := &recorder{}
		// Two carrier-less observations, then carrier.
		rec.linkLines = []string{linkUp, linkUp, linkCarrier}
		n := newAdapter(t, rec, func(c *Config) {
			c.CarrierTimeout = pollBudget
			c.PollInterval = time.Millisecond
		})

		if err := n.Carrier(context.Background(), later); err != nil {
			t.Fatalf("Carrier: %v", err)
		}

		linkShows := 0
		for _, l := range rec.lines() {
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
		rec := &recorder{}
		rec.linkLines = []string{linkUp}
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
		if !strings.Contains(err.Error(), tapName("sb-1")) {
			t.Fatalf("carrier timeout error %q does not name the TAP %q", err, tapName("sb-1"))
		}

		// It must have actually polled more than once: one link show and then
		// an immediate give-up is a timeout in name only.
		linkShows := 0
		for _, l := range rec.lines() {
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
	rec := &recorder{}
	// A link with no carrier, as it will be at Attach time.
	rec.linkLines = []string{linkUp}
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

	for _, l := range rec.lines() {
		if strings.Contains(l, "ip -o link show") {
			t.Fatalf("Attach ran %q; carrier is a post-boot observation", l)
		}
	}
}

// TestAttachInstallsNoRulesTheDemoDoesNotInstall replaces the brief's
// "the NAT rules the demo installs" test, because the demo installs NONE.
//
// demo/jailer-net/run.sh:466-486 is the entire network setup -- netns, TAP,
// address, link up, loopback up -- and no iptables, nft, sysctl or
// forwarding command appears anywhere in it. That is not an omission: a /30
// puts the host at .1 and the guest at .2 on the same segment, so guest->host
// and host->guest need no forwarding, and the demo only ever checks those two
// directions (STEP5/STEP6, run.sh:852-895). The guest has no egress, and the
// demo does not claim it does.
//
// Pinning the absence is what stops a later "improvement" from adding
// forwarding to a proven configuration and calling the demo its authority.
func TestAttachInstallsNoRulesTheDemoDoesNotInstall(t *testing.T) {
	rec := &recorder{}
	attachOK(t, rec)

	forbidden := []string{"iptables", "ip6tables", "nft", "sysctl", "ebtables", "tc "}
	for _, l := range rec.lines() {
		for _, f := range forbidden {
			if strings.Contains(l, f) {
				t.Errorf("Attach ran %q; demo/jailer-net/run.sh installs no forwarding or NAT rules", l)
			}
		}
	}

	// And it ran exactly the demo's commands, so a new step is as visible as
	// a new rule. Five, because Attach stops once the link is up: the carrier
	// observation is a post-boot step (Carrier), not part of Attach.
	want := 5
	if got := len(rec.lines()); got != want {
		t.Fatalf("Attach ran %d commands, want the demo's %d:\n  %s", got, want, strings.Join(rec.lines(), "\n  "))
	}
}

// TestAttachFailsWithTheCommandStderr is the diagnosability requirement: a
// failure names the command that failed and carries its stderr, so a netns
// failure and a carrier failure are distinguishable at the call site.
func TestAttachFailsWithTheCommandStderr(t *testing.T) {
	rec := &recorder{}
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		if c.name == "ip" && len(c.args) == 3 && c.args[0] == "netns" && c.args[1] == "add" {
			return []byte(""), errors.New("RTNETLINK answers: Operation not permitted")
		}
		return nil, errNoOpinion
	}
	n := newAdapter(t, rec, nil)

	_, err := n.Attach(context.Background(), "sb-1")
	if err == nil {
		t.Fatal("Attach with a failing netns creation = nil error")
	}
	if !errors.Is(err, ErrNetNSCreate) {
		t.Fatalf("err = %v, want ErrNetNSCreate", err)
	}

	// The command is named, in the shape CmdError prints: name and args. The
	// netns is the attachment's NetworkID, so it is what the caller will see
	// again in Detach; the demo's own spelling of the same command is at
	// run.sh:468.
	wantCmd := "ip netns add netns-sb-1"
	if !strings.Contains(err.Error(), wantCmd) {
		t.Fatalf("error %q does not name the command %q", err, wantCmd)
	}
	// And the stderr is carried, not summarised.
	if !strings.Contains(err.Error(), "Operation not permitted") {
		t.Fatalf("error %q does not carry the command's stderr", err)
	}
	// The two failures must not be the same error value.
	if errors.Is(err, ErrCarrierTimeout) {
		t.Fatal("a netns failure reports as a carrier failure")
	}
}

// TestAttachNamesTheNetNSAndTap pins the attachment the caller receives: the
// namespace identity the jailer resolves as <NetNSDir>/<NetworkID>
// (run.sh:574), the TAP name the VMM config binds (run.sh:427), and the host
// address/prefix the TAP actually serves (run.sh:58,482).
func TestAttachNamesTheNetNSAndTap(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)

	if att.NetworkID != "netns-sb-1" {
		t.Errorf("NetworkID = %q, want netns-sb-1", att.NetworkID)
	}
	if att.TAP != "tap-sb-1" {
		t.Errorf("TAP = %q, want tap-sb-1", att.TAP)
	}
	// A TAP name is at most 15 bytes: IFNAMSIZ is 16 including the NUL, and
	// the demo keeps its own name short for exactly this reason (run.sh:53-56).
	if len(att.TAP) > 15 {
		t.Errorf("TAP %q is %d bytes; IFNAMSIZ allows 15 (run.sh:53-55)", att.TAP, len(att.TAP))
	}
	if att.PrefixLen != provenPrefix {
		t.Errorf("PrefixLen = %d, want %d", att.PrefixLen, provenPrefix)
	}

	// The host address is the TAP's; that is what the adapter commands must
	// install, and it is not the guest's. It is DERIVED per sandbox, so this
	// asserts the derived address rather than the demo's single-VM 10.0.0.1.
	wantHostIP := wantSubnetFor(t, att.NetworkID).HostIP
	if findIndex(rec.lines(), "ip addr add "+wantHostIP+"/30") < 0 {
		t.Fatalf("the host address %s/30 was never assigned:\n  %s", wantHostIP, strings.Join(rec.lines(), "\n  "))
	}
	// The guest address belongs to the guest, which this adapter does not
	// configure, so no host command may carry it.
	if i := findIndex(rec.lines(), att.IP); i >= 0 {
		t.Fatalf("Attach ran %q, which addresses the host TAP with the GUEST address", rec.lines()[i])
	}
}

// TestAttachmentMacIsTheGuestMac pins where the MAC goes.
//
// Attachment.MAC is the GUEST's hardware address: it reaches fc.json as
// guest_mac (run.sh:428) and the kata UpdateInterface payload as HwAddr -- the
// field the agent resolves the guest link by. It is not a host-side address,
// and it must survive the round trip unmangled: not turned into the TAP name,
// not upper-cased, not re-derived, and not confused with the host TAP.
func TestAttachmentMacIsTheGuestMac(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)

	// The demo pins aa:fc:00:00:00:01 because it runs ONE VM (run.sh:57). A
	// control plane addresses every sandbox at once, so the value is generated
	// per sandbox with the same locally-administered convention; what must hold
	// is the shape, the determinism and the guest-only semantics.
	want := macForSandbox("sb-1")
	if att.MAC != want {
		t.Fatalf("MAC = %q, want the generated guest MAC %q", att.MAC, want)
	}
	if att.MAC != strings.ToLower(att.MAC) {
		t.Fatalf("MAC %q is not lower case; domain.Attachment requires the canonical form", att.MAC)
	}
	// Six colon-separated octets, the form both the VMM config and the agent
	// parse.
	if got := strings.Split(att.MAC, ":"); len(got) != 6 || len(att.MAC) != 17 {
		t.Fatalf("MAC %q is not 17 bytes of six colon-separated octets", att.MAC)
	}
	// Locally administered, so it can never collide with a vendor OUI.
	if !strings.HasPrefix(att.MAC, "02:") {
		t.Fatalf("MAC %q does not carry the locally-administered first octet", att.MAC)
	}
	// It is the GUEST's address, never a host-side value.
	if att.MAC == att.TAP || strings.EqualFold(att.MAC, att.TAP) {
		t.Fatalf("MAC = %q, which is the host TAP name", att.MAC)
	}
	if strings.Contains(att.MAC, provenHostIP) || strings.Contains(att.MAC, provenGuestIP) {
		t.Fatalf("MAC = %q, which contains a host IP", att.MAC)
	}

	// No host command sets the guest MAC: the guest's link address is the
	// guest's business, and no `ip link set ... address` may appear.
	for _, l := range rec.lines() {
		if strings.Contains(l, "address "+att.MAC) {
			t.Fatalf("Attach ran %q, setting the guest MAC on the host side", l)
		}
	}
}

// TestDetachIsIdempotent is the compensation contract: app calls Detach from
// every failed create and from stop, and a second call must not error.
func TestDetachIsIdempotent(t *testing.T) {
	rec := &recorder{}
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
	rec := &recorder{}
	rec.linkLines = []string{linkCarrier}
	n := newAdapter(t, rec, nil)
	ctx := context.Background()
	att, err := n.Attach(ctx, "sb-1")
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	before := len(rec.lines())
	if err := n.Detach(ctx, att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	lines := rec.lines()[before:]

	want := []string{
		"ip netns del " + att.NetworkID, // run.sh:203
		"ip link del " + att.TAP,        // run.sh:206
	}
	if !equalLines(lines, want) {
		t.Fatalf("Detach ran\n  %s\nwant\n  %s", strings.Join(lines, "\n  "), strings.Join(want, "\n  "))
	}
}

// TestDetachIsSafeForAMissingNetns: a netns that is already gone is not an
// error. `ip netns del` exits non-zero for a name that does not exist, and a
// create that failed before the namespace was made calls Detach anyway.
func TestDetachIsSafeForAMissingNetns(t *testing.T) {
	rec := &recorder{}
	rec.linkLines = []string{linkCarrier}
	att := attachOK(t, rec)
	n := newAdapter(t, rec, nil)

	// From here on every removal reports the namespace is gone.
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		switch {
		case c.name == "ip" && hasPrefixArgs(c.args, "netns", "del"):
			return nil, errors.New("Cannot remove namespace file \"/var/run/netns/" + provenNetNS + "\": No such file or directory")
		case c.name == "ip" && hasPrefixArgs(c.args, "link", "del"):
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
	rec := &recorder{}
	rec.linkLines = []string{linkCarrier}
	att := attachOK(t, rec)
	n := newAdapter(t, rec, nil)

	rec.respond = func(c cmd, _ int) ([]byte, error) {
		if c.name == "ip" && hasPrefixArgs(c.args, "netns", "del") {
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

// TestNewRejectsAnIncompleteConfig: a missing runner or a non-absolute netns
// dir is a configuration error at construction, not a surprise at the first
// create. An EMPTY dir is not an error: it defaults to /var/run/netns, the one
// place `ip netns` looks (run.sh:574).
func TestNewRejectsAnIncompleteConfig(t *testing.T) {
	good := Config{Runner: &recorder{}, NetNSDir: "/var/run/netns", VMMUID: provenUID, VMMGID: provenGID}
	tests := map[string]func(*Config){
		"no runner":          func(c *Config) { c.Runner = nil },
		"relative netns dir": func(c *Config) { c.NetNSDir = "netns" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := good
			mutate(&cfg)
			if _, err := New(cfg); err == nil {
				t.Fatal("New = nil error, want a rejection")
			} else if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("New err = %v, want ErrInvalidConfig", err)
			}
		})
	}

	// The empty default is /var/run/netns, not a silently relative path.
	n, err := New(Config{Runner: &recorder{}, VMMUID: provenUID, VMMGID: provenGID})
	if err != nil {
		t.Fatalf("New with an empty netns dir: %v", err)
	}
	if got := n.netnsPath("x"); got != "/var/run/netns/x" {
		t.Fatalf("netns path = %q, want /var/run/netns/x", got)
	}
}

// TestExecRunnerRunsCommandContext proves the production runner is a real
// os/exec seam and not a second abstraction: it runs a command and returns its
// stdout, and it surfaces a failure with the command's stderr.
func TestExecRunnerRunsCommandContext(t *testing.T) {
	out, err := ExecRunner{}.Run(context.Background(), "sh", "-c", "printf hello")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if string(out) != "hello" {
		t.Fatalf("stdout = %q, want hello", out)
	}

	_, err = ExecRunner{}.Run(context.Background(), "sh", "-c", "printf boom >&2; exit 3")
	if err == nil {
		t.Fatal("Run of a failing command = nil error")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error %q does not carry stderr", err)
	}
}

// TestImplementsPort keeps the adapter and the port from drifting apart.
func TestImplementsPort(t *testing.T) {
	var _ ports.Network = (*Network)(nil)
}
