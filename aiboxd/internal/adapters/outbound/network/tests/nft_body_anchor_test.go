package tests

import (
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/network/testkit"
)

// This file pins the ANCHOR of the nft rule-body match, in ONE place, for both
// halves that use it: the teardown's handle lookup and the presence check that
// makes an add idempotent.
//
// WHY IT MATTERS. A wanted body is a short run of fields (`ip saddr <subnet>
// accept`). A listed rule is a longer one, and nft may print extra tokens around
// it. If the match were "the wanted run appears ANYWHERE in the listed body", a
// neighbour rule whose body merely CONTAINS this sandbox's run would match — and
// the consequences are the two ways a firewall rule can be wrong:
//
//	teardown  deletes the NEIGHBOUR's handle, and this sandbox's rule survives.
//	          One tenant's teardown removes another tenant's rule: a cross-tenant
//	          firewall leak.
//	presence  says "already installed" because of the neighbour, so the add is
//	          skipped and this sandbox ends up with NO rule at all.
//
// So a listed rule matches only when its body BEGINS with the wanted sequence,
// at field 0. Extra trailing fields stay acceptable, because that is how nft
// prints a rule it has more to say about.
//
// The mutation that makes each test red is the unanchored scan in fieldsContain:
//
//	for start := 0; start+len(want) <= len(fields); start++ {
//
// which finds the neighbour at offset 2 and reports a match.

// neighbourBody is a rule that CONTAINS sb-1's wanted run at a non-zero offset
// and starts with two other fields. nft prints a counter before the match when a
// rule was created with one, and `nft -a` keeps it in the body.
func neighbourBody(want string) string { return "counter packets 0 bytes 0 " + want }

// TestNftTeardownDeletesTheRuleThatStartsWithTheWantedBody pins the TEARDOWN
// half: the handle named for deletion belongs to the rule whose body STARTS with
// the wanted fields, never to a neighbour that only contains them.
func TestNftTeardownDeletesTheRuleThatStartsWithTheWantedBody(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	const wantHandle, neighbourHandle = 4, 7
	f.rules = []nftRule{
		{handle: wantHandle, body: want},
		{handle: neighbourHandle, body: neighbourBody(want)},
	}

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}

	found, survives := 0, -1
	for i, r := range f.rules {
		if r.handle == wantHandle {
			found++
		}
		if r.handle == neighbourHandle {
			survives = i
		}
	}
	if found != 0 {
		t.Errorf("teardown left the rule whose body STARTS with the wanted fields (handle %d); "+
			"listed rules after teardown: %v", wantHandle, nftBodies(f.rules))
	}
	if survives < 0 {
		t.Errorf("teardown deleted the NEIGHBOUR rule (handle %d), whose body only CONTAINS "+
			"%q at an offset; that is a cross-tenant firewall leak: one sandbox's teardown "+
			"removed another rule it does not own", neighbourHandle, want)
	}
	wantDelete := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(wantHandle)
	if findIndex(rec.Lines(), wantDelete) < 0 {
		t.Errorf("teardown never emitted %q; the delete must name the handle of the rule that "+
			"starts with the wanted body, not a field-offset match's handle", wantDelete)
	}
}

// TestNftPresenceCheckIsNotSpoofedByANeighbour pins the OTHER half, because an
// unanchored presence check is just as dangerous in the opposite direction: a
// neighbour rule would answer "already installed", AddMasquerade would skip the
// insert, and the sandbox would have no NAT rule at all.
func TestNftPresenceCheckIsNotSpoofedByANeighbour(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	f.rules = []nftRule{{handle: 7, body: neighbourBody(want)}}
	before := len(rec.Lines())

	if _, err := egress.Egress(ctx(), att); err != nil {
		t.Fatalf("Egress: %v", err)
	}

	if i := findIndex(rec.Lines()[before:], "nft add rule ip aiboxd postrouting "+want); i < 0 {
		t.Errorf("AddMasquerade skipped the insert because a NEIGHBOUR rule contains %q at an "+
			"offset; the sandbox is then left with no NAT rule. Emitted:\n  %s", want,
			strings.Join(rec.Lines()[before:], "\n  "))
	}
	installed := false
	for _, r := range f.rules {
		if strings.HasPrefix(r.body, want) {
			installed = true
		}
	}
	if !installed {
		t.Errorf("after Egress the postrouting chain holds no rule STARTING with %q (%v); the "+
			"presence check treated the neighbour as the installed rule", want, nftBodies(f.rules))
	}
}

// TestNftMatchToleratesTrailingFields pins the other edge of the anchor: a
// listed body with EXTRA fields AFTER the wanted run still matches, because nft
// prints them for a rule it has more to say about (a rewritten counter, a
// comment). Anchoring must not become "equal", or a real rule would never be
// found and every teardown would report the converged end state while the rule
// survives.
func TestNftMatchToleratesTrailingFields(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	f.rules = []nftRule{{handle: 5, body: want + " comment \"sb-1\""}}

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	if len(f.rules) != 0 {
		t.Errorf("teardown left a rule whose body STARTS with the wanted fields and carries a "+
			"trailing comment (%v); trailing fields past the wanted run must still match",
			nftBodies(f.rules))
	}
}

// TestNftDeleteOfAnUnreadableHandleIsStillAnError keeps the existing contract
// visible next to the anchor: once a prefix match has been found, a listing with
// no parseable handle is an error rather than a silent "nothing to do".
func TestNftDeleteOfAnUnreadableHandleIsStillAnError(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"

	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if strings.HasPrefix(strings.Join(c.Args, " "), "-a list chain ip aiboxd postrouting") {
			return []byte("table ip aiboxd {\n\tchain postrouting {\n\t\t" + want + "\n\t}\n}\n"), nil
		}
		return inner(c, n)
	}

	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) == 0 {
		t.Fatal("teardown reported success for a matching body listed without a `# handle N`; " +
			"there is no command that could remove what the listing did not identify")
	}
	if !strings.Contains(errs[0].Error(), "handle") {
		t.Errorf("error %v does not name the missing handle", errs[0])
	}
}
