package tests

import (
	"aiboxd/internal/adapters/outbound/network/testkit"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The iptables and nft backends converge to exactly one rule per sandbox
// subnet, through Egress and back out through Detach.

// fakeNatTable models the host's nat POSTROUTING chain as a NAME-AND-COUNT
// multiset, which is what iptables actually is: -A appends another copy, -C
// answers whether at least one copy is present, -D removes one copy and fails
// when there is none.
//
// It is a small model rather than the recorder's default because the recorder
// answers every check with success, which is the one answer that makes an
// idempotency test vacuous.
type fakeNatTable struct {
	rules []string
}

func (f *fakeNatTable) add(key string) { f.rules = append(f.rules, key) }

func (f *fakeNatTable) count(key string) int {
	n := 0
	for _, r := range f.rules {
		if r == key {
			n++
		}
	}
	return n
}

func (f *fakeNatTable) del(key string) error {
	for i, r := range f.rules {
		if r == key {
			f.rules = append(f.rules[:i], f.rules[i+1:]...)
			return nil
		}
	}
	return errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
}

// natspec reduces an iptables argv to the rule it names, independent of whether
// it is the -C or the -A/-D form, so the model counts one rule not one command.
//
// The returned key is the match body as the rule spells it, e.g.
// "-s 10.64.0.0/30 -o eth0 -j MASQUERADE". Callers must build their expected key
// the same way — with the leading `-s` — and must NOT prepend another one. An
// earlier version of this file's callers did (`"-s" + want` where want already
// began with " -s"), producing the key "-s -s 10.64.0.0/30 ..." that could never
// match an argv, so every seeded duplicate looked absent and the convergence
// test failed on a fixture that described a rule the firewall never receives.
func natspec(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		if args[i] == "-C" || args[i] == "-A" || args[i] == "-D" {
			if i+1 < len(args) && args[i+1] == "POSTROUTING" {
				return strings.Join(args[i+2:], " "), true
			}
		}
	}
	return "", false
}

// iptablesNatTable teaches rec to answer the nat POSTROUTING check and delete
// from a real multiset, so -C/-A/-D behave the way iptables does.
func iptablesNatTable(rec *testkit.Runner) *fakeNatTable {
	nat := &fakeNatTable{}
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.Name != "iptables" || len(c.Args) < 4 || c.Args[1] != "-t" || c.Args[2] != "nat" {
			return nil, errNoOpinion
		}
		key, ok := natspec(c.Args)
		if !ok {
			return nil, errNoOpinion
		}
		switch c.Args[3] {
		case "-C":
			if nat.count(key) > 0 {
				return nil, nil
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		case "-A":
			nat.add(key)
			return nil, nil
		case "-D":
			return nil, nat.del(key)
		}
		return nil, errNoOpinion
	}
	return nat
}

// TestAddMasqueradeIsIdempotent pins the -C guard on the iptables backend.
//
// The desired end state is EXACTLY ONE rule per sandbox subnet. Two Egress calls
// for one sandbox (a retry, or a create compensated and re-driven) must leave
// one rule, not two: two rules for one match is one rule that can never fire,
// and a teardown that deletes one copy leaves the other.
//
// Mutation that reddens this: dropping the -C, so the second call emits `-A`
// and the host carries two identical MASQUERADE rules — measured on the live
// host as `37 pkts` and `0 pkts` for one subnet.
func TestAddMasqueradeIsIdempotent(t *testing.T) {
	rec := &testkit.Runner{}
	nat := iptablesNatTable(rec)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	egress := egressSliceAdapter(rec, iptablesBackend)

	att := egressAttachOK(t)
	if _, err := egress.Egress(ctx(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	firstCount := len(nat.rules)
	if firstCount != 1 {
		t.Fatalf("the first Egress left %d MASQUERADE rules (%v), want 1", firstCount, nat.rules)
	}

	second := len(rec.Lines())
	if _, err := egress.Egress(ctx(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}

	for _, c := range rec.Calls()[second:] {
		if c.Name == "iptables" && strings.Contains(c.Line(), "-A POSTROUTING") {
			t.Errorf("the second Egress appended the MASQUERADE rule again: %q; the desired "+
				"end state is one rule, and a duplicate is a rule that never matches while "+
				"surviving a single teardown delete", c.Line())
		}
	}
	if got := len(nat.rules); got != 1 {
		t.Errorf("after two Egress calls the nat table holds %d MASQUERADE rules (%v), want 1",
			got, nat.rules)
	}
}

// TestAddMasqueradeStillInstallsWhenAbsent pins the other half of the guard: a
// check that is answered "present" must not suppress a rule that is needed.
//
// Mutation that reddens this: inserting only when `-C` FAILS is inverted, or
// returning early on a successful `-C` regardless of what is present.
func TestAddMasqueradeStillInstallsWhenAbsent(t *testing.T) {
	rec := &testkit.Runner{}
	nat := iptablesNatTable(rec)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	egress := egressSliceAdapter(rec, iptablesBackend)

	before := len(rec.Lines())
	if _, err := egress.Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if findIndex(rec.Lines()[before:], "-A POSTROUTING") < 0 {
		t.Errorf("Egress emitted no `-A POSTROUTING` on an empty nat table; the -C guard "+
			"swallowed the insert. Emitted:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
	if len(nat.rules) != 1 {
		t.Errorf("nat table = %v, want exactly one rule", nat.rules)
	}
}

// TestDelMasqueradeConverges pins that teardown deletes until the rule is
// absent, not one copy.
//
// With the -C guard in place a duplicate should not arise, but teardown has to
// CONVERGE: a host that already carries N copies (from before the guard
// existed) must not keep N-1 of them for the life of the host. A single `-D`
// removes one.
//
// Mutation that reddens this: a single `-D` (the defect), or a loop that stops
// after one iteration because it checks the wrong thing.
func TestDelMasqueradeConverges(t *testing.T) {
	rec := &testkit.Runner{}
	nat := iptablesNatTable(rec)
	att := egressAttachOK(t)
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, iptablesBackend)

	// The key natspec produces is the whole match body, leading -s included, so
	// it is built here exactly as the argv spells it — no extra prefix.
	want := "-s " + wantedGuestNetwork(t, "sb-1") + " -o " + provenUplink + " -j MASQUERADE"
	// Two copies, as a host that ran the pre-guard Egress twice shows.
	nat.add(want)
	nat.add(want)

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), wantSubnetFor(t, att.NetworkID()).HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	if got := nat.count(want); got != 0 {
		t.Errorf("%d MASQUERADE rule(s) survived teardown (%v); each one NATs a subnet no "+
			"sandbox owns, for the life of the host", got, nat.rules)
	}
}

// TestDelMasqueradeIsBounded pins that convergence cannot spin.
//
// A host whose `-D` succeeds but whose `-C` keeps answering "present" (a
// firewall frontend that lies, or a race) must not loop forever inside a
// sandbox stop. The delete count is bounded, and hitting the bound is an error
// the caller reports rather than a hang.
//
// Mutation that reddens this: `for {}` with no bound, which hangs the stop.
func TestDelMasqueradeIsBounded(t *testing.T) {
	rec := &testkit.Runner{}
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, iptablesBackend)
	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())

	// A table that NEVER reports the rule gone: every -D succeeds, every -C
	// says present. Only a bound terminates this.
	deletes := 0
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		// Detach reads the uplink before it can name the rule to delete, so
		// that query has to be answered here too: this fixture REPLACES
		// Respond rather than chaining, and without the uplink DetachRule
		// returns before ever probing the rule (0 deletes, and a comment
		// claiming "every -C says present" that the fixture never reached).
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if c.Name != "iptables" {
			return nil, errNoOpinion
		}
		if _, ok := natspec(c.Args); ok {
			switch c.Args[3] {
			case "-C":
				return nil, nil
			case "-D":
				deletes++
				return nil, nil
			}
		}
		return nil, errNoOpinion
	}

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) == 0 {
		t.Error("teardown reported success on a firewall that never confirms the rule is gone; " +
			"the caller cannot tell a converged delete from a stuck one")
	}
	if deletes > masqueradeDeleteCapForTest {
		t.Errorf("teardown emitted %d MASQUERADE deletes, more than the cap %d", deletes, masqueradeDeleteCapForTest)
	}
	if deletes == 0 {
		t.Error("teardown emitted no MASQUERADE delete at all")
	}
}

// masqueradeDeleteCapForTest is the firewall slice's delete bound, spelled as a
// LITERAL here.
//
// The cap is unexported in the firewall package and this test must not be able
// to agree with the code by reading it: a literal is the only form that fails
// when the bound changes without anyone reconsidering the stop's worst case.
// Eight is the documented value (firewall/iptables.go masqueradeDeleteCap).
const masqueradeDeleteCapForTest = 8

// nftRule is one rule as `nft -a list chain` prints it: its body and the
// per-rule handle nft assigned. nft deletes by HANDLE, not by body, so the model
// carries a handle for every rule exactly as a real kernel does.
type nftRule struct {
	handle int
	body   string
}

// nftFixture models the nft backend's `ip aiboxd postrouting` and `forward`
// chains. A rule added twice IS two rules with two different handles, which is
// what makes the handle-keyed delete testable.
type nftFixture struct {
	rules   []nftRule
	forward []nftRule
	// next is the handle the next added rule receives; nft allocates one per
	// rule in the TABLE, so a forward rule added after a postrouting rule gets
	// a higher handle.
	next int
	// badHandles makes every delete report that nft rejected it, which is what
	// nft 1.1.6 does for the body-match form.
	badHandles bool
}

// bodies reduces a chain to the rule bodies it holds, which is what the
// assertions compare (the handles are nft's business, not the test's).
func nftBodies(rules []nftRule) []string {
	out := make([]string, len(rules))
	for i, r := range rules {
		out[i] = r.body
	}
	return out
}

// add appends a rule to rules with a fresh handle.
func (f *nftFixture) add(rules []nftRule, body string) []nftRule {
	f.next++
	return append(rules, nftRule{handle: f.next, body: body})
}

// quoteNftRule renders a stored rule body the way `nft list chain` prints it:
// string arguments such as the output interface are quoted. Matching a stored
// unquoted body against this listing is what the production chainHasRule must
// tolerate.
func quoteNftRule(r string) string {
	fields := strings.Fields(r)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "oifname" {
			fields[i+1] = strconv.Quote(fields[i+1])
		}
	}
	return strings.Join(fields, " ")
}

// nftChainListing renders `nft -a list chain ip aiboxd <chain>` output, handle
// comments included.
func nftChainListing(chain string, rules []nftRule) []byte {
	var b strings.Builder
	b.WriteString("table ip aiboxd {\n")
	b.WriteString("\tchain " + chain + " {\n")
	for _, r := range rules {
		b.WriteString("\t\t" + quoteNftRule(r.body) + " # handle " + strconv.Itoa(r.handle) + "\n")
	}
	b.WriteString("\t}\n}\n")
	return []byte(b.String())
}

// textChainListing is the same listing from bare rule bodies, numbered from 1 in
// order, for the fixtures whose rules are not added through the model.
func textChainListing(chain string, bodies []string) []byte {
	rules := make([]nftRule, len(bodies))
	for i, b := range bodies {
		rules[i] = nftRule{handle: i + 1, body: b}
	}
	return nftChainListing(chain, rules)
}

func (f *nftFixture) listing() []byte        { return nftChainListing("postrouting", f.rules) }
func (f *nftFixture) forwardListing() []byte { return nftChainListing("forward", f.forward) }

// nftDelete is the argv `nft delete rule ip aiboxd <chain> handle <N>`; chain
// selects which modelled chain it refers to.
type nftDelete struct {
	chain  string
	handle int
}

// parseNftDelete recognises the handle form and rejects everything else with the
// error nft itself prints, so a body-match delete fails this fixture the way it
// fails nft 1.1.6 instead of quietly doing something plausible.
//
// c.Args excludes the program name, so a handle delete is
// ["delete","rule","ip","aiboxd",<chain>,"handle",<N>] — seven words, with the
// handle last.
func parseNftDelete(c testkit.Cmd) (nftDelete, error) {
	args := c.Args
	handleForm := len(args) == 7 && args[0] == "delete" && args[1] == "rule" &&
		args[2] == "ip" && args[3] == "aiboxd" && args[5] == "handle"
	if !handleForm {
		// The body-match form ends in the rule body rather than a handle.
		return nftDelete{}, errors.New("Error: syntax error, unexpected ip, expecting handle")
	}
	handle, err := strconv.Atoi(args[6])
	if err != nil {
		return nftDelete{}, errors.New("Error: syntax error, unexpected " + args[6] + ", expecting handle")
	}
	return nftDelete{chain: args[4], handle: handle}, nil
}

// remove drops the rule with d's handle, or reports nft's "no such rule".
func removeHandle(rules []nftRule, d nftDelete) ([]nftRule, error) {
	for i, r := range rules {
		if r.handle == d.handle {
			return append(rules[:i], rules[i+1:]...), nil
		}
	}
	return rules, errors.New("nft: Could not process rule: No such file or directory")
}

// nftBackend models the nft frontend: it answers `nft -a list chain` from f and
// applies `nft add rule` and the handle-keyed `nft delete rule` to the named
// chain.
func nftBackend(rec *testkit.Runner, f *nftFixture) {
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.Name != "nft" {
			return nil, errNoOpinion
		}
		joined := strings.Join(c.Args, " ")
		switch {
		case strings.HasPrefix(joined, "-a list chain ip aiboxd postrouting"):
			return f.listing(), nil
		case strings.HasPrefix(joined, "-a list chain ip aiboxd forward"):
			return f.forwardListing(), nil
		case strings.HasPrefix(joined, "add rule ip aiboxd postrouting "):
			f.rules = f.add(f.rules, strings.TrimPrefix(joined, "add rule ip aiboxd postrouting "))
			return nil, nil
		case strings.HasPrefix(joined, "add rule ip aiboxd forward "):
			f.forward = f.add(f.forward, strings.TrimPrefix(joined, "add rule ip aiboxd forward "))
			return nil, nil
		case strings.HasPrefix(joined, "delete rule ip aiboxd "):
			if f.badHandles {
				return nil, errors.New("nft: Could not process rule: No such file or directory")
			}
			d, err := parseNftDelete(c)
			if err != nil {
				return nil, err
			}
			switch d.chain {
			case "postrouting":
				f.rules, err = removeHandle(f.rules, d)
			case "forward":
				f.forward, err = removeHandle(f.forward, d)
			default:
				err = errors.New("nft: Could not process rule: No such file or directory")
			}
			return nil, err
		}
		return nil, errNoOpinion
	}
}

// TestNftAddMasqueradeIsIdempotent pins the nft half of the guard, because a
// change that only fixes iptables leaves every nft-only host exactly as broken.
//
// nft's own semantics make this sharper than iptables': a rule added twice IS
// two rules, there is no deduplication. The fix is the same shape as
// AddForwardAccept already uses — list the chain with -a and skip when the
// body is already there via chainHasRule.
//
// Mutation that reddens this: adding the rule unconditionally, so a second
// Egress appends a second identical masquerade rule.
func TestNftAddMasqueradeIsIdempotent(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	if _, err := egress.Egress(ctx(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	if len(f.rules) != 1 {
		t.Fatalf("the first Egress left %d nft masquerade rules (%v), want 1", len(f.rules), nftBodies(f.rules))
	}

	second := len(rec.Lines())
	if _, err := egress.Egress(ctx(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}
	for _, c := range rec.Calls()[second:] {
		if c.Name == "nft" && strings.HasPrefix(strings.Join(c.Args, " "), "add rule ip aiboxd postrouting") {
			t.Errorf("the second Egress added a duplicate nft masquerade rule: %q", c.Line())
		}
	}
	if len(f.rules) != 1 {
		t.Errorf("after two Egress calls the nft postrouting chain holds %d masquerade rules "+
			"(%v), want 1", len(f.rules), nftBodies(f.rules))
	}
}

// TestNftDelMasqueradeConverges pins the nft teardown.
//
// `nft delete rule` requires a HANDLE (nft 1.x rejects the body form with
// "syntax error, unexpected ip, expecting handle"), and one handle removes
// exactly ONE rule. A chain that carries N copies must be emptied by N
// handle deletes, each read back from `nft -a list chain`, bounded like the
// iptables path.
//
// Mutation that reddens this: the body-match delete (nft rejects it, so nothing
// is removed and the loop exhausts its bound), a single handle delete (which
// leaves N-1), or deleting handle 1 forever.
func TestNftDelMasqueradeConverges(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	egress := egressSliceAdapter(rec, nftBackendOnly)

	att := egressAttachOK(t)
	s := wantSubnetFor(t, att.NetworkID())
	body := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	f.rules = []nftRule{{handle: 4, body: body}, {handle: 7, body: body}}
	before := len(rec.Lines())

	var errs []error
	egress.DetachRule(ctx(), attWithPeer(t, att, vethHostName(att.NetworkID()), s.HostIP), &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	if len(f.rules) != 0 {
		t.Errorf("%d nft masquerade rule(s) survived teardown (%v)", len(f.rules), nftBodies(f.rules))
	}
	after := rec.Lines()[before:]
	for _, handle := range []string{"handle 4", "handle 7"} {
		if findIndex(after, "nft delete rule ip aiboxd postrouting "+handle) < 0 {
			t.Errorf("teardown never emitted `nft delete rule ip aiboxd postrouting %s`:\n  %s",
				handle, strings.Join(after, "\n  "))
		}
	}
	assertNoBodyMatchDelete(t, after)
}

// TestAddMasqueradeBothBackendsUseTheDerivedSubnet pins that the -C probe is
// made against the SAME match as the insert.
//
// A check for a different subnet always answers "absent", so every call inserts
// and the guard is dead code that looks correct.
//
// Mutation that reddens this: probing with the pool or a literal while
// inserting the derived subnet.
func TestAddMasqueradeBothBackendsUseTheDerivedSubnet(t *testing.T) {
	rec := &testkit.Runner{}
	iptablesNatTable(rec)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	egress := egressSliceAdapter(rec, iptablesBackend)
	before := len(rec.Lines())

	if _, err := egress.Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	want := wantedGuestNetwork(t, "sb-1")
	iCheck := findIndex(rec.Lines()[before:], "-C POSTROUTING", want)
	iAdd := findIndex(rec.Lines()[before:], "-A POSTROUTING", want)
	if iCheck < 0 {
		t.Errorf("AddMasquerade never probed `-C POSTROUTING -s %s`; without the check the "+
			"insert stacks a duplicate. Emitted:\n  %s", want,
			strings.Join(rec.Lines()[before:], "\n  "))
	}
	if iAdd < 0 {
		t.Errorf("AddMasquerade never inserted the rule for %s", want)
	}
	if iCheck >= 0 && iAdd >= 0 && !(iCheck < iAdd) {
		t.Errorf("the -C probe (index %d) came at/after the insert (index %d)", iCheck, iAdd)
	}
}
