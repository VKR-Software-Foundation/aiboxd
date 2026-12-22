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

// TestNftTeardownParsesAHandleAfterAQuotedHash pins the ORDER of the two
// transformations a listed line gets: nft's `# handle N` comment is found on the
// line with its string arguments UNQUOTED.
//
// A rule argument may itself contain a `#`, because a quoted string in a rule
// body is free text: an operator's `comment "sb-1 # handle 12"` is a legal rule,
// and nft prints it as
//
//	ip saddr ... masquerade comment "sb-1 # handle 12" # handle 4
//
// With the comment searched for on the RAW line, the first `#` is the one INSIDE
// the quotes. The body is cut at `comment`, the text handed to the handle parser
// is `sb-1 ` rather than `handle 4`, and the handle comes back empty — so a
// VALID listing makes the teardown declare the handle unreadable and abort with
// the rule still live.
//
// MUTATION: splitting on the first `#` before the quotes are stripped — that is,
// restoring `if i := strings.IndexByte(line, '#'); i >= 0` ahead of the unquote —
// red, because the handle of the rule that starts with the wanted body vanishes
// and the matching rule survives.
func TestNftTeardownParsesAHandleAfterAQuotedHash(t *testing.T) {
	rec := &testkit.Runner{}
	// The listing is spelled directly rather than through the modelled chain:
	// the point is the SHAPE of one printed line, and the fixture's own body
	// renderer would have to reproduce it.
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	const wantHandle = 4
	// The comment carries what looks like a handle, so a quote-blind split does
	// not merely miss the real one — it would take the quoted digits instead.
	listSays(rec, want+` comment "sb-1 # handle 12" # handle `+strconv.Itoa(wantHandle))

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule reported an error for a listing that names the handle: %v; the "+
			"`#` inside a quoted rule argument is not the start of the handle comment", errs)
	}
	wantDelete := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(wantHandle)
	if findIndex(rec.Lines(), wantDelete) < 0 {
		t.Errorf("teardown never emitted %q; a `#` inside a quoted comment must not be mistaken "+
			"for the handle comment. Emitted:\n  %s", wantDelete, strings.Join(rec.Lines(), "\n  "))
	}
}

// TestNftEscapedQuoteInACommentDeletesTheRealHandle pins that a backslash-escaped
// quote inside a rule argument does not desynchronise the quote scan.
//
// nft prints a comment argument with its own quoting, so an argument that contains
// an escaped quote —
//
//	comment "a \" b" # handle 4
//
// — carries THREE quote characters. HISTORY: the scan originally treated every
// quote character as opening or closing a region and gave a backslash no meaning.
// That left the region open across `\"`, so no `#` was ever recorded and the
// handle came back empty: the teardown reported the matching rule unreadable
// instead of naming it (fail-safe, but a rule that can never be removed).
//
// The invariant now enforced: the escaped quote does not close the region, so the
// scan reaches the listing's own `# handle 4` and the teardown deletes exactly
// that handle — a completed removal, no error.
//
// MUTATION: reverting the escape handling (dropping the `\` skip so the escaped
// quote closes the region) — red, because the scan then finds no handle, the
// teardown errors, and the delete of handle 4 never appears.
func TestNftEscapedQuoteInACommentDeletesTheRealHandle(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	const realHandle = 4
	listSays(rec, want+` comment "a \" b" # handle `+strconv.Itoa(realHandle))
	before := len(rec.Lines())

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	after := rec.Lines()[before:]

	// The escaped quote must not close the region before the listing's own
	// comment, so the handle the listing names is read and the delete names it.
	wantDelete := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(realHandle)
	if findIndex(after, wantDelete) < 0 {
		t.Errorf("teardown never emitted %q; the escaped quote must not desynchronise the scan, "+
			"so the listing's own `# handle %d` has to be read. Emitted:\n  %s",
			wantDelete, realHandle, strings.Join(after, "\n  "))
	}
	if len(errs) != 0 {
		t.Errorf("teardown errors = %v, want none: the listing names a handle the scan must "+
			"read, so the removal completes. Emitted:\n  %s", errs, strings.Join(after, "\n  "))
	}
}

// TestNftDecoyHandleInsideAnEscapedQuoteIsNotDeleted pins that a `# handle N`
// living inside a rule argument's quoted text never becomes the handle.
//
// The fixture is a rule argument whose quoted text itself contains
//
//	# handle 12
//
// and the rule's real comment follows it:
//
//	comment "x \" # handle 12" # handle 4
//
// HISTORY: before the scan honoured backslashes this line was a live defect. The
// escaped quote closed the region early, the `#` of `# handle 12` was read as an
// UNQUOTED `#`, `parseNftHandleComment` returned `12`, and the body cut before it
// still began with the wanted fields — so the teardown emitted `nft delete rule
// ... handle 12`, deleting whatever rule nft had numbered 12, chosen by a rule
// argument's own text.
//
// The invariant now enforced: the backslash escapes the next character inside the
// quoted region, so the region spans the decoy, the only `#` outside it is the
// listing's own, and the teardown deletes handle 4 — never 12.
//
// MUTATION: reverting the escape handling (dropping the `\` skip) — red, because
// the scan again lands on the decoy and the delete names 12.
func TestNftDecoyHandleInsideAnEscapedQuoteIsNotDeleted(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	const decoy, realHandle = 12, 4
	listSays(rec, want+` comment "x \" # handle `+strconv.Itoa(decoy)+`" # handle `+strconv.Itoa(realHandle))
	before := len(rec.Lines())

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	after := rec.Lines()[before:]

	decoyDelete := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(decoy)
	if findIndex(after, decoyDelete) >= 0 {
		t.Errorf("teardown emitted %q; that number lives in the rule's quoted comment text, not "+
			"in the listing's own comment, so it names whatever rule nft numbered %d — a "+
			"cross-rule delete chosen by a rule argument. Emitted:\n  %s",
			decoyDelete, decoy, strings.Join(after, "\n  "))
	}
	wantDelete := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(realHandle)
	if findIndex(after, wantDelete) < 0 {
		t.Errorf("teardown never emitted %q; the backslash escapes the quote, so the argument's "+
			"`# handle %d` stays inside the quoted region and the listing's own comment names "+
			"handle %d, which is what must be deleted. Emitted:\n  %s",
			wantDelete, decoy, realHandle, strings.Join(after, "\n  "))
	}
}

// TestNftHandleCommentTakesTheFirstNumber pins that the handle is the FIRST
// number of a `handle N` comment and never a later one.
//
// parseNftHandleComment reads words[1] and ignores everything after it, so a
// comment that names a second number — `handle 4 handle 9`, whether an nft build
// joined two rules' comments or appended one — resolves to 4. The alternative a
// future change might reach for is "the last number in the comment", which would
// silently delete a neighbouring rule's handle.
//
// Asserting through the teardown rather than the parser is deliberate: the
// parser is unexported, and what must be true is which handle the DELETE names.
//
// MUTATION: returning the last numeric word of the comment (`for i := len(words)
// - 1; ...`) — red, because the delete then names handle 9 and the assertion on
// handle 4 fails.
func TestNftHandleCommentTakesTheFirstNumber(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	want := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	const first, second = 4, 9
	listSays(rec, want+" # handle "+strconv.Itoa(first)+" handle "+strconv.Itoa(second))
	before := len(rec.Lines())

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule failed on a comment that begins `handle %d`: %v", first, errs)
	}
	after := rec.Lines()[before:]
	wantDelete := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(first)
	if findIndex(after, wantDelete) < 0 {
		t.Errorf("teardown did not emit %q; the first number of a `handle N` comment is the "+
			"handle. Emitted:\n  %s", wantDelete, strings.Join(after, "\n  "))
	}
	wrong := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(second)
	for _, line := range after {
		if line == wrong {
			t.Errorf("teardown deleted %d, the SECOND number in a `handle %d handle %d` comment; "+
				"a later number names a different rule. Emitted:\n  %s",
				second, first, second, strings.Join(after, "\n  "))
		}
	}
}

// TestNftHandleCommentToleratesTrailingContent pins how much of a handle comment
// must be understood, in both directions.
//
// nft 1.1.6 prints one rule per line, so `handle 12` is the whole comment today.
// Anything printed AFTER the digits — an nft that joined a batch onto one line, a
// build that annotates the handle — must not make a handle the listing plainly
// names unreadable: a rule whose handle cannot be read is a hard failure for the
// teardown, so rejecting the line turns every removal into one.
//
// The leniency stops at the two things that are NOT a handle: a builder's banner
// (`# Warning: ...`) and a first word other than `handle`. Those still yield "".
//
// The listed line is handed to the teardown through the runner, which is the only
// seam the slice's tests may use: the production parser is what must read the
// handle, so asserting on it here is asserting on the delete that follows.
//
// MUTATION: restoring `len(words) != 2` — red on the trailing-content case,
// because the teardown then reports the matching rule unreadable and the delete
// never happens. MUTATION: accepting any first word or a non-digit second word —
// red on the banner and non-digit cases, because an operator's `# sb-1` description
// becomes a handle and the delete names it.
func TestNftHandleCommentToleratesTrailingContent(t *testing.T) {
	// suffix is everything after the rule's `masquerade`, which is where a
	// listing carries its handle comment.
	for _, tc := range []struct {
		name   string
		suffix string
		want   string
	}{
		{"handle", " # handle 12", "12"},
		{"trailing content after the digits", " # handle 12 counter packets 0", "12"},
		{"builder banner", " # Warning: listing may be stale", ""},
		{"description comment", " # sb-1 egress", ""},
		{"non-digit handle", " # handle twelve", ""},
		{"no comment", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &testkit.Runner{}
			testkit.UplinkTo(rec)
			egress := egressSliceAdapter(rec, nftBackendOnly)

			att := egressAttachOK(t)
			s := wantSubnetFor(t, att.NetworkID())
			listed := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname \"" + provenUplink +
				"\" masquerade" + tc.suffix
			listSays(rec, listed)

			var errs []error
			egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
			if tc.want == "" {
				if len(errs) == 0 {
					t.Fatalf("teardown accepted the line %q; a comment that is not `# handle N` "+
						"must be reported as an unreadable handle, not acted on", listed)
				}
				if findIndex(rec.Lines(), "nft delete rule ip aiboxd postrouting handle") >= 0 {
					t.Errorf("teardown deleted a rule named by the non-handle comment in %q", listed)
				}
				return
			}
			if len(errs) != 0 {
				t.Fatalf("teardown of the line %q failed: %v; a handle the listing names, with "+
					"anything printed after the digits, must still be read", listed, errs)
			}
			wantDelete := "nft delete rule ip aiboxd postrouting handle " + tc.want
			if findIndex(rec.Lines(), wantDelete) < 0 {
				t.Errorf("teardown did not emit %q for the line %q", wantDelete, listed)
			}
		})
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
