package tests

import (
	"aiboxd/internal/adapters/outbound/network/testkit"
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
