package tests

import (
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The proven values, copied field by field from demo/jailer-net/run.sh and
// written as literals here so the adapter cannot be made to pass by changing
// both sides together.
//
//	run.sh  NETNS=jn-demo
//	run.sh  TAP=tap0
//	run.sh  GUEST_MAC=aa:fc:00:00:00:01
//	run.sh  HOST_IP=10.0.0.1
//	run.sh  GUEST_IP=10.0.0.2
//	run.sh  RUN_UID=1000
//	run.sh  RUN_GID=1000

// Attach builds the netns, the tap, the owner, the address, the default route and the one rule the demo installs, in the demo's order.

// TestAttachCreatesTheNetnsThenTheTap pins the ordering of the whole sequence.
//
// The order is the demo's, and it matters: the TAP is created INSIDE the
// netns, so the netns must exist first, and nothing may address a device that
// does not exist yet.
//
//	netns add        run.sh  ip netns add "$NETNS"
//	tuntap add       run.sh  ip netns exec "$NETNS" ip tuntap add "$TAP" mode tap user "$RUN_UID"
//	addr add         run.sh  ip netns exec "$NETNS" ip addr add "$HOST_IP/30" dev "$TAP"
//	link set up      run.sh  ip netns exec "$NETNS" ip link set "$TAP" up
//	loopback up      run.sh  ip netns exec "$NETNS" ip link set lo up
func TestAttachCreatesTheNetnsThenTheTap(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t, rec)
	lines := rec.Lines()
	ns, tap := att.NetworkID(), att.TAP()

	// The demo's five setup commands, with the per-sandbox names substituted
	// for the demo's single-VM literals. Everything else is verbatim: the
	// binary, the subcommands, the argument positions, the /30 and the flags.
	//
	// The TAP address is the DERIVED one, not the demo's 10.0.0.1: every
	// sandbox has its own /30 (see subnetFor), and a hard-coded 10.0.0.1 here
	// would only pass while the derivation was still the shared constant the
	// per-sandbox fix exists to remove.
	tapAddr := wantSubnetFor(t, ns).HostIP + "/" + strconv.Itoa(naming.PrefixLen)
	want := []string{
		"ip netns add " + ns, // run.sh: ip netns add
		"ip netns exec " + ns + " ip tuntap add " + tap + " mode tap user " + strconv.FormatUint(uint64(provenUID), 10), // run.sh: ip tuntap add
		"ip netns exec " + ns + " ip addr add " + tapAddr + " dev " + tap,                                               // run.sh: ip addr add
		"ip netns exec " + ns + " ip link set " + tap + " up",                                                           // run.sh: ip link set <tap> up
		"ip netns exec " + ns + " ip link set lo up",                                                                    // run.sh: ip link set lo up
	}
	if got := lines[:len(want)]; !equalLines(got, want) {
		t.Fatalf("Attach ran\n  %s\nwant the demo's order (run.sh's netns/TAP step)\n  %s",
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
// The jailer drops the VMM to VMMUID before exec (run.sh's jailer launch), and
// TUNSETIFF needs CAP_NET_ADMIN which that uid does not have. The kernel
// grants the attach only when the TAP's owner uid matches the caller's euid,
// so a root-created TAP with no owner leaves Firecracker unable to open the
// device: it dies with EPERM or the guest boots with no NIC, and either looks
// like a guest fault.
//
//	run.sh  ip netns exec "$NETNS" ip tuntap add "$TAP" mode tap user "$RUN_UID"
func TestAttachSetsTapOwnerToTheVmmUid(t *testing.T) {
	rec := &testkit.Runner{}
	attachOK(t, rec)

	i := findIndex(rec.Lines(), "ip tuntap add")
	if i < 0 {
		t.Fatalf("no TAP creation command was run at all:\n  %s", strings.Join(rec.Lines(), "\n  "))
	}
	c := rec.Calls()[i]

	// The owner appears as `user <uid>`: that is the argument iproute2 turns
	// into TUNSETOWNER.
	if !hasArgPair(c.Args, "user", "1000") {
		t.Fatalf("TAP creation %q does not set `user 1000`; the VMM would get EPERM attaching to it", c.Line())
	}
	if !hasArgPair(c.Args, "mode", "tap") {
		t.Fatalf("TAP creation %q does not set `mode tap` (run.sh's `ip tuntap add`)", c.Line())
	}
	// The demo's RUN_GID equals RUN_UID, so no separate gid argument is
	// proven. TUNSETOWNER takes a uid; the group half is `group <gid>` in
	// iproute2 and the demo does not pass it, so asserting it would be
	// inventing a flag.
	if hasArgPair(c.Args, "group", "1000") {
		t.Fatalf("TAP creation %q passes a group the demo does not (run.sh's `ip tuntap add`)", c.Line())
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
// (run.sh's /30 note). The adapter's Attach takes no prefix: it is a constant of
// the proven configuration, and the one place a prefix can enter is
// validatePrefix. A non-/30 is an error, not a silent acceptance, because a
// wrong prefix produces a TAP that comes up and carries nothing.
//
// The domain also validates the prefix it is handed (sandbox.Attachment), so
// this is the second of two gates. It exists because Attach is what builds the
// `ip addr add <host>/<prefix>` command, and a prefix that never reaches the
// domain would otherwise never be checked at all.
func TestAttachRejectsANonThirtyPrefix(t *testing.T) {
	if err := network.ValidatePrefix(provenPrefix); err != nil {
		t.Fatalf("validatePrefix(30) = %v, want nil", err)
	}
	for _, prefix := range []int{-1, 0, 16, 24, 29, 31, 32} {
		err := network.ValidatePrefix(prefix)
		if err == nil {
			t.Fatalf("validatePrefix(%d) = nil, want a rejection", prefix)
		}
		if !errors.Is(err, network.ErrInvalidConfig) {
			t.Fatalf("validatePrefix(%d) = %v, want ErrInvalidConfig", prefix, err)
		}
	}
}

// TestAttachInstallsNoRulesTheDemoDoesNotInstall replaces the brief's
// "the NAT rules the demo installs" test, because the demo installs NONE.
//
// demo/jailer-net/run.sh's netns/TAP step is the entire network setup -- netns, TAP,
// address, link up, loopback up -- and no iptables, nft, sysctl or
// forwarding command appears anywhere in it. That is not an omission: a /30
// puts the host at .1 and the guest at .2 on the same segment, so guest->host
// and host->guest need no forwarding, and the demo only ever checks those two
// directions (STEP5/STEP6 in run.sh). The guest has no egress, and the
// demo does not claim it does.
//
// Pinning the absence is what stops a later "improvement" from adding
// forwarding to a proven configuration and calling the demo its authority.
func TestAttachInstallsNoRulesTheDemoDoesNotInstall(t *testing.T) {
	rec := &testkit.Runner{}
	attachOK(t, rec)

	forbidden := []string{"iptables", "ip6tables", "nft", "sysctl", "ebtables", "tc "}
	for _, l := range rec.Lines() {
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
	if got := len(rec.Lines()); got != want {
		t.Fatalf("Attach ran %d commands, want the demo's %d:\n  %s", got, want, strings.Join(rec.Lines(), "\n  "))
	}
}

// TestAttachFailsWithTheCommandStderr is the diagnosability requirement: a
// failure names the command that failed and carries its stderr, so a netns
// failure and a carrier failure are distinguishable at the call site.
func TestAttachFailsWithTheCommandStderr(t *testing.T) {
	rec := &testkit.Runner{}
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && len(c.Args) == 3 && c.Args[0] == "netns" && c.Args[1] == "add" {
			return []byte(""), errors.New("RTNETLINK answers: Operation not permitted")
		}
		return nil, errNoOpinion
	}
	n := newAdapter(t, rec, nil)

	_, err := n.Attach(context.Background(), "sb-1")
	if err == nil {
		t.Fatal("Attach with a failing netns creation = nil error")
	}
	if !errors.Is(err, network.ErrNetNSCreate) {
		t.Fatalf("err = %v, want ErrNetNSCreate", err)
	}

	// The command is named, in the shape CmdError prints: name and args. The
	// netns is the attachment's NetworkID, so it is what the caller will see
	// again in Detach; the demo's own spelling of the same command is in
	// run.sh's `ip netns add`.
	wantCmd := "ip netns add netns-sb-1"
	if !strings.Contains(err.Error(), wantCmd) {
		t.Fatalf("error %q does not name the command %q", err, wantCmd)
	}
	// And the stderr is carried, not summarised.
	if !strings.Contains(err.Error(), "Operation not permitted") {
		t.Fatalf("error %q does not carry the command's stderr", err)
	}
	// The two failures must not be the same error value.
	if errors.Is(err, network.ErrCarrierTimeout) {
		t.Fatal("a netns failure reports as a carrier failure")
	}
}

// TestAttachNamesTheNetNSAndTap pins the attachment the caller receives: the
// namespace identity the jailer resolves as <NetNSDir>/<NetworkID>
// (run.sh's `--netns` argument), the TAP name the VMM config binds (run.sh's fc.json `host_dev_name`), and the host
// address/prefix the TAP actually serves (run.sh's `HOST_IP` and `ip addr add`).
func TestAttachNamesTheNetNSAndTap(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t, rec)

	if att.NetworkID() != "netns-sb-1" {
		t.Errorf("NetworkID = %q, want netns-sb-1", att.NetworkID())
	}
	if att.TAP() != "tap-sb-1" {
		t.Errorf("TAP = %q, want tap-sb-1", att.TAP())
	}
	// A TAP name is at most 15 bytes: IFNAMSIZ is 16 including the NUL, and
	// the demo keeps its own name short for exactly this reason (run.sh's TAP/IFNAMSIZ note).
	if len(att.TAP()) > 15 {
		t.Errorf("TAP %q is %d bytes; IFNAMSIZ allows 15 (run.sh's TAP/IFNAMSIZ note)", att.TAP(), len(att.TAP()))
	}
	if att.PrefixLen() != provenPrefix {
		t.Errorf("PrefixLen = %d, want %d", att.PrefixLen(), provenPrefix)
	}

	// The host address is the TAP's; that is what the adapter commands must
	// install, and it is not the guest's. It is DERIVED per sandbox, so this
	// asserts the derived address rather than the demo's single-VM 10.0.0.1.
	wantHostIP := wantSubnetFor(t, att.NetworkID()).HostIP
	if findIndex(rec.Lines(), "ip addr add "+wantHostIP+"/30") < 0 {
		t.Fatalf("the host address %s/30 was never assigned:\n  %s", wantHostIP, strings.Join(rec.Lines(), "\n  "))
	}
	// The guest address belongs to the guest, which this adapter does not
	// configure, so no host command may carry it.
	if i := findIndex(rec.Lines(), att.IP()); i >= 0 {
		t.Fatalf("Attach ran %q, which addresses the host TAP with the GUEST address", rec.Lines()[i])
	}
}

// TestAttachmentMacIsTheGuestMac pins where the MAC goes.
//
// Attachment.MAC is the GUEST's hardware address: it reaches fc.json as
// guest_mac (run.sh's fc.json `guest_mac`) and the kata UpdateInterface payload as HwAddr -- the
// field the agent resolves the guest link by. It is not a host-side address,
// and it must survive the round trip unmangled: not turned into the TAP name,
// not upper-cased, not re-derived, and not confused with the host TAP.
func TestAttachmentMacIsTheGuestMac(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t, rec)

	// The demo pins aa:fc:00:00:00:01 because it runs ONE VM (run.sh's `GUEST_MAC`). A
	// control plane addresses every sandbox at once, so the value is generated
	// per sandbox with the same locally-administered convention; what must hold
	// is the shape, the determinism and the guest-only semantics.
	want := naming.MACForSandbox("sb-1")
	if att.MAC() != want {
		t.Fatalf("MAC = %q, want the generated guest MAC %q", att.MAC(), want)
	}
	if att.MAC() != strings.ToLower(att.MAC()) {
		t.Fatalf("MAC %q is not lower case; sandbox.Attachment requires the canonical form", att.MAC())
	}
	// Six colon-separated octets, the form both the VMM config and the agent
	// parse.
	if got := strings.Split(att.MAC(), ":"); len(got) != 6 || len(att.MAC()) != 17 {
		t.Fatalf("MAC %q is not 17 bytes of six colon-separated octets", att.MAC())
	}
	// Locally administered, so it can never collide with a vendor OUI.
	if !strings.HasPrefix(att.MAC(), "02:") {
		t.Fatalf("MAC %q does not carry the locally-administered first octet", att.MAC())
	}
	// It is the GUEST's address, never a host-side value.
	if att.MAC() == att.TAP() || strings.EqualFold(att.MAC(), att.TAP()) {
		t.Fatalf("MAC = %q, which is the host TAP name", att.MAC())
	}
	if strings.Contains(att.MAC(), provenHostIP) || strings.Contains(att.MAC(), provenGuestIP) {
		t.Fatalf("MAC = %q, which contains a host IP", att.MAC())
	}

	// No host command sets the guest MAC: the guest's link address is the
	// guest's business, and no `ip link set ... address` may appear.
	for _, l := range rec.Lines() {
		if strings.Contains(l, "address "+att.MAC()) {
			t.Fatalf("Attach ran %q, setting the guest MAC on the host side", l)
		}
	}
}

// TestAttachDoesNotDeleteANetnsItDidNotCreate is Part 2 of the same defect, at
// the point of use.
//
// Before this rule, Attach's failure path ran `n.cleanup`, which unconditionally
// ran `ip netns del <name>`. When `ip netns add` itself fails EEXIST, the
// namespace it collided with is BY DEFINITION not this call's, and it may be
// live: cleanup then deletes a running sandbox's namespace — the exact bug
// FitName's doc comment records as previously fixed (naming/naming.go:35-53).
//
// The error must stay ErrNetNSCreate and must SAY that the name already exists;
// masking it as "the create failed" leaves the operator with no way to know the
// namespace was not ours.
//
// Mutation that reddens it: removing the created-by-us tracking (calling cleanup
// unconditionally on the add failure). `ip netns del netns-sb-1` then appears.
func TestAttachDoesNotDeleteANetnsItDidNotCreate(t *testing.T) {
	rec := &testkit.Runner{}
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "add") {
			return nil, &network.CmdError{
				Cmd:    append([]string{c.Name}, c.Args...),
				Code:   1,
				Stderr: "Cannot create namespace file \"/var/run/netns/netns-sb-1\": File exists",
				Err:    errors.New("exit status 1"),
			}
		}
		return nil, errNoOpinion
	}
	n := newAdapter(t, rec, nil)

	_, err := n.Attach(context.Background(), "sb-1")
	if err == nil {
		t.Fatal("Attach with an EEXIST netns creation = nil error")
	}
	if !errors.Is(err, network.ErrNetNSCreate) {
		t.Fatalf("err = %v, want ErrNetNSCreate (the wrap must not be dropped)", err)
	}
	// Plainly, not masked: the operator has to understand the namespace is not
	// this daemon's to remove.
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error %q does not say the namespace already exists; an EEXIST here means "+
			"another owner (possibly a live one) holds the name", err)
	}
	if del := delCommands(rec); len(del) != 0 {
		t.Fatalf("Attach ran %v after its own `ip netns add` failed; a namespace it did not "+
			"create may be live", del)
	}
	// And nothing else was attempted either: there is no namespace to work in.
	for _, l := range rec.Lines() {
		if strings.HasPrefix(l, "ip netns exec ") {
			t.Fatalf("Attach ran %q after the netns creation failed", l)
		}
	}
}

// TestAttachStillDeletesANetnsItDidCreate is the other half of the same rule: when
// `ip netns add` DID succeed and a later step fails, the namespace is this call's
// own litter and must be removed, or every failed create leaks one — and the next
// create for that id collides with it.
//
// Mutation that reddens it: clearing the created flag after the add step succeeds
// (i.e. never cleaning up). No `ip netns del` appears and the leak is silent.
func TestAttachStillDeletesANetnsItDidCreate(t *testing.T) {
	rec := &testkit.Runner{}
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "exec") && findArg(c.Args, "tuntap") >= 0 {
			return nil, errors.New("RTNETLINK answers: Operation not permitted")
		}
		return nil, errNoOpinion
	}
	n := newAdapter(t, rec, nil)

	_, err := n.Attach(context.Background(), "sb-1")
	if err == nil {
		t.Fatal("Attach with a failing TAP creation = nil error")
	}
	if !errors.Is(err, network.ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig for a non-netns step", err)
	}
	del := delCommands(rec)
	if len(del) != 1 || del[0] != "ip netns del netns-sb-1" {
		t.Fatalf("ip netns del commands = %v, want [ip netns del netns-sb-1]: the namespace this "+
			"Attach created must not leak", del)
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
	rec := &testkit.Runner{}
	rec.LinkLines = []string{linkCarrier}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Cancel the caller's context the moment the namespace exists, and refuse the
	// TAP creation so Attach fails and must clean the namespace up on a context
	// the caller has already cancelled.
	rec.OnRun = func(c testkit.Cmd, _ int) {
		if hasArgs(c, "netns", "add") {
			cancel()
		}
	}
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if hasArgs(c, "tuntap", "add") {
			return nil, errors.New("operation not permitted")
		}
		return nil, errNoOpinion
	}

	probe := &ctxProbeRunner{Runner: rec}
	n := newAdapter(t, probe, nil)

	if _, err := n.Attach(ctx, "sb-1"); err == nil {
		t.Fatal("Attach with a refused TAP creation = nil error, want a failure")
	}

	// The cleanup, not the creation steps, is what must survive cancellation:
	// those run on the caller's context by design (a cancelled create should
	// fail fast). What must not happen is the netns delete inheriting that
	// cancellation.
	if !containsLine(rec.Lines(), "ip netns del ") {
		t.Fatalf("the failed Attach did not remove the netns it created; commands: %v", rec.Lines())
	}
	live, _ := probe.counts()
	if live == 0 {
		t.Fatal("no command ran with a live context after a cancelled-ctx Attach failure: " +
			"the cleanup inherited the caller's cancellation")
	}
}

func hasArgs(c testkit.Cmd, want ...string) bool {
	for _, w := range want {
		found := false
		for _, a := range c.Args {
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
