package tests

import (
	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"context"
	"errors"
	"strings"
	"testing"
)

// Mirror of firewall_confirm_test.go for the iptables FORWARD teardown, whose
// loop DELETES first and then PROBES: a missing rule is reported by `-D` itself
// as "Bad rule", and that probe is what confirms the delete.

// forwardTable models the FORWARD chain as a multiset of "-s <subnet>" /
// "-d <subnet>" keys, so `-D` removes one copy and `-C` answers whether a copy
// is present.
type forwardTable struct {
	entries map[string]int
}

// forwardProbeFixture answers `-D` and `-C` on FORWARD from the table and counts
// the deletes emitted.
type forwardProbeFixture struct {
	table *forwardTable
	// goneOnDelete makes the first n deletes report "Bad rule" and remove
	// nothing: a delete that claims the rule was already gone.
	goneOnDelete int
	// deleteErr answers EVERY `-D` with this error instead.
	deleteErr error
	deletes   int
}

// forwardProbes teaches rec to answer the default-route query and the FORWARD
// `-D`/`-C` pair from tbl. The route answer lives HERE because a Respond
// installed before this one is INNER: a chain that returns ErrNoOpinion from a
// non-nil inner Respond truncates everything installed after it.
func forwardProbes(rec *testkit.Runner, tbl *forwardTable) *forwardProbeFixture {
	f := &forwardProbeFixture{table: tbl}
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if c.Name != "iptables" {
			return nil, errNoOpinion
		}
		key := forwardSpecKey(c.Args)
		if key == "" {
			return nil, errNoOpinion
		}
		switch {
		case hasPrefixArgs(c.Args, "-w", "-D", "FORWARD"):
			f.deletes++
			if f.deleteErr != nil {
				return nil, f.deleteErr
			}
			if f.deletes <= f.goneOnDelete {
				return nil, errors.New(iptablesGoneMessage)
			}
			if f.table.entries[key] > 0 {
				f.table.entries[key]--
				return nil, nil
			}
			return nil, errors.New(iptablesGoneMessage)
		case hasPrefixArgs(c.Args, "-w", "-C", "FORWARD"):
			if f.table.entries[key] > 0 {
				return nil, nil
			}
			return nil, errors.New(iptablesGoneMessage)
		}
		return nil, errNoOpinion
	}
	return f
}

// forwardSubnets returns the two direction/subnet keys the teardown names,
// derived the way TestDelForwardAcceptIsBounded derives them.
//
// naming.SubnetFor(att.NetworkID()) and NOT wantedGuestNetwork: the latter
// applies NetnsName to its argument, which double-prefixes an id that is already
// the namespace name — the fixture would then seed a key the teardown never
// touches and every stated copy would look absent.
func forwardSubnets(t *testing.T) (src, dst string) {
	t.Helper()
	att := egressAttachOK(t)
	subnet := guestNetworkOf(t, wantSubnetFor(t, att.NetworkID()).GuestIP)
	return "-s " + subnet, "-d " + subnet
}

// detachIptablesForward runs the teardown through the egress slice and returns
// the accumulated errors.
func detachIptablesForward(t *testing.T, rec *testkit.Runner) []error {
	t.Helper()
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	var errs []error
	egressSliceAdapter(rec, iptablesBackend).DetachRule(ctx(),
		attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	return errs
}

// TestIptablesForwardConfirmsAProbeThatVanished pins case 1 for the iptables
// FORWARD loop.
//
// The delete of each ACCEPT reports "Bad rule" — the message a `-D` prints for a
// rule that is already gone — while the chain still holds TWO copies of it. The
// PROBE is what has to decide: `-C` still finds the rule, so the loop must go on
// and delete again instead of returning nil.
//
// Mutation that reddens this: accepting IsRuleGone's classification at the delete
// step as convergence — the surviving copy stays in FORWARD, and this is the
// dangerous direction: an ACCEPT for a subnet no sandbox owns.
func TestIptablesForwardConfirmsAProbeThatVanished(t *testing.T) {
	src, dst := forwardSubnets(t)
	rec := &testkit.Runner{}
	f := forwardProbes(rec, &forwardTable{entries: map[string]int{src: 2, dst: 2}})
	f.goneOnDelete = 2

	if errs := detachIptablesForward(t, rec); len(errs) != 0 {
		t.Fatalf("teardown: %v, want nil: the deletes that reported \"Bad rule\" were followed "+
			"by a probe that still found the rule, which the loop must retry", errs)
	}
	for key, n := range f.table.entries {
		if n != 0 {
			t.Errorf("%d copies of FORWARD ACCEPT %q survived a teardown that returned nil: a "+
				"delete reporting \"Bad rule\" was accepted as proof the RULE was gone", n, key)
		}
	}
}

// TestIptablesForwardConvergesOnAGenuineGone pins case 2 for this loop: a chain
// with nothing in it converges on one delete per direction and returns nil.
//
// The chain starts EMPTY, so each direction's first delete is the one the loop
// emits unconditionally and the probe after it reports the rule absent — the
// clean-host convergence this defect must not disturb.
//
// Mutation that reddens this: confirming a delete by probing BEFORE it, so the
// probe reports a rule the delete has not removed yet and the loop spins to the
// bound.
func TestIptablesForwardConvergesOnAGenuineGone(t *testing.T) {
	src, dst := forwardSubnets(t)
	rec := &testkit.Runner{}
	f := forwardProbes(rec, &forwardTable{entries: map[string]int{src: 0, dst: 0}})

	if errs := detachIptablesForward(t, rec); len(errs) != 0 {
		t.Fatalf("teardown: %v, want nil", errs)
	}
	if f.deletes != 2 {
		t.Errorf("teardown emitted %d deletes, want 2: a probe that reports the rule gone after "+
			"the delete ends that direction, so nothing further is emitted", f.deletes)
	}
}

// TestIptablesForwardConfirmingAGoneBodyIsBounded pins case 3 for this loop: a
// delete that keeps reporting "Bad rule" while the probe keeps finding the rule
// must stop at the bound with an error, not return nil.
//
// Mutation that reddens this: accepting the gone message at the delete step — nil
// on the first iteration, with the rule still in FORWARD; or retrying without the
// bound, which hangs the stop.
func TestIptablesForwardConfirmingAGoneBodyIsBounded(t *testing.T) {
	src, dst := forwardSubnets(t)
	rec := &testkit.Runner{}
	f := forwardProbes(rec, &forwardTable{entries: map[string]int{src: 1, dst: 1}})
	f.deleteErr = errors.New(iptablesGoneMessage)

	errs := detachIptablesForward(t, rec)
	if len(errs) == 0 {
		t.Fatal("teardown returned nil while the FORWARD probe kept finding the rule; a delete " +
			"that reports \"Bad rule\" is not proof the rule went")
	}
	if joined := errText(errs); !strings.Contains(joined, "still present") {
		t.Errorf("teardown errors = %q, want the still-present report", joined)
	}
	if want := 2 * masqueradeDeleteCapForTest; f.deletes != want {
		t.Errorf("teardown emitted %d deletes, want %d (two directions, each bounded by %d)",
			f.deletes, want, masqueradeDeleteCapForTest)
	}
}

// Mirror of the FORWARD cases for the MASQUERADE teardown, whose loop PROBES
// first and then DELETES: the `-C` at the top of an iteration says a copy was
// there BEFORE the delete, so it cannot stand in for the confirmation of a
// delete that reported the rule gone.

// masqueradeSubnet is the match the masquerade teardown names for the fixture
// attachment, derived the way DetachRule derives it.
func masqueradeSubnet(t *testing.T) string {
	t.Helper()
	return naming.GuestRoutePrefix(wantSubnetFor(t, egressAttachOK(t).NetworkID()))
}

// delIptablesMasquerade calls the TOOL rather than Egress.DetachRule on purpose:
// these cases pin the tool's own convergence, and the caller adds nothing to it —
// DetachRule surfaces what the tool returns unchanged. An assertion made through
// DetachRule would still hold, but it would be a statement about two layers
// instead of this one.
func delIptablesMasquerade(t *testing.T, rec *testkit.Runner) error {
	t.Helper()
	run := func(c context.Context, argv []string) ([]byte, error) {
		return rec.Run(c, argv[0], argv[1:]...)
	}
	return firewall.IPTables().DelMasquerade(ctx(), run, masqueradeSubnet(t), provenUplink)
}

// iptablesMasqueradeProbes answers the nat POSTROUTING `-C`/`-D` pair from tbl
// and counts the deletes emitted.
//
// The table is keyed by natspec's own key, so the test states copies of the rule
// the argv actually names rather than of a literal the test also wrote.
func iptablesMasqueradeProbes(rec *testkit.Runner, tbl *forwardTable, want string) *forwardProbeFixture {
	f := &forwardProbeFixture{table: tbl}
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.Name != "iptables" || len(c.Args) < 4 || c.Args[3] != "-D" && c.Args[3] != "-C" {
			return nil, errNoOpinion
		}
		key, ok := natspec(c.Args)
		if !ok || key != want {
			return nil, errNoOpinion
		}
		switch c.Args[3] {
		case "-D":
			f.deletes++
			if f.deleteErr != nil {
				return nil, f.deleteErr
			}
			if f.deletes <= f.goneOnDelete {
				return nil, errors.New(iptablesGoneMessage)
			}
			if f.table.entries[key] > 0 {
				f.table.entries[key]--
				return nil, nil
			}
			return nil, errors.New(iptablesGoneMessage)
		case "-C":
			if f.table.entries[key] > 0 {
				return nil, nil
			}
			return nil, errors.New(iptablesGoneMessage)
		}
		return nil, errNoOpinion
	}
	return f
}

// masqueradeRuleKey is the nat match teardown names, as natspec returns it.
func masqueradeRuleKey(t *testing.T) string {
	t.Helper()
	return "-s " + masqueradeSubnet(t) + " -o " + provenUplink + " -j MASQUERADE"
}

// TestIptablesMasqueradeConfirmsAProbeThatVanished pins case 1 for the iptables
// MASQUERADE loop.
//
// The first `-D` reports `Bad rule` — the message of a delete that removed
// nothing — while a copy of the rule is still in POSTROUTING. The probe at the
// TOP of the iteration already ran and said the rule was PRESENT, so it says
// nothing about the state after the delete: the loop must re-probe and delete
// again, not return nil.
//
// The second delete SUCCEEDS, so a loop that retries converges here: the result
// is nil, no copy survives, and exactly two deletes were emitted.
//
// Mutation that reddens this: `if IsRuleGone(err) { return nil }` at the remove
// step — nil after one delete with the surviving copy still installed, which is
// the silent success this defect class is: `stop` reports a stopped sandbox whose
// NAT rule is live.
func TestIptablesMasqueradeConfirmsAProbeThatVanished(t *testing.T) {
	rec := &testkit.Runner{}
	key := masqueradeRuleKey(t)
	f := iptablesMasqueradeProbes(rec, &forwardTable{entries: map[string]int{key: 1}}, key)
	f.goneOnDelete = 1

	if err := delIptablesMasquerade(t, rec); err != nil {
		t.Fatalf("DelMasquerade = %v, want nil: the delete that reported \"Bad rule\" was "+
			"followed by a probe that still found the rule, which the loop must retry", err)
	}
	if n := f.table.entries[key]; n != 0 {
		t.Errorf("%d copy/copies of the MASQUERADE rule survived a delete that returned nil: a "+
			"delete reporting \"Bad rule\" was accepted as proof the RULE was gone", n)
	}
	if f.deletes != 2 {
		t.Errorf("DelMasquerade emitted %d deletes, want 2: the gone-classified delete removed "+
			"nothing, so only a second one can converge", f.deletes)
	}
}

// TestIptablesMasqueradeConfirmingAGoneBodyIsBounded pins case 2 for this loop:
// a delete that keeps reporting `Bad rule` while the probe keeps finding the rule
// must exhaust the bound and report an error, not return nil, and must spend the
// WHOLE bound rather than cutting it short.
//
// Mutation that reddens this: accepting the gone message at the delete step — nil
// on the first iteration with the rule still in POSTROUTING; a confirmation that
// gives up early — fewer than masqueradeDeleteCapForTest deletes; or a retry
// without the bound, which hangs the stop.
func TestIptablesMasqueradeConfirmingAGoneBodyIsBounded(t *testing.T) {
	rec := &testkit.Runner{}
	key := masqueradeRuleKey(t)
	f := iptablesMasqueradeProbes(rec, &forwardTable{entries: map[string]int{key: 1}}, key)
	f.deleteErr = errors.New(iptablesGoneMessage)

	if err := delIptablesMasquerade(t, rec); err == nil {
		t.Fatal("DelMasquerade returned nil while the POSTROUTING probe kept finding the rule; a " +
			"delete that reports \"Bad rule\" is not proof the rule went")
	} else if !strings.Contains(err.Error(), "still present") {
		t.Errorf("DelMasquerade error = %v, want the still-present report", err)
	}
	if f.deletes != masqueradeDeleteCapForTest {
		t.Errorf("DelMasquerade emitted %d deletes, want the full bound %d: a still-present "+
			"confirmation must retry, not shorten the loop", f.deletes, masqueradeDeleteCapForTest)
	}
}

// TestIptablesMasqueradeConfirmingAnUnreadableProbeIsAnError pins the error half
// of the confirmation: the delete reports the rule gone and the probe that would
// confirm it FAILS for a reason that is not a gone classification — an unusable
// nat table, a lock timeout — so the state was never established.
//
// The loop must report that error rather than either of the two silent answers:
// nil (trusting the delete's message, so a live rule passes for a converged one)
// or a retry (which would spin a probe that keeps failing to the bound and report
// "still present" for a rule nobody read).
//
// It ALSO pins what an unreadable probe is worth as a STATE: unknownConfirmed, not
// stillPresentConfirmed and not absentConfirmed. The two older answers are both
// lies a caller can act on — "delete again" or "converged" — while the truth is
// that nobody read the host. The loop happens to check the error first and is
// right today; the state must say the same thing so no later caller reading it
// first can mistake a failed probe for a surviving rule.
//
// Mutation that reddens this: returning nil on the confirmation's error, folding
// the error into the bound's still-present report instead of returning it, or
// treating a failed probe as a surviving copy and deleting again; and, for the
// state half, returning stillPresentConfirmed (or absentConfirmed) alongside the
// error.
func TestIptablesMasqueradeConfirmingAnUnreadableProbeIsAnError(t *testing.T) {
	rec := &testkit.Runner{}
	key := masqueradeRuleKey(t)
	f := iptablesMasqueradeProbes(rec, &forwardTable{entries: map[string]int{key: 1}}, key)
	f.deleteErr = errors.New(iptablesGoneMessage)
	// After the first delete, the probe fails with a real error instead of
	// answering present or gone.
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if f.deletes > 0 && c.Name == "iptables" && len(c.Args) > 3 && c.Args[3] == "-C" {
			return nil, errors.New("iptables: Could not fetch rule set generation id: Permission denied (you must be root)")
		}
		return inner(c, n)
	}

	err := delIptablesMasquerade(t, rec)
	if err == nil {
		t.Fatal("DelMasquerade returned nil when the confirmation probe failed: the rule's state " +
			"was never read, so the delete's \"Bad rule\" message is the only evidence and it is not proof")
	}
	if !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("DelMasquerade error = %v, want the probe's own failure: a confirmation error must "+
			"reach the caller, not be folded into a bound report", err)
	}
	if strings.Contains(err.Error(), "still present") {
		t.Errorf("DelMasquerade error = %v: a failed probe is not a surviving rule, and reporting it "+
			"as still-present hides the real cause", err)
	}
	if f.deletes != 1 {
		t.Errorf("DelMasquerade emitted %d deletes, want 1: a probe that cannot read the state must "+
			"not drive further deletes", f.deletes)
	}
}

// TestIptablesMasqueradeConvergesOnExactlyTheCap pins the OFF-BY-ONE: a host
// carrying exactly masqueradeDeleteCapForTest copies must converge, not report
// failure.
//
// The loop probes and deletes, and absence is only visible at the TOP of a
// SUBSEQUENT iteration, so N copies used to need N+1 iterations: at exactly the
// cap every copy was deleted, ZERO was left on the host, and the exhausted bound
// still returned "still present". DetachRule appends that error and `stop` exits
// non-zero on a host with nothing left to remove — a false failure of a clean
// stop.
//
// The delete count is pinned to the cap as well: a fix that converged by raising
// the bound would emit more.
//
// Mutation that reddens this: the loop ending at the bound with the still-present
// error and no post-loop probe — measured as seeded=8 deletes=8 remaining=0
// err=the rule is still present after 8 deletes.
func TestIptablesMasqueradeConvergesOnExactlyTheCap(t *testing.T) {
	rec := &testkit.Runner{}
	key := masqueradeRuleKey(t)
	f := iptablesMasqueradeProbes(rec, &forwardTable{
		entries: map[string]int{key: masqueradeDeleteCapForTest}}, key)

	if err := delIptablesMasquerade(t, rec); err != nil {
		t.Fatalf("DelMasquerade with exactly %d copies seeded = %v, want nil: every copy went, "+
			"so the exhausted bound is the clean stop and not a failure",
			masqueradeDeleteCapForTest, err)
	}
	if n := f.table.entries[key]; n != 0 {
		t.Errorf("%d copy/copies of the MASQUERADE rule survived", n)
	}
	if f.deletes != masqueradeDeleteCapForTest {
		t.Errorf("DelMasquerade emitted %d deletes, want %d: the bound is not raised by the "+
			"post-loop probe", f.deletes, masqueradeDeleteCapForTest)
	}
}

// TestIptablesMasqueradeConvergesOnOneUnderTheCap is the CONTROL for the test
// above: one copy fewer converges too, and it converged BEFORE the fix.
//
// It is what stops the off-by-one fix from being a loosening: a loop that simply
// returned nil at the bound would pass the cap case while accepting a teardown
// that left a copy behind, and this case alone cannot tell the two apart.
func TestIptablesMasqueradeConvergesOnOneUnderTheCap(t *testing.T) {
	rec := &testkit.Runner{}
	key := masqueradeRuleKey(t)
	f := iptablesMasqueradeProbes(rec, &forwardTable{
		entries: map[string]int{key: masqueradeDeleteCapForTest - 1}}, key)

	if err := delIptablesMasquerade(t, rec); err != nil {
		t.Fatalf("DelMasquerade with %d copies seeded = %v, want nil",
			masqueradeDeleteCapForTest-1, err)
	}
	if n := f.table.entries[key]; n != 0 {
		t.Errorf("%d copy/copies of the MASQUERADE rule survived", n)
	}
	if f.deletes != masqueradeDeleteCapForTest-1 {
		t.Errorf("DelMasquerade emitted %d deletes, want %d: one copy per delete, no more",
			f.deletes, masqueradeDeleteCapForTest-1)
	}
}

// TestConfirmedAbsentStatesReadAsTheirMeaning pins the three values a delete's
// classification can be worth once the host has been asked, and in particular
// that "nobody read the host" is a state of its OWN.
//
// The helpers used to answer stillPresentConfirmed alongside a non-nil error to
// mean unknown. A caller that checked the state before the error — the natural
// reading of a (state, error) pair, and the reading the doc had to warn against —
// saw "a wanted rule IS there" when in fact a probe failed. unknownConfirmed says
// what happened, so the only wrong reading left is one a caller has to invent.
//
// Mutation that reddens this: giving the three constants the wrong order (absent,
// still-present, unknown is the contract) — a helper that returns the constant
// then answers with a state that means something else, and the cases below tell
// the three apart.
func TestConfirmedAbsentStatesReadAsTheirMeaning(t *testing.T) {
	unreadable := &testkit.Runner{}
	unreadable.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "iptables" {
			return nil, errors.New("iptables: Could not fetch rule set generation id")
		}
		return nil, errNoOpinion
	}
	// Every iptables command fails for the fixture, whatever the verb: the probe
	// argv is opaque to confirmIptablesAbsent, which only runs it. It MUST carry
	// the program name, because testkit.Runner.Run takes the name separately and
	// these cases then match on it.
	check := []string{"iptables", "-w", "-C", "FORWARD", "-s", "10.0.0.0/30", "-j", "ACCEPT"}

	// 1. A probe that cannot read the table: an error, and "nobody knows".
	state, err := confirmStateForTest(unreadable, check)
	if err == nil {
		t.Fatal("the probe failed and the confirmation reported no error")
	}
	if state != TestUnknownConfirmed {
		t.Errorf("state on a FAILED probe = %d, want unknownConfirmed: the state must not claim "+
			"a surviving rule nobody saw", state)
	}

	// 2. A probe that FINDS the rule: still present, and no error — the state a
	//    caller is meant to retry on.
	//
	//    It needs an explicit responder: a bare Runner models a CLEAN host, whose
	//    presence probe answers ErrAbsent, which is the opposite of what this case
	//    asserts.
	present := &testkit.Runner{}
	present.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "iptables" {
			return nil, nil
		}
		return nil, errNoOpinion
	}
	state, err = confirmStateForTest(present, check)
	if err != nil {
		t.Fatalf("confirmation of a PRESENT rule = %v, want nil: a successful probe is host "+
			"state, not a failure", err)
	}
	if state != TestStillPresentConfirmed {
		t.Errorf("state on a probe that finds the rule = %d, want stillPresentConfirmed", state)
	}
	if TestAbsentConfirmed == TestUnknownConfirmed ||
		TestAbsentConfirmed == TestStillPresentConfirmed ||
		TestUnknownConfirmed == TestStillPresentConfirmed {
		t.Error("two of the three confirmation states share a value: a caller cannot tell them apart")
	}

	// 3. A probe that reports the rule gone: the converged end state. Without it
	//    the two negative cases above could both hold while absent and unknown
	//    were swapped.
	gone := &testkit.Runner{}
	gone.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "iptables" {
			return nil, errors.New(iptablesGoneMessage)
		}
		return nil, errNoOpinion
	}
	state, err = confirmStateForTest(gone, check)
	if err != nil {
		t.Fatalf("confirmation of a GONE rule = %v, want nil", err)
	}
	if state != TestAbsentConfirmed {
		t.Errorf("state on a probe that reports the rule gone = %d, want absentConfirmed", state)
	}
}

// TestIptablesMasqueradeJoinsARealDeleteError pins the non-gone delete path,
// which is NOT a confirmation question: an unusable nat table is reported at
// once, after exactly one delete and with no confirmation probe, and the error is
// the DELETE's own — errors.Join of one error preserves it for errors.Is.
//
// Mutation that reddens this: flattening the join into a bare return of the last
// error (...), or spending the bound retrying a delete that failed for a reason
// no retry can fix.
func TestIptablesMasqueradeJoinsARealDeleteError(t *testing.T) {
	rec := &testkit.Runner{}
	key := masqueradeRuleKey(t)
	f := iptablesMasqueradeProbes(rec, &forwardTable{entries: map[string]int{key: 1}}, key)
	sentinel := errors.New("iptables: Could not fetch rule set generation id")
	f.deleteErr = sentinel

	err := delIptablesMasquerade(t, rec)
	if !errors.Is(err, sentinel) {
		t.Fatalf("DelMasquerade = %v, want the delete's own error: the loop joins rather than "+
			"replaces its errors", err)
	}
	if f.deletes != 1 {
		t.Errorf("DelMasquerade emitted %d deletes, want 1: a non-gone delete error is final",
			f.deletes)
	}
	if n := f.table.entries[key]; n != 1 {
		t.Errorf("table = %v, want the single copy untouched", f.table.entries)
	}
}

// TestIptablesMasqueradeReportsAProbeThatFailedForARealReason pins the OTHER
// non-confirmation error path: the presence probe at the top of the loop fails
// for a reason that is not "the rule is gone", so the loop never deletes and
// reports the probe's error.
//
// The probe is a PRESENCE READ, and a read that failed is not absence: returning
// nil here would report a teardown that never ran.
//
// Mutation that reddens this: treating any probe error as gone (`return nil`), or
// proceeding to delete on a probe that could not read the state.
func TestIptablesMasqueradeReportsAProbeThatFailedForARealReason(t *testing.T) {
	rec := &testkit.Runner{}
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "iptables" && len(c.Args) > 3 && c.Args[3] == "-C" {
			return nil, errors.New("iptables: Could not fetch rule set generation id")
		}
		return nil, errNoOpinion
	}

	err := delIptablesMasquerade(t, rec)
	if err == nil {
		t.Fatal("DelMasquerade returned nil when the presence probe itself failed; a probe that " +
			"could not read the table is not evidence the rule is absent")
	}
	if !strings.Contains(err.Error(), "generation id") {
		t.Errorf("DelMasquerade error = %v, want the probe's own failure", err)
	}
	if n := len(rec.Calls()); n != 1 {
		t.Errorf("DelMasquerade emitted %d command(s), want only the failing probe:\n  %s",
			n, strings.Join(rec.Lines(), "\n  "))
	}
}

// The CLASSIFIER, not the loop: IsRuleGone decides which error messages mean
// "the rule is already gone", and a message it reads too broadly turns a host
// that cannot enforce egress at all into a converged teardown.
//
// The two tests below pin the two directions of that breadth. `does not exist`
// is printed by iptables for an unusable NAT TABLE, by libbpf for a missing
// kernel BTF, and by anything else that reports a missing object, so matching it
// — bare or qualified by a chain name — reads every one of those as convergence.
// The classifier has no `does not exist` clause at all; only phrasings specific
// to an absent rule or chain count.

// masqueradeProbeFailsWith makes the presence probe fail with msg and lets the
// caller see whether DelMasquerade reports it.
func masqueradeProbeFailsWith(t *testing.T, msg string) error {
	t.Helper()
	rec := &testkit.Runner{}
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "iptables" && len(c.Args) > 3 && c.Args[3] == "-C" {
			return nil, errors.New(msg)
		}
		if inner != nil {
			return inner(c, n)
		}
		return nil, errNoOpinion
	}
	return delIptablesMasquerade(t, rec)
}

// TestIptablesMasqueradeOnAnUnusableNatTableIsAnError pins the dangerous
// direction: iptables reports the nat TABLE it needs as absent, which means the
// host cannot apply egress rules at all — NOT that the rule was removed.
//
// The probe is how the loop reads the rule's presence, so a probe that cannot
// reach the table read nothing. Returning nil here reports a converged teardown
// on a host that cannot enforce egress, and `stop` then exits 0 over a sandbox
// whose masquerade rule is live with no way to tell.
//
// Mutation that reddens this: the bare `strings.Contains(msg, "does not exist")`
// clause (the classifier before this fix) — nil, with nothing deleted.
func TestIptablesMasqueradeOnAnUnusableNatTableIsAnError(t *testing.T) {
	const unusable = "iptables: Table does not exist (do you need to insmod?)"

	err := masqueradeProbeFailsWith(t, unusable)
	if err == nil {
		t.Fatal("DelMasquerade returned nil when the nat table itself does not exist: an " +
			"unusable table is not a removed rule, and reporting convergence here declares " +
			"egress torn down on a host that cannot apply the rule at all")
	}
	if !strings.Contains(err.Error(), "insmod") {
		t.Errorf("DelMasquerade error = %v, want the probe's own unusable-table failure: the "+
			"operator needs the real cause, not a convergence report", err)
	}
}

// TestIptablesMasqueradeOnUnrelatedAbsenceTextIsAnError pins the other direction:
// a failure that merely CONTAINS "does not exist" says nothing about the rule.
//
// The message names a group, not a chain and not a rule, so classifying it as
// gone turns any failing probe into a silent success as long as its wording
// happens to include that phrase.
//
// Mutation that reddens this: the bare `does not exist` substring clause — nil
// for a probe that never read the NAT table.
func TestIptablesMasqueradeOnUnrelatedAbsenceTextIsAnError(t *testing.T) {
	err := masqueradeProbeFailsWith(t, "Error: that group does not exist")
	if err == nil {
		t.Fatal("DelMasquerade returned nil for a probe failing with an unrelated message that " +
			"happens to contain \"does not exist\": the phrase names no chain and no rule")
	}
}

// TestIptablesMasqueradeConvergesOnAMissingChain pins the message the classifier
// must KEEP treating as gone: iptables reports the CHAIN as absent, so the chain
// holds no copy of the rule.
//
// It is the iptables counterpart of TestNftTeardownToleratesAMissingChainAfterAGone,
// and it is the over-correction guard: a teardown that fails because a genuinely
// missing chain made the probe fail would be a regression for a sandbox that has
// nothing left to remove.
//
// The fixture is the message iptables actually prints for a missing chain,
// "No chain/target/match by that name.". This test passes purely through the
// classifier's `no chain/target/match` clause — it does not exercise, and does not
// need, any `does not exist` handling. (An earlier revision of this test asserted
// on "iptables: chain POSTROUTING does not exist", which no iptables emits; that
// wording is why the classifier once carried a `does not exist` clause, and both
// were deleted together.)
//
// Mutation that reddens this: dropping the `no chain/target/match` clause — the
// probe is reported as a real error and a clean host cannot be stopped.
func TestIptablesMasqueradeConvergesOnAMissingChain(t *testing.T) {
	const chainMissing = "iptables: No chain/target/match by that name."

	rec := &testkit.Runner{}
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "iptables" && len(c.Args) > 3 && c.Args[3] == "-C" {
			return nil, errors.New(chainMissing)
		}
		if inner != nil {
			return inner(c, n)
		}
		return nil, errNoOpinion
	}
	if err := delIptablesMasquerade(t, rec); err != nil {
		t.Errorf("DelMasquerade with the probe answering %q = %v, want nil: a chain that does "+
			"not exist holds no copy of the rule", chainMissing, err)
	}
}

// TestIptablesMasqueradeConvergesOnAGenuineGone pins case 3 for this loop: a
// delete that removes the last copy converges at once and returns nil.
//
// Mutation that reddens this: confirming a delete by the probe that ran BEFORE
// it, so a genuine gone looks still-present and the loop spins to the bound; or
// a confirmation that costs a second delete on the happy path.
func TestIptablesMasqueradeConvergesOnAGenuineGone(t *testing.T) {
	rec := &testkit.Runner{}
	key := masqueradeRuleKey(t)
	f := iptablesMasqueradeProbes(rec, &forwardTable{entries: map[string]int{key: 1}}, key)

	if err := delIptablesMasquerade(t, rec); err != nil {
		t.Fatalf("DelMasquerade = %v, want nil", err)
	}
	if n := f.table.entries[key]; n != 0 {
		t.Errorf("%d copy/copies of the MASQUERADE rule survived: %v", n, f.table.entries)
	}
	if f.deletes != 1 {
		t.Errorf("DelMasquerade emitted %d deletes, want exactly 1: one copy needs one delete, "+
			"and the probe after it is the confirmation", f.deletes)
	}
}

// TestIsRuleGoneClassifiesTheMissingChainTargetAndMatch pins the classifier's
// real breadth, which the doc insists on: `No chain/target/match by that name.`
// is ONE iptables sentence for THREE failures, and only the first is a rule that
// is gone.
//
//   - missing CHAIN: there is no chain to hold the rule, so absent (true).
//   - missing TARGET extension: `Couldn't load target 'MASQUERADE'`. The host
//     cannot load the module the rule needs, so no such rule was ever installed
//     and none can be. Classified gone; see the KNOWN LIMITATION on IsRuleGone.
//   - missing MATCH extension: `Couldn't load match 'comment'`. Same form and
//     same classification.
//
// The last two are asserted because they are SHIPPED BEHAVIOUR, not because they
// are the desired end state: separating them needs a chain-existence probe, which
// is a design change of its own. Pinning them here means the distinction is
// recorded in a test rather than hidden behind a doc that claims the phrase is
// specific to an absent rule or chain.
//
// Mutation that reddens the first case: dropping the clause — a clean host cannot
// be stopped. Mutation that reddens this comment's premise: narrowing the clause
// so a target/match failure is reported, which must come with a new test
// replacing these two.
func TestIsRuleGoneClassifiesTheMissingChainTargetAndMatch(t *testing.T) {
	const chainMissing = "iptables: No chain/target/match by that name."
	const targetMissing = "iptables v1.8.9 (nf_tables): Couldn't load target `MASQUERADE': " +
		"No chain/target/match by that name."
	const matchMissing = "iptables v1.8.9 (nf_tables): Couldn't load match `comment': " +
		"No chain/target/match by that name."

	for _, tc := range []struct {
		msg  string
		gone bool
	}{
		{chainMissing, true},
		{targetMissing, true},
		{matchMissing, true},
	} {
		if got := firewall.IsRuleGone(errors.New(tc.msg)); got != tc.gone {
			t.Errorf("IsRuleGone(%q) = %v, want %v", tc.msg, got, tc.gone)
		}
	}
}
