package tests

import (
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unsafe"
)

// Regression tests for the nft/iptables firewall findings, the minor teardown
// and testkit fixes, and the hand-rolled integer formatting copies.

func nftChainPriority(args []string) (int, bool) {
	for i, a := range args {
		if a != "priority" || i+1 >= len(args) {
			continue
		}
		if n, err := strconv.Atoi(args[i+1]); err == nil {
			return n, true
		}
		if args[i+1] == "filter" && i+3 < len(args) && args[i+2] == "-" {
			if n, err := strconv.Atoi(args[i+3]); err == nil {
				return -n, true
			}
		}
	}
	return 0, false
}

// TestNftChainHasRuleMatchesQuotedListing pins that chainHasRule compares the
// rule body token-wise, tolerating the quotes `nft list chain` prints around
// string arguments such as the output interface.
//
// With a real quoted listing, a substring comparison against the unquoted body
// never matches, so every repeated Egress appends another copy of the rule.
func TestNftChainHasRuleMatchesQuotedListing(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	egressAdapter := egressSliceAdapter(rec, nftBackendOnly)
	att := egressAttachOK(t)

	if _, err := egressAdapter.Egress(ctx(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	if _, err := egressAdapter.Egress(ctx(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}
	if len(f.rules) != 1 {
		t.Errorf("nft postrouting chain holds %d masquerade rules after two Egress calls (%v), want 1; "+
			"the quoted listing did not match the unquoted rule body", len(f.rules), nftBodies(f.rules))
	}
	if len(f.forward) != 2 {
		t.Errorf("nft forward chain holds %d accept rules after two Egress calls (%v), want 2; "+
			"the quoted listing did not match the unquoted rule body", len(f.forward), nftBodies(f.forward))
	}
}

// TestNftForwardChainDeclaresNegativePriority orders this chain against the
// OTHER base chains on the same hook.
//
// WHAT THIS PROVES, AND WHAT IT DOES NOT. nft(8) leaves the relative order of
// equal-priority base chains undefined, so declaring an explicit negative
// priority removes that half of the ambiguity: this chain is evaluated before any
// host firewall or container engine chain at the default filter priority (0).
//
// It does NOT make the accept win. An `accept` verdict terminates the chain it
// appears in and evaluation continues in the next base chain at the hook, so a
// later chain's policy or drop still discards the packet. That is why the daemon's
// DEFAULT backend is iptables when both frontends exist (firewall.Detect): its
// `-I FORWARD 1` inserts into the single chain the DROP lives in. This test pins
// the ordering declaration only — it makes no claim about packet outcome.
//
// MUTATION: drop the `priority -10` declaration (or make it non-negative) → red,
// because the chain then competes at priority 0 with an undefined order.
func TestNftForwardChainDeclaresNegativePriority(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	if _, err := egressSliceAdapter(rec, nftBackendOnly).Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	for _, c := range rec.Calls() {
		if c.Name != "nft" || !hasPrefixArgs(c.Args, "add", "chain", "ip", "aiboxd", "forward") {
			continue
		}
		p, ok := nftChainPriority(c.Args)
		if !ok {
			t.Fatalf("nft forward chain declaration %q carries no explicit priority, so its order "+
				"relative to another base chain at the hook is undefined (nft(8))", c.Line())
		}
		if p >= 0 {
			t.Errorf("nft forward chain priority = %d, want an explicit negative value so the order "+
				"against a priority-0 base chain at the same hook is defined rather than undefined", p)
		}
		return
	}
	t.Fatalf("Egress emitted no `nft add chain ip aiboxd forward`; emitted:\n  %s",
		strings.Join(rec.Lines(), "\n  "))
}

// TestNftDetachPropagatesListError pins that a real nft list failure is reported
// rather than read as "the rule is absent".
func TestNftDetachPropagatesListError(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "nft" && hasPrefixArgs(c.Args, "-a", "list", "chain", "ip", "aiboxd", "postrouting") {
			return nil, errors.New("nft: Permission denied")
		}
		return inner(c, n)
	}
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	before := len(rec.Lines())

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) == 0 {
		t.Fatal("DetachRule swallowed a real nft list error; the caller cannot tell a converged " +
			"delete from a firewall that could not be inspected")
	}
	joined := ""
	for _, e := range errs {
		joined += " " + e.Error()
	}
	if !strings.Contains(joined, "Permission denied") {
		t.Errorf("DetachRule errors = %v, want the nft list failure propagated", errs)
	}
	if findIndex(rec.Lines()[before:], "delete rule ip aiboxd postrouting") >= 0 {
		t.Errorf("DetachRule emitted a delete after the chain listing failed:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
}

// TestNftDelForwardAcceptPropagatesListError pins the same distinction for the
// forward chain.
func TestNftDelForwardAcceptPropagatesListError(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name != "nft" {
			return inner(c, n)
		}
		joined := strings.Join(c.Args, " ")
		switch {
		case strings.HasPrefix(joined, "-a list chain ip aiboxd postrouting"):
			return nftChainListing("postrouting", nil), nil
		case strings.HasPrefix(joined, "-a list chain ip aiboxd forward"):
			return nil, errors.New("nft: Permission denied")
		}
		return inner(c, n)
	}
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) == 0 {
		t.Fatal("DetachRule swallowed a real nft list error from the forward chain")
	}
	joined := ""
	for _, e := range errs {
		joined += " " + e.Error()
	}
	if !strings.Contains(joined, "Permission denied") {
		t.Errorf("DetachRule errors = %v, want the forward chain list failure propagated", errs)
	}
}

// TestNftDetachToleratesMissingChain pins that a missing chain is the converged
// end state and produces neither an error nor a delete command.
func TestNftDetachToleratesMissingChain(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "nft" && hasPrefixArgs(c.Args, "-a", "list", "chain", "ip", "aiboxd") {
			return nil, errors.New("nft: Could not process rule: No such file or directory")
		}
		return inner(c, n)
	}
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	before := len(rec.Lines())

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule on a missing nft chain: %v", errs)
	}
	if findIndex(rec.Lines()[before:], "delete rule ip aiboxd") >= 0 {
		t.Errorf("DetachRule emitted a delete against a chain that does not exist:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
}

// TestNftDelForwardAcceptConverges pins that teardown removes every copy of
// both forward accept rules, not one per direction.
//
// Each copy has its OWN handle, so removing every copy takes one handle delete
// per rule, read back from the `-a` listing between deletes.
func TestNftDelForwardAcceptConverges(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	subnet := guestNetworkOf(t, s.GuestIP)
	src := "ip saddr " + subnet + " accept"
	dst := "ip daddr " + subnet + " accept"
	f.forward = []nftRule{
		{handle: 2, body: src}, {handle: 3, body: src},
		{handle: 5, body: dst}, {handle: 6, body: dst},
	}
	before := len(rec.Lines())

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	if len(f.forward) != 0 {
		t.Errorf("%d nft forward accept rule(s) survived teardown (%v), want 0",
			len(f.forward), nftBodies(f.forward))
	}
	after := rec.Lines()[before:]
	for _, handle := range []string{"2", "3", "5", "6"} {
		if findIndex(after, "nft delete rule ip aiboxd forward handle "+handle) < 0 {
			t.Errorf("teardown never emitted `nft delete rule ip aiboxd forward handle %s`:\n  %s",
				handle, strings.Join(after, "\n  "))
		}
	}
	assertNoBodyMatchDelete(t, after)
}

// TestNftDelForwardAcceptIsBounded pins that a forward chain whose listing never
// stops reporting the rule cannot spin the stop.
//
// The listing keeps a handle for the rule, and every delete of that handle
// succeeds without changing anything — a frontend that lies. The loop must stop
// at its bound and report, not hang the sandbox stop.
func TestNftDelForwardAcceptIsBounded(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	inner := rec.Respond
	subnet := wantedGuestNetwork(t, "sb-1")
	deletes := 0
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name != "nft" {
			return inner(c, n)
		}
		joined := strings.Join(c.Args, " ")
		switch {
		case strings.HasPrefix(joined, "-a list chain ip aiboxd postrouting"):
			return nftChainListing("postrouting", nil), nil
		case strings.HasPrefix(joined, "-a list chain ip aiboxd forward"):
			return textChainListing("forward", []string{"ip saddr " + subnet + " accept"}), nil
		case strings.HasPrefix(joined, "delete rule ip aiboxd forward handle"):
			deletes++
			return nil, nil
		}
		return inner(c, n)
	}
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	before := len(rec.Lines())

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) == 0 {
		t.Error("DetachRule reported success on an nft forward chain that never stops listing the rule")
	}
	if deletes == 0 {
		t.Error("DetachRule emitted no nft forward delete at all")
	}
	if deletes > 2*masqueradeDeleteCapForTest {
		t.Errorf("DetachRule emitted %d nft forward deletes, more than the per-direction bound %d times two",
			deletes, masqueradeDeleteCapForTest)
	}
	assertNoBodyMatchDelete(t, rec.Lines()[before:])
}

// TestNftTeardownFailsWhenTheListingCarriesNoHandle pins the third option the
// convergence loop must take when the matching body is there but no handle can
// be read: a real error.
//
// Without it the loop has a body it must remove and no command that can remove
// it, and the bounded loop would burn every iteration before reporting a generic
// "still present" — hiding the actual cause (an `nft -a` listing that does not
// print handles, so the tool version does not answer the way teardown expects).
func TestNftTeardownFailsWhenTheListingCarriesNoHandle(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	inner := rec.Respond
	subnet := wantedGuestNetwork(t, "sb-1")
	deletes := 0
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name != "nft" {
			return inner(c, n)
		}
		joined := strings.Join(c.Args, " ")
		switch {
		// A chain listing with the rule but WITHOUT the `# handle N` comment.
		case strings.HasPrefix(joined, "-a list chain ip aiboxd postrouting"):
			return []byte("table ip aiboxd {\n\tchain postrouting {\n\t\t" +
				"ip saddr " + subnet + " oifname " + provenUplink + " masquerade\n\t}\n}\n"), nil
		case strings.HasPrefix(joined, "-a list chain ip aiboxd forward"):
			return nftChainListing("forward", nil), nil
		case strings.HasPrefix(joined, "delete rule ip aiboxd "):
			deletes++
			return nil, nil
		}
		return inner(c, n)
	}
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) == 0 {
		t.Fatal("DetachRule reported success on a listing that carries the rule but no handle; " +
			"the rule is still there")
	}
	joined := ""
	for _, e := range errs {
		joined += " " + e.Error()
	}
	if !strings.Contains(strings.ToLower(joined), "handle") {
		t.Errorf("DetachRule errors = %v, want a message naming the missing handle; the operator "+
			"has to be able to tell this from a firewall that refused the delete", errs)
	}
	if deletes != 0 {
		t.Errorf("DetachRule emitted %d delete(s) with no handle to delete; nft rejects the "+
			"body form", deletes)
	}
}

// TestNftTeardownReadsTheHandleOfTheMatchingRule pins that the handle chosen is
// the one printed BESIDE the matching body, not the first handle in the chain.
//
// A host carries other rules in the chain (another sandbox's masquerade rule is
// the common case). Deleting the first handle in the listing would remove a
// neighbour's rule and leave this sandbox's in place.
func TestNftTeardownReadsTheHandleOfTheMatchingRule(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	neighbour := "ip saddr 10.99.0.8/30 oifname " + provenUplink + " masquerade"
	f.rules = []nftRule{
		{handle: 3, body: neighbour},
		{handle: 9, body: "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"},
		{handle: 11, body: neighbour},
	}
	before := len(rec.Lines())

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	after := rec.Lines()[before:]
	if findIndex(after, "nft delete rule ip aiboxd postrouting handle 9") < 0 {
		t.Errorf("teardown did not delete handle 9, the handle of the sandbox's own rule:\n  %s",
			strings.Join(after, "\n  "))
	}
	for _, kept := range []int{3, 11} {
		if findIndex(after, "nft delete rule ip aiboxd postrouting handle "+strconv.Itoa(kept)) >= 0 {
			t.Errorf("teardown deleted handle %d, which belongs to a neighbouring subnet's rule:\n  %s",
				kept, strings.Join(after, "\n  "))
		}
	}
}

// TestNftEgressUnwindsPartialForwardAcceptOnInsertFailure pins that a failed
// nft forward accept insert reverses the direction that was already inserted.
//
// The unwind goes through the same handle-keyed delete teardown uses, so it
// reads the handle back from the `-a` listing after the insert.
func TestNftEgressUnwindsPartialForwardAcceptOnInsertFailure(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	inner := rec.Respond
	next := 0
	var forward []nftRule
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name != "nft" {
			return inner(c, n)
		}
		joined := strings.Join(c.Args, " ")
		switch {
		case strings.HasPrefix(joined, "-a list chain ip aiboxd forward"):
			return nftChainListing("forward", forward), nil
		case strings.HasPrefix(joined, "-a list chain ip aiboxd postrouting"):
			return nftChainListing("postrouting", nil), nil
		case strings.HasPrefix(joined, "add rule ip aiboxd forward "):
			body := strings.TrimPrefix(joined, "add rule ip aiboxd forward ")
			if strings.HasPrefix(body, "ip daddr ") {
				return nil, errors.New("nft: Permission denied")
			}
			next++
			forward = append(forward, nftRule{handle: next, body: body})
			return nil, nil
		case strings.HasPrefix(joined, "delete rule ip aiboxd forward "):
			d, derr := parseNftDelete(c)
			if derr != nil {
				return nil, derr
			}
			forward, derr = removeHandle(forward, d)
			return nil, derr
		}
		return inner(c, n)
	}
	att := egressAttachOK(t)
	before := len(rec.Lines())
	if _, err := egressSliceAdapter(rec, nftBackendOnly).Egress(ctx(), att); err == nil {
		t.Fatal("Egress succeeded although the reply FORWARD ACCEPT insert failed")
	}
	if len(forward) != 0 {
		t.Errorf("failed Egress left %d nft forward accept rule(s) in place (%v), want 0",
			len(forward), nftBodies(forward))
	}
	after := rec.Lines()[before:]
	if findIndex(after, "nft delete rule ip aiboxd forward handle 1") < 0 {
		t.Errorf("failed Egress did not delete the outbound nft forward accept by its handle:\n  %s",
			strings.Join(after, "\n  "))
	}
	assertNoBodyMatchDelete(t, after)
}

// TestDelForwardAcceptConverges pins that iptables teardown removes every copy
// of both FORWARD accept rules, bounded like the masquerade delete.
func TestDelForwardAcceptConverges(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	subnet := wantedGuestNetwork(t, "sb-1")
	counts := map[string]int{"-s " + subnet: 2, "-d " + subnet: 2}
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if c.Name != "iptables" {
			return nil, errNoOpinion
		}
		if strings.Contains(strings.Join(c.Args, " "), "POSTROUTING") {
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		}
		key := forwardSpecKey(c.Args)
		switch {
		case hasPrefixArgs(c.Args, "-w", "-D", "FORWARD"):
			if counts[key] > 0 {
				counts[key]--
				return nil, nil
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		case hasPrefixArgs(c.Args, "-w", "-C", "FORWARD"):
			if counts[key] > 0 {
				return nil, nil
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		}
		return nil, errNoOpinion
	}
	s := wantSubnetFor(t, att.NetworkID())

	var errs []error
	egressSliceAdapter(rec, iptablesBackend).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	for key, n := range counts {
		if n != 0 {
			t.Errorf("%d copy/copies of FORWARD ACCEPT %q survived teardown", n, key)
		}
	}
}

// TestDelForwardAcceptIsBounded pins that an iptables FORWARD chain whose
// presence probe never stops reporting the rule fails after a bounded number of
// deletes instead of hanging the stop.
func TestDelForwardAcceptIsBounded(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	deletes := 0
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if c.Name != "iptables" {
			return nil, errNoOpinion
		}
		if strings.Contains(strings.Join(c.Args, " "), "POSTROUTING") {
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		}
		switch {
		case hasPrefixArgs(c.Args, "-w", "-D", "FORWARD"):
			deletes++
			return nil, nil
		case hasPrefixArgs(c.Args, "-w", "-C", "FORWARD"):
			return nil, nil
		}
		return nil, errNoOpinion
	}
	s := wantSubnetFor(t, att.NetworkID())

	var errs []error
	egressSliceAdapter(rec, iptablesBackend).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) == 0 {
		t.Error("DetachRule reported success on an iptables FORWARD chain that never confirms the delete")
	}
	if deletes == 0 {
		t.Error("DetachRule emitted no FORWARD delete at all")
	}
	if deletes > 2*masqueradeDeleteCapForTest {
		t.Errorf("DetachRule emitted %d FORWARD deletes, more than the per-direction bound %d times two",
			deletes, masqueradeDeleteCapForTest)
	}
}

// TestPortsRunRejectsEmptyArgv pins the argv guard: an undo or firewall call
// with an empty argv must return an error rather than panic on argv[0].
func TestPortsRunRejectsEmptyArgv(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ports.Run panicked on an empty argv: %v", r)
		}
	}()
	if _, err := ports.Run(&testkit.Runner{}, ctx(), nil); err == nil {
		t.Fatal("ports.Run with an empty argv = nil error, want a rejection")
	}
}

// TestDetachFallbackNetnsNameDoesNotDoublePrefixTAP pins the fallback used when
// an attachment carries a TAP but no NetworkID: the TAP already has its own
// `tap-` prefix, so deriving the namespace from it must not produce
// `netns-tap-<id>`.
func TestDetachFallbackNetnsNameDoesNotDoublePrefixTAP(t *testing.T) {
	att := egressAttachOK(t)
	// model.Attachment has no constructor for a TAP-without-NetworkID value;
	// write the two private fields in this test-only copy to exercise the
	// fallback branch.
	v := reflect.ValueOf(&att).Elem()
	for name, value := range map[string]string{"networkID": "", "tap": "tap-sb-1"} {
		f := v.FieldByName(name)
		reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().SetString(value)
	}
	rec := &testkit.Runner{}
	n := newAdapter(t, rec, nil)
	if err := n.Detach(ctx(), att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	lines := rec.Lines()
	if findIndex(lines, "ip netns del netns-sb-1") < 0 {
		t.Errorf("Detach fallback namespace did not use the TAP's id with a single `netns-` prefix; emitted:\n  %s",
			strings.Join(lines, "\n  "))
	}
	if findIndex(lines, "netns-tap-sb-1") >= 0 {
		t.Errorf("Detach double-prefixed the TAP name into a namespace name:\n  %s",
			strings.Join(lines, "\n  "))
	}
}

// TestTestkitIsLinkShowHandlesShortArgv pins that IsLinkShow does not slice
// past the end of a short `ip netns exec` argv.
func TestTestkitIsLinkShowHandlesShortArgv(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("IsLinkShow panicked on a short argv: %v", r)
		}
	}()
	for _, args := range [][]string{
		nil,
		{"netns"},
		{"netns", "exec"},
		{"netns", "exec", "ns"},
	} {
		if testkit.IsLinkShow(testkit.Cmd{Name: "ip", Args: args}) {
			t.Errorf("IsLinkShow(%q) = true, want false", args)
		}
	}
	full := []string{"netns", "exec", "ns", "ip", "-o", "link", "show", "dev", "tap0"}
	if !testkit.IsLinkShow(testkit.Cmd{Name: "ip", Args: full}) {
		t.Errorf("IsLinkShow(%q) = false, want true", full)
	}
}

// TestTestkitPresenceProbeRequiresRuleArguments pins the corrected bounds check
// in PresenceProbe: a `-C` on a chain followed by rule arguments is a probe; a
// bare chain name with no rule arguments is not.
func TestTestkitPresenceProbeRequiresRuleArguments(t *testing.T) {
	nat := testkit.Cmd{Name: "iptables", Args: []string{"-w", "-t", "nat", "-C", "POSTROUTING", "-s", "10.0.0.0/30", "-o", "eth0", "-j", "MASQUERADE"}}
	fwd := testkit.Cmd{Name: "iptables", Args: []string{"-w", "-C", "FORWARD", "-s", "10.0.0.0/30", "-j", "ACCEPT"}}
	bare := testkit.Cmd{Name: "iptables", Args: []string{"-w", "-C", "FORWARD"}}
	if !testkit.PresenceProbe(nat) {
		t.Errorf("PresenceProbe(%q) = false, want true", nat.Line())
	}
	if !testkit.PresenceProbe(fwd) {
		t.Errorf("PresenceProbe(%q) = false, want true", fwd.Line())
	}
	if testkit.PresenceProbe(bare) {
		t.Errorf("PresenceProbe(%q) = true for a bare chain with no rule arguments", bare.Line())
	}
}

// TestNoHandRolledItoaInProduction pins that the three duplicate integer
// formatting helpers are gone in favour of strconv.
func TestNoHandRolledItoaInProduction(t *testing.T) {
	for _, dir := range []string{"..", "../egress", "../naming"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatalf("read %s/%s: %v", dir, e.Name(), err)
			}
			src := string(data)
			for _, banned := range []string{"func itoa(", "func uitoa("} {
				if strings.Contains(src, banned) {
					t.Errorf("%s/%s still defines %s; use strconv instead", dir, e.Name(), banned)
				}
			}
		}
	}
}

// TestNetworkPackageDocReflectsCurrentBehavior pins the package comment against
// the stale "no NAT rules" claim and the duplicated package comment.
func TestNetworkPackageDocReflectsCurrentBehavior(t *testing.T) {
	data, err := os.ReadFile("../network.go")
	if err != nil {
		t.Fatalf("read network.go: %v", err)
	}
	src := string(data)
	if got := strings.Count(src, "// Package network"); got != 1 {
		t.Errorf("network.go contains %d `// Package network` comments, want 1", got)
	}
	for _, stale := range []string{
		"THE DEMO INSTALLS NO NAT RULES",
		"This package therefore adds none",
	} {
		if strings.Contains(src, stale) {
			t.Errorf("network.go still carries the stale claim %q", stale)
		}
	}
	for _, want := range []string{"MASQUERADE", "FORWARD", "Carrier", "LOWER_UP"} {
		if !strings.Contains(src, want) {
			t.Errorf("network.go package doc does not describe %q; the doc must cover the egress NAT/FORWARD rules and the post-boot Carrier poll", want)
		}
	}
}

// TestAttachDoesNotCallValidatePrefixOnConstant pins that Attach no longer
// validates a compile-time constant prefix on every call.
func TestAttachDoesNotCallValidatePrefixOnConstant(t *testing.T) {
	data, err := os.ReadFile("../attach.go")
	if err != nil {
		t.Fatalf("read attach.go: %v", err)
	}
	if strings.Contains(string(data), "ValidatePrefix(prefixLen)") {
		t.Error("attach.go still calls ValidatePrefix(prefixLen) on the compile-time constant prefix")
	}
}
