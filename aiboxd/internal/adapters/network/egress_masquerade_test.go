package network

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// LIMITATION, as in the other egress files: every assertion here is on the ARGV
// the firewall tools emit, through the recorder seam. None of them proves a
// rule is enforced; they prove the command sequence converges on "exactly one
// MASQUERADE rule for this sandbox's subnet".
//
// The defect: AddMasquerade was a bare `-A POSTROUTING ... -j MASQUERADE`, while
// AddForwardAccept a few lines below checks with `-C` first. A live host
// therefore showed two rules for one subnet:
//
//	ip saddr 10.0.0.0/30 oifname "wlp5s0" masquerade   (37 pkts)
//	ip saddr 10.0.0.0/30 oifname "wlp5s0" masquerade   (0 pkts)
//
// The second is the duplicate: only one copy ever matches, and whichever
// teardown ran last removed one, leaving the other behind for the life of the
// host.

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
func iptablesNatTable(rec *recorder) *fakeNatTable {
	nat := &fakeNatTable{}
	inner := rec.respond
	rec.respond = func(c cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.name != "iptables" || len(c.args) < 4 || c.args[1] != "-t" || c.args[2] != "nat" {
			return nil, errNoOpinion
		}
		key, ok := natspec(c.args)
		if !ok {
			return nil, errNoOpinion
		}
		switch c.args[3] {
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
	rec := &recorder{}
	nat := iptablesNatTable(rec)
	rec.linkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	egressFilterTable(rec)
	n := egressAdapter(t, rec, iptables{})

	att := attachOK(t, rec)
	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	firstCount := len(nat.rules)
	if firstCount != 1 {
		t.Fatalf("the first Egress left %d MASQUERADE rules (%v), want 1", firstCount, nat.rules)
	}

	second := len(rec.lines())
	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}

	for _, c := range rec.calls()[second:] {
		if c.name == "iptables" && strings.Contains(c.line(), "-A POSTROUTING") {
			t.Errorf("the second Egress appended the MASQUERADE rule again: %q; the desired "+
				"end state is one rule, and a duplicate is a rule that never matches while "+
				"surviving a single teardown delete", c.line())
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
	rec := &recorder{}
	nat := iptablesNatTable(rec)
	rec.linkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	egressFilterTable(rec)
	n := egressAdapter(t, rec, iptables{})

	before := len(rec.lines())
	if _, err := n.Egress(context.Background(), attachOK(t, rec)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if findIndex(rec.lines()[before:], "-A POSTROUTING") < 0 {
		t.Errorf("Egress emitted no `-A POSTROUTING` on an empty nat table; the -C guard "+
			"swallowed the insert. Emitted:\n  %s",
			strings.Join(rec.lines()[before:], "\n  "))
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
	rec := &recorder{}
	nat := iptablesNatTable(rec)
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	n := egressAdapter(t, rec, iptables{})

	// The key natspec produces is the whole match body, leading -s included, so
	// it is built here exactly as the argv spells it — no extra prefix.
	want := "-s " + wantedGuestNetwork(t, "sb-1") + " -o " + provenUplink + " -j MASQUERADE"
	// Two copies, as a host that ran the pre-guard Egress twice shows.
	nat.add(want)
	nat.add(want)

	if err := n.Detach(context.Background(), attWithPeer(att, vethHostName(att.NetworkID), wantSubnetFor(t, att.NetworkID).HostIP)); err != nil {
		t.Fatalf("Detach: %v", err)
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
	rec := &recorder{}
	rec.linkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	n := egressAdapter(t, rec, iptables{})
	att := attachOK(t, rec)
	s := wantSubnetFor(t, att.NetworkID)

	// A table that NEVER reports the rule gone: every -D succeeds, every -C
	// says present. Only a bound terminates this.
	deletes := 0
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		// Detach reads the uplink before it can name the rule to delete, so
		// that query has to be answered here too: this fixture REPLACES
		// respond rather than chaining, and without the uplink detachRule
		// returns before ever probing the rule (0 deletes, and a comment
		// claiming "every -C says present" that the fixture never reached).
		if c.name == "ip" && hasPrefixArgs(c.args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if c.name != "iptables" {
			return nil, errNoOpinion
		}
		if _, ok := natspec(c.args); ok {
			switch c.args[3] {
			case "-C":
				return nil, nil
			case "-D":
				deletes++
				return nil, nil
			}
		}
		return nil, errNoOpinion
	}

	done := make(chan error, 1)
	go func() {
		done <- n.Detach(context.Background(), attWithPeer(att, vethHostName(att.NetworkID), s.HostIP))
	}()
	if err := <-done; err == nil {
		t.Error("Detach reported success on a firewall that never confirms the rule is gone; " +
			"the caller cannot tell a converged delete from a stuck one")
	}
	if deletes > masqueradeDeleteCap {
		t.Errorf("Detach emitted %d MASQUERADE deletes, more than the cap %d", deletes, masqueradeDeleteCap)
	}
	if deletes == 0 {
		t.Error("Detach emitted no MASQUERADE delete at all")
	}
}

// nftFixture models the nft backend's `ip aiboxd postrouting` chain listing
// and delete. nft deletes by rule body (one copy per command), and the listing
// carries handles, so the model is a multiset keyed by the rule body the way
// the real listing shows it.
type nftFixture struct {
	rules []string
}

func (f *nftFixture) listing() []byte {
	var b strings.Builder
	for i, r := range f.rules {
		b.WriteString("\t\tlimit rate 1/second\n")
		b.WriteString("\t\tcomment \"sandbox-" + itoa(i) + "\"\n")
		b.WriteString("\t\t" + r + " comment \"handle " + itoa(i+1) + "\"\n")
	}
	return []byte(b.String())
}

// nftBackend teaches rec to answer `nft -a list chain ip aiboxd postrouting`
// from f and to apply `nft delete rule` and `nft add rule` to it.
func nftBackend(rec *recorder, f *nftFixture) {
	inner := rec.respond
	rec.respond = func(c cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.name != "nft" {
			return nil, errNoOpinion
		}
		joined := strings.Join(c.args, " ")
		switch {
		case strings.HasPrefix(joined, "-a list chain ip aiboxd postrouting"):
			return f.listing(), nil
		case strings.HasPrefix(joined, "add rule ip aiboxd postrouting "):
			f.rules = append(f.rules, strings.TrimPrefix(joined, "add rule ip aiboxd postrouting "))
			return nil, nil
		case strings.HasPrefix(joined, "delete rule ip aiboxd postrouting "):
			body := strings.TrimPrefix(joined, "delete rule ip aiboxd postrouting ")
			for i, r := range f.rules {
				if r == body {
					f.rules = append(f.rules[:i], f.rules[i+1:]...)
					return nil, nil
				}
			}
			return nil, errors.New("nft: Could not process rule: No such file or directory")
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
	rec := &recorder{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.linkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	proxyARPAnswers(rec, "1")
	n := newAdapter(t, rec, func(c *Config) {
		c.LookPath = func(name string) (string, error) {
			if name == "nft" || name == "sysctl" {
				return "/usr/sbin/" + name, nil
			}
			return "", errors.New("not found")
		}
	})

	att := attachOK(t, rec)
	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	if len(f.rules) != 1 {
		t.Fatalf("the first Egress left %d nft masquerade rules (%v), want 1", len(f.rules), f.rules)
	}

	second := len(rec.lines())
	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}
	for _, c := range rec.calls()[second:] {
		if c.name == "nft" && strings.HasPrefix(strings.Join(c.args, " "), "add rule ip aiboxd postrouting") {
			t.Errorf("the second Egress added a duplicate nft masquerade rule: %q", c.line())
		}
	}
	if len(f.rules) != 1 {
		t.Errorf("after two Egress calls the nft postrouting chain holds %d masquerade rules "+
			"(%v), want 1", len(f.rules), f.rules)
	}
}

// TestNftDelMasqueradeConverges pins the nft teardown.
//
// `nft delete rule <body>` removes ONE copy. A chain that carries N copies must
// be emptied by N deletes, bounded like the iptables path.
//
// Mutation that reddens this: a single `nft delete rule`, which leaves N-1.
func TestNftDelMasqueradeConverges(t *testing.T) {
	rec := &recorder{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.linkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	n := newAdapter(t, rec, func(c *Config) {
		c.LookPath = func(name string) (string, error) {
			if name == "nft" || name == "sysctl" {
				return "/usr/sbin/" + name, nil
			}
			return "", errors.New("not found")
		}
	})

	att := attachOK(t, rec)
	s := wantSubnetFor(t, att.NetworkID)
	body := "ip saddr " + guestNetworkOf(t, s.GuestIP) + " oifname " + provenUplink + " masquerade"
	f.rules = []string{body, body}

	if err := n.Detach(context.Background(), attWithPeer(att, vethHostName(att.NetworkID), s.HostIP)); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if len(f.rules) != 0 {
		t.Errorf("%d nft masquerade rule(s) survived teardown (%v)", len(f.rules), f.rules)
	}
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
	rec := &recorder{}
	iptablesNatTable(rec)
	rec.linkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	egressFilterTable(rec)
	n := egressAdapter(t, rec, iptables{})
	before := len(rec.lines())

	if _, err := n.Egress(context.Background(), attachOK(t, rec)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	want := wantedGuestNetwork(t, "sb-1")
	iCheck := findIndex(rec.lines()[before:], "-C POSTROUTING", want)
	iAdd := findIndex(rec.lines()[before:], "-A POSTROUTING", want)
	if iCheck < 0 {
		t.Errorf("AddMasquerade never probed `-C POSTROUTING -s %s`; without the check the "+
			"insert stacks a duplicate. Emitted:\n  %s", want,
			strings.Join(rec.lines()[before:], "\n  "))
	}
	if iAdd < 0 {
		t.Errorf("AddMasquerade never inserted the rule for %s", want)
	}
	if iCheck >= 0 && iAdd >= 0 && !(iCheck < iAdd) {
		t.Errorf("the -C probe (index %d) came at/after the insert (index %d)", iCheck, iAdd)
	}
}

// attWithPeer returns att with the host peer recorded, which is the shape a
// Detach is handed for a sandbox that got egress.
func attWithPeer(att portsAttachment, veth, ip string) portsAttachment {
	att.HostPeer = veth
	att.HostPeerIP = ip
	return att
}
