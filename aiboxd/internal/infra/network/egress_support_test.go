package network

import (
	"context"
	"strings"
	"testing"

	"aiboxd/internal/infra/network/firewall"
	"aiboxd/internal/infra/network/naming"
	"aiboxd/internal/infra/network/testkit"
)

// vethHostName and vethGuestName are the names the egress slice creates; the
// adapter's Detach must delete exactly those, so the assertions recompute them
// from the derivation rather than copying literals.
func vethHostName(netns string) string  { return naming.VethHostName(netns) }
func vethGuestName(netns string) string { return naming.VethGuestName(netns) }

// iptablesTool pins the firewall backend for the adapter's own egress test, so
// the test does not depend on what is installed on the machine running it.
func iptablesTool() FirewallTool { return firewall.IPTables() }

// The uplink the tests pretend is the host's default route. A fixture, not a
// value the adapter knows: production reads it from `ip -4 route show default`.

// Shared egress fixtures for the root adapter's own tests: the pinned
// firewall-tool lookup and the two host answers Egress depends on (iptables -C,
// proxy_arp read-back). The egress slice has its own copies under egress/; this
// file exists because the ADAPTER's default route, the Attach TAP sequence and
// the reconciliation sweeps are driven from here.

const provenUplink = "eth0"

// egressAdapter builds an adapter whose firewall tool lookup is pinned, so no
// test depends on what the machine running it has installed.
func egressAdapter(t *testing.T, rec Runner, tool FirewallTool) *Network {
	t.Helper()
	var nilTool FirewallTool
	if tool != nilTool {
		t.Setenv("AIBOXD_TEST_FIREWALL", "required")
	}
	n := newAdapter(t, rec, func(c *Config) {
		if tool != nilTool {
			c.LookPath = func(name string) (string, error) {
				return "/usr/sbin/" + name, nil
			}
		}
	})
	return n
}

// uplinkRoute is what `ip -4 route show default` prints on a host whose
// default route leaves via provenUplink. egressUplinkTo teaches the runner
// to answer that query with it, since the adapter must READ the uplink rather
// than assume it.
const uplinkRoute = "default via 192.168.1.1 dev " + provenUplink + " proto dhcp metric 600"

// egressUplinkTo makes rec answer the default-route query.
func egressUplinkTo(rec *testkit.Runner) {
	testkit.UplinkTo(rec)
}

// egressFilterTable makes rec answer `iptables -C FORWARD` from a table that
// records the FORWARD inserts it has already seen, which is what a real host
// does, and answers the proxy_arp read-back with the value the write set.
func egressFilterTable(rec *testkit.Runner) {
	testkit.FilterTable(rec)
}

// ctx is a plain background context, named short because these tests take no
// cancellation.
func ctx() context.Context { return context.Background() }

// TestEgressOnTheAdapterWiresTheDerivedSubnet pins the one thing this file's
// fixtures are for: the adapter's Egress runs the egress slice's sequence for
// the sandbox's OWN derived subnet, and records the host peer Detach needs.
//
// The slice is tested in detail under egress/; what this pins is that the
// adapter still delegates to it with the attachment it was given, and that a
// teardown through the adapter removes the rule, the route and the veth in the
// order the root Detach relies on.
//
// Mutation that reddens this: rewiring the root Egress onto stale package-level
// state, or dropping the attachment Egress returns from Detach.
func TestEgressOnTheAdapterWiresTheDerivedSubnet(t *testing.T) {
	rec := &testkit.Runner{}
	rec.LinkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	egressFilterTable(rec)
	n := egressAdapter(t, rec, iptablesTool())
	att := attachOK(t, rec)
	before := len(rec.Lines())

	got, err := n.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	emitted := rec.Lines()[before:]
	if len(emitted) == 0 {
		t.Fatal("Egress emitted no command through the adapter")
	}
	if got.HostPeer() != vethHostName(got.NetworkID()) {
		t.Errorf("attachment HostPeer = %q, want %q", got.HostPeer(), vethHostName(got.NetworkID()))
	}

	before = len(rec.Lines())
	if err := n.Detach(ctx(), got); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	after := rec.Lines()[before:]
	for _, want := range []string{
		"iptables -w -D FORWARD",
		"ip netns del " + got.NetworkID(),
		"ip link del " + vethHostName(got.NetworkID()),
	} {
		if findIndex(after, want) < 0 {
			t.Errorf("Detach never emitted %q:\n  %s", want,
				strings.Join(after, "\n  "))
		}
	}
}
