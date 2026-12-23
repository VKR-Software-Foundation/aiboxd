package tests

import (
	"aiboxd/internal/adapters/outbound/network/egress"
	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"context"
	"errors"
	"strings"
	"testing"
)

// A delete's "already gone" message is a HYPOTHESIS, not a proof.
//
// IsRuleGone classifies an error message by its words, and words carry no rule:
// nft 1.x has no body-match delete, so a HANDLE is a rule's only identifier, and
// every way a delete of handle N can fail with an ENOENT-flavoured message —
// a concurrent teardown, a reconcile sweep, a handle renumbered between the
// listing and the delete — reads exactly like "N was already absent". The wanted
// rule can still be in the table under a different handle while the loop returns
// nil, and `stop` then exits 0 and reports the sandbox stopped with its
// masquerade rule still installed.
//
// The rule these tests pin: a gone classification is CONFIRMED by re-reading
// state before it is accepted. Confirmed absent converges; still present retries
// within the bounded loop; a confirmation that itself fails is reported.

// nftGoneMessage is the message nft prints for a handle delete that removed
// nothing. It is worded like the real one so IsRuleGone classifies it as gone —
// which is exactly why it cannot be trusted on its own.
const nftGoneMessage = "nft: Could not process rule: No such file or directory"

// iptablesGoneMessage is what iptables prints for a `-D` of a rule that is not
// in the chain: `-D` reports "Bad rule" by design and has no handle to re-check,
// so the presence probe is its confirmation.
const iptablesGoneMessage = "iptables: Bad rule (does a matching rule exist in that chain?)"

// nftHandles models the `# handle N` counter: nft allocates one handle per rule
// in the TABLE, so the handles are not consecutive once anything is deleted, and
// a listing taken later can name a rule under a number the earlier listing never
// used. That renumbering is what makes a handle a snapshot of the chain rather
// than its identity.
type nftHandles struct{ next int }

func (h *nftHandles) take() int {
	h.next++
	return h.next
}

// nftDeleteAnswers counts handle deletes and answers the ones the test wants to
// fail, which is how a delete that removed nothing is injected without a kernel.
type nftDeleteAnswers struct {
	// gone answers the delete of this handle with the not-found message and
	// removes nothing; 0 answers every delete normally.
	gone int
	// err answers EVERY handle delete with this error and removes nothing.
	err error
	deletes
}

// answer returns the injected failure for d, or nil to let the model decide.
func (a *nftDeleteAnswers) answer(handle int) error {
	if a.err != nil {
		return a.err
	}
	if handle == a.gone {
		return errors.New(nftGoneMessage)
	}
	return nil
}

// deletes counts the handle deletes emitted through a fixture.
type deletes struct{ n int }

// nftDeleteModels teaches rec to run `nft delete rule ip aiboxd <chain> handle
// N` against the rule slice the caller owns, chaining onto whatever rec already
// answers, and records how many deletes were emitted.
//
// It sits INSIDE nftBackend, on the handle-delete path only: the listing, the
// insert and the refusals nftBackend models stay its business.
func nftDeleteModels(rec *testkit.Runner, rules *[]nftRule) *nftDeleteAnswers {
	m := &nftDeleteAnswers{}
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name != "nft" || !strings.HasPrefix(strings.Join(c.Args, " "), "delete rule ip aiboxd ") {
			return inner(c, n)
		}
		d, err := parseNftDelete(c)
		if err != nil {
			return nil, err
		}
		m.n++
		if ierr := m.answer(d.handle); ierr != nil {
			return nil, ierr
		}
		*rules, err = removeHandle(*rules, d)
		return nil, err
	}
	return m
}

// masqueradeBody is the nft rule body teardown looks for, derived from the
// sandbox's own subnet so the fixture cannot agree with a literal the code also
// wrote.
func masqueradeBody(t *testing.T) string {
	t.Helper()
	return "ip saddr " + wantedGuestNetworkForAttachment(t) + " oifname " + provenUplink + " masquerade"
}

// wantedGuestNetworkForAttachment is the GUEST network the egress path names for
// the fixture attachment.
//
// SubnetFor + guestNetworkOf and NOT wantedGuestNetwork: the latter applies
// NetnsName to its argument, and the attachment's NetworkID already IS the
// namespace name, so it derives a subnet the teardown never names.
func wantedGuestNetworkForAttachment(t *testing.T) string {
	t.Helper()
	return guestNetworkOf(t, wantSubnetFor(t, egressAttachOK(t).NetworkID()).GuestIP)
}

// detachNftMasquerade runs the teardown the way the stop does — through the
// egress slice's DetachRule — and returns the errors it accumulated.
func detachNftMasquerade(t *testing.T, rec *testkit.Runner) []error {
	t.Helper()
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(),
		attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	return errs
}

// TestNftTeardownConfirmsAHandleThatVanished pins case 1: a handle delete that
// reports the rule gone while the wanted BODY is still listed — under a new
// handle — must not end the teardown.
//
// The listing first names the wanted body at handle 7. The delete of handle 7
// fails with nft's not-found message, and the re-list prints the same body at
// handle 9, the way a handle renumbered by a concurrent teardown or a reconcile
// sweep looks. The message matched, so the OLD loop returned nil with the rule
// still in the table; the fixed loop re-reads the chain, finds the body, and
// deletes handle 9.
//
// Mutation that reddens this: accepting IsRuleGone's classification at the delete
// step as proof of convergence (`if IsRuleGone(err) { return nil }`) — green on
// every other test in the suite, because they all model a delete that succeeds.
func TestNftTeardownConfirmsAHandleThatVanished(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	body := masqueradeBody(t)
	f.rules = []nftRule{{handle: 7, body: body}}
	vanished := nftDeleteModels(rec, &f.rules)
	vanished.gone = 7
	// The renumbering the delete did not cause: the next listing names a
	// different handle for the same body.
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "nft" && strings.HasPrefix(strings.Join(c.Args, " "), "-a list chain ip aiboxd postrouting") &&
			len(f.rules) == 1 && f.rules[0].handle == 7 && vanished.n > 0 {
			f.rules[0].handle = 9
		}
		return inner(c, n)
	}

	errs := detachNftMasquerade(t, rec)
	if len(errs) != 0 {
		t.Fatalf("teardown: %v, want nil: the delete of handle 7 reported the rule gone and the "+
			"re-list showed it at handle 9, where deleting handle 9 converges", errs)
	}
	if len(f.rules) != 0 {
		t.Fatalf("%d masquerade rule(s) survived a teardown that returned nil (%v); the "+
			"not-found message of one handle delete was accepted as proof the RULE was gone",
			len(f.rules), nftBodies(f.rules))
	}
	deleted := rec.Lines()
	if findIndex(deleted, "nft delete rule ip aiboxd postrouting handle 7") < 0 {
		t.Errorf("teardown never tried handle 7:\n  %s", strings.Join(deleted, "\n  "))
	}
	if findIndex(deleted, "nft delete rule ip aiboxd postrouting handle 9") < 0 {
		t.Errorf("teardown did not delete handle 9, the handle the wanted body was re-listed "+
			"under:\n  %s", strings.Join(deleted, "\n  "))
	}
}

// TestNftTeardownConvergesOnAGenuineGone pins case 2: the happy path still costs
// exactly one delete and returns nil.
//
// The listing names the body once, the delete of its handle succeeds, and the
// re-list shows nothing.
//
// Mutation that reddens this: a confirmation that treats the SUCCESS of a delete
// as suspicious, or that re-lists and re-probes until the bound — the second
// delete would then be emitted against a rule already removed.
func TestNftTeardownConvergesOnAGenuineGone(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	f.rules = []nftRule{{handle: 7, body: masqueradeBody(t)}}
	deleted := nftDeleteModels(rec, &f.rules)

	errs := detachNftMasquerade(t, rec)
	if len(errs) != 0 {
		t.Fatalf("teardown: %v, want nil", errs)
	}
	if len(f.rules) != 0 {
		t.Errorf("%d masquerade rule(s) survived (%v)", len(f.rules), nftBodies(f.rules))
	}
	if deleted.n != 1 {
		t.Errorf("teardown emitted %d handle delete(s), want exactly 1: a single copy needs a "+
			"single delete, and a confirmation that costs another one is wrong", deleted.n)
	}
}

// TestNftTeardownConfirmingAGoneBodyIsBounded pins case 3: a delete that keeps
// reporting the rule gone while the wanted body keeps being listed is still
// bounded, and hitting the bound is an ERROR.
//
// Every delete of the listed handle answers nft's not-found message and removes
// nothing, so the body is present on every listing.
//
// Mutation that reddens this: confirming by "did the delete fail with a gone
// message" instead of by re-reading the chain — nil after one iteration; or
// retrying without the bound — the stop hangs instead of failing.
func TestNftTeardownConfirmingAGoneBodyIsBounded(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	f.rules = []nftRule{{handle: 7, body: masqueradeBody(t)}}
	deleted := nftDeleteModels(rec, &f.rules)
	deleted.err = errors.New(nftGoneMessage)

	errs := detachNftMasquerade(t, rec)
	if len(errs) == 0 {
		t.Fatal("teardown returned nil while the wanted masquerade body was listed on every " +
			"listing; a delete that reports the rule gone is not proof it went")
	}
	if deleted.n > masqueradeDeleteCapForTest {
		t.Errorf("teardown emitted %d deletes, more than the bound %d", deleted.n, masqueradeDeleteCapForTest)
	}
	if deleted.n != masqueradeDeleteCapForTest {
		t.Errorf("teardown emitted %d deletes, want the full bound %d: a still-present "+
			"confirmation must retry, not shorten the loop", deleted.n, masqueradeDeleteCapForTest)
	}
	if joined := errText(errs); !strings.Contains(joined, "still present") {
		t.Errorf("teardown errors = %q, want the still-present report; the operator must be able "+
			"to tell a stuck teardown from a converged one", joined)
	}
}

// TestNftTeardownToleratesAMissingChainAfterAGone pins case 4: a missing chain is
// the converged end state and produces neither an error nor a delete.
//
// It calls the TOOL rather than Egress.DetachRule on purpose, and states the
// tool's own tolerance at its own boundary. That tolerance is no longer masked
// by the caller: DetachRule surfaces whatever DelMasquerade returns, unchanged
// (TestDetachRuleReportsAGoneClassifiedErrorFromTheTool), so a gone-classified
// error that ESCAPED the tool would reach the stop as a failure.
//
// Mutation that reddens this: dropping the gone classification at the list step
// ("be strict about confirmations") — the chain-missing message is then reported
// as a teardown failure for a sandbox that has nothing left to remove.
func TestNftTeardownToleratesAMissingChainAfterAGone(t *testing.T) {
	rec := &testkit.Runner{}
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "nft" && hasPrefixArgs(c.Args, "-a", "list", "chain", "ip", "aiboxd") {
			return nil, errors.New(nftGoneMessage)
		}
		if inner != nil {
			return inner(c, n)
		}
		return nil, errNoOpinion
	}

	run := func(c context.Context, argv []string) ([]byte, error) {
		return rec.Run(c, argv[0], argv[1:]...)
	}
	subnet := wantedGuestNetworkForAttachment(t)
	if err := firewall.NFT().DelMasquerade(ctx(), run, subnet, provenUplink); err != nil {
		t.Fatalf("DelMasquerade on a chain that does not exist = %v, want nil: the rule is gone "+
			"with its chain, which is the end state being asked for", err)
	}
	if n := len(rec.Calls()); n != 1 {
		t.Errorf("DelMasquerade emitted %d command(s), want exactly the one listing:\n  %s",
			n, strings.Join(rec.Lines(), "\n  "))
	}
}

// forwardAcceptBodies is the two FORWARD matches teardown removes, derived from
// the sandbox's own subnet.
//
// SubnetFor + guestNetworkOf and NOT wantedGuestNetwork: the latter applies
// NetnsName to its argument, and the attachment's NetworkID already IS the
// namespace name, so it would derive a different subnet than the teardown names.
func forwardAcceptBodies(t *testing.T) (src, dst string) {
	t.Helper()
	subnet := guestNetworkOf(t, wantSubnetFor(t, egressAttachOK(t).NetworkID()).GuestIP)
	return "ip saddr " + subnet + " accept", "ip daddr " + subnet + " accept"
}

// detachNftForward runs the forward teardown through the egress slice and
// returns the errors it accumulated.
func detachNftForward(t *testing.T, rec *testkit.Runner) []error {
	t.Helper()
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	var errs []error
	egressSliceAdapter(rec, nftBackendOnly).DetachRule(ctx(),
		attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	return errs
}

// TestNftForwardTeardownConfirmsAHandleThatVanished is case 1 on the forward
// chain: deleting handle 7 reports the rule gone, the re-list shows the SAME
// body at handle 9, and the loop must delete handle 9 rather than return nil.
//
// Mutation that reddens this: accepting the gone classification at the delete
// step (`if IsRuleGone(err) { return nil }`) — one FORWARD ACCEPT for the
// sandbox's subnet is left in the chain and reported as a clean stop.
func TestNftForwardTeardownConfirmsAHandleThatVanished(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	src, dst := forwardAcceptBodies(t)
	f.forward = []nftRule{{handle: 7, body: src}, {handle: 3, body: dst}}
	vanished := nftDeleteModels(rec, &f.forward)
	vanished.gone = 7
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "nft" && strings.HasPrefix(strings.Join(c.Args, " "), "-a list chain ip aiboxd forward") &&
			vanished.n > 0 {
			for i := range f.forward {
				if f.forward[i].handle == 7 {
					f.forward[i].handle = 9
				}
			}
		}
		return inner(c, n)
	}

	errs := detachNftForward(t, rec)
	if len(errs) != 0 {
		t.Fatalf("teardown: %v, want nil: the vanished handle 7 is listed again as handle 9, "+
			"which the loop must delete", errs)
	}
	if len(f.forward) != 0 {
		t.Fatalf("%d forward accept rule(s) survived a teardown that returned nil (%v)",
			len(f.forward), nftBodies(f.forward))
	}
	after := rec.Lines()
	if findIndex(after, "nft delete rule ip aiboxd forward handle 9") < 0 {
		t.Errorf("teardown never deleted handle 9, the handle the wanted body was re-listed "+
			"under:\n  %s", strings.Join(after, "\n  "))
	}
}

// TestNftForwardTeardownConfirmingAGoneBodyIsBounded is case 3 on the forward
// chain: a delete that always reports the rule gone while the body stays listed
// must exhaust the bound and report, not return nil.
//
// Mutation that reddens this: trusting the gone message at the delete step — nil
// on the first iteration with both ACCEPTs still installed; or a confirmation
// that retries without the bound — the stop hangs.
func TestNftForwardTeardownConfirmingAGoneBodyIsBounded(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	src, dst := forwardAcceptBodies(t)
	f.forward = []nftRule{{handle: 7, body: src}, {handle: 3, body: dst}}
	deleted := nftDeleteModels(rec, &f.forward)
	deleted.err = errors.New(nftGoneMessage)

	errs := detachNftForward(t, rec)
	if len(errs) == 0 {
		t.Fatal("teardown returned nil while both forward accept bodies were listed on every " +
			"listing; a delete reporting the rule gone is not proof it went")
	}
	if joined := errText(errs); !strings.Contains(joined, "still present") {
		t.Errorf("teardown errors = %q, want the still-present report", joined)
	}
	if deleted.n > masqueradeDeleteCapForTest {
		t.Errorf("teardown emitted %d deletes, more than the bound %d: the two directions share "+
			"ONE convergence loop", deleted.n, masqueradeDeleteCapForTest)
	}
	if deleted.n != masqueradeDeleteCapForTest {
		t.Errorf("teardown emitted %d deletes, want the full bound %d: a still-present "+
			"confirmation must retry, not shorten the loop", deleted.n, masqueradeDeleteCapForTest)
	}
}

// TestNftTeardownConvergesOnExactlyTheCap pins the OFF-BY-ONE on the nft side: a
// chain carrying exactly masqueradeDeleteCapForTest copies of the wanted body
// must converge, not report failure.
//
// The loop lists, then deletes one handle, so a removal is only visible on the
// NEXT listing: N copies used to need N+1 iterations, so at exactly the cap every
// copy was gone, ZERO was left in the chain, and the exhausted bound still
// returned "still present" — a false failure of a clean stop.
//
// Mutation that reddens this: the exhausted bound returning the still-present
// error with no post-loop re-list.
func TestNftTeardownConvergesOnExactlyTheCap(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	body := masqueradeBody(t)
	for i := 0; i < masqueradeDeleteCapForTest; i++ {
		f.rules = f.add(f.rules, body)
	}
	deleted := nftDeleteModels(rec, &f.rules)

	errs := detachNftMasquerade(t, rec)
	if len(errs) != 0 {
		t.Fatalf("teardown with exactly %d copies seeded: %v, want nil: every copy went, so the "+
			"exhausted bound is the clean stop and not a failure", masqueradeDeleteCapForTest, errs)
	}
	if len(f.rules) != 0 {
		t.Fatalf("%d masquerade rule(s) survived a teardown that returned nil (%v)",
			len(f.rules), nftBodies(f.rules))
	}
	if deleted.n != masqueradeDeleteCapForTest {
		t.Errorf("teardown emitted %d handle delete(s), want %d: the post-loop re-list is not "+
			"a delete", deleted.n, masqueradeDeleteCapForTest)
	}
}

// The NEGATIVE CONTROL for the nft half: a wanted body that CANNOT be removed
// must still be reported as a stuck teardown after the post-loop check exists.
//
// Every delete answers nft's not-found message and removes nothing, so the body
// is listed on every listing and the bound is genuinely exhausted with the rule
// still there. A post-loop check that returned nil whenever the cap was reached —
// the loose shape of the off-by-one fix — turns a genuinely stuck teardown into a
// success, and `stop` exits 0 over a live masquerade rule.
//
// Mutation that reddens this: `return nil` after the loop without re-listing, or
// a post-loop check that reads a value from the last iteration instead of asking
// the host again.
//
// SCOPE: this case does NOT distinguish `state == absentConfirmed` from the looser
// `state != stillPresentConfirmed`. Every listing here lists the body, so the
// post-loop read answers still-present and the two conditions agree. It pins that
// a stuck teardown stays a teardown failure; the exactness of the absent test is
// pinned by the two converge cases, which require nil when nothing is left.
func TestNftTeardownStillReportsABodyThatCannotBeRemoved(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	testkit.UplinkTo(rec)
	f.rules = []nftRule{{handle: 7, body: masqueradeBody(t)}}
	deleted := nftDeleteModels(rec, &f.rules)
	deleted.err = errors.New(nftGoneMessage)

	errs := detachNftMasquerade(t, rec)
	if len(errs) == 0 {
		t.Fatal("teardown returned nil while the wanted body was still listed after the full " +
			"bound; the post-loop check must not turn a stuck teardown into a success")
	}
	if joined := errText(errs); !strings.Contains(joined, "still present") {
		t.Errorf("teardown errors = %q, want the still-present report", joined)
	}
	if len(f.rules) != 1 {
		t.Errorf("fixture holds %d masquerade rule(s), want the one that could not be removed: "+
			"the case proves nothing if the body goes", len(f.rules))
	}
	if deleted.n != masqueradeDeleteCapForTest {
		t.Errorf("teardown emitted %d handle delete(s), want the full bound %d",
			deleted.n, masqueradeDeleteCapForTest)
	}
}

// errText joins the accumulated errors so an assertion can read them.
func errText(errs []error) string {
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		parts = append(parts, e.Error())
	}
	return strings.Join(parts, " ")
}

// teardownGoneDelMasquerade is a firewall tool that has ALREADY decided the rule
// is absent and says so with the message nft prints for a handle delete that
// removed nothing.
//
// It is a fake rather than the shipped nft model on purpose: both shipped
// DelMasquerade paths confirm internally and return only real failures, so no
// model of a real host can reach the caller's own tolerance. That is precisely
// why the tolerance was invisible to this suite.
//
// BOTH deletes answer the same gone-classified error, because DetachRule's two
// deletes are two separate call sites and a fake whose DelForwardAccept returned
// nil left the second one ungated.
type teardownGoneDelMasquerade struct {
	delCalls int
	fwdCalls int
}

func (*teardownGoneDelMasquerade) Name() string { return "fakenft" }

func (*teardownGoneDelMasquerade) Uplink(context.Context, ports.RunFunc) (string, error) {
	return provenUplink, nil
}

func (*teardownGoneDelMasquerade) AddMasquerade(context.Context, ports.RunFunc, string, string) error {
	return nil
}

func (f *teardownGoneDelMasquerade) DelMasquerade(context.Context, ports.RunFunc, string, string) error {
	f.delCalls++
	return errors.New(nftGoneMessage)
}

func (*teardownGoneDelMasquerade) AddForwardAccept(context.Context, ports.RunFunc, string) error {
	return nil
}

func (f *teardownGoneDelMasquerade) DelForwardAccept(context.Context, ports.RunFunc, string) error {
	f.fwdCalls++
	return errors.New(nftGoneMessage)
}

// TestDetachRuleReportsAGoneClassifiedErrorFromTheTool pins the CALLER side of
// this series: the tool decides absence, and DetachRule must not re-decide from a
// string.
//
// The tool returns an error whose text IsRuleGone classifies as gone, and no
// confirmation happened anywhere — the tool returned it, so for all the caller
// knows a rule survived. `derr != nil && !firewall.IsRuleGone(derr)` discarded it,
// and `stop` reported a cleaned-up sandbox on the strength of a message.
//
// BOTH deletes fail, so both caller paths are gated: a fake whose
// DelForwardAccept returned nil left the FORWARD assertion — the same swallow,
// one call later — uncovered.
//
// Mutation that reddens this: restoring `&& !firewall.IsRuleGone(derr)` — the
// error is swallowed and DetachRule accumulates nothing.
func TestDetachRuleReportsAGoneClassifiedErrorFromTheTool(t *testing.T) {
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	tool := &teardownGoneDelMasquerade{}
	e := &egress.Egress{
		Runner:   &testkit.Runner{},
		LookPath: func(string) (string, error) { return "/usr/sbin/fakenft", nil },
		Firewall: tool,
	}

	var errs []error
	e.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)

	if tool.delCalls != 1 {
		t.Fatalf("DelMasquerade ran %d time(s), want 1: the fixture never reached the "+
			"caller's error path", tool.delCalls)
	}
	if len(errs) == 0 {
		t.Fatalf("DetachRule swallowed %q: the tool returned the error and nothing confirmed "+
			"the rule was gone, so the stop reports success with no evidence the rule went",
			nftGoneMessage)
	}
	if joined := errText(errs); !strings.Contains(joined, "remove the masquerade rule") ||
		!strings.Contains(joined, nftGoneMessage) {
		t.Errorf("DetachRule errors = %q, want the masquerade removal reported with the tool's "+
			"own message; the operator has to see what the firewall said", joined)
	}
	if tool.fwdCalls != 1 {
		t.Fatalf("DelForwardAccept ran %d time(s), want 1: the FORWARD failure never reached "+
			"the caller", tool.fwdCalls)
	}
	if joined := errText(errs); !strings.Contains(joined, "remove the FORWARD ACCEPT rules") {
		t.Errorf("DetachRule errors = %q, want the FORWARD removal reported too: its delete "+
			"returned a gone-classified error and nothing confirmed the rule was gone", joined)
	}
}
