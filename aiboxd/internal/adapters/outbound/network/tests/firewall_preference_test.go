package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
)

// TestEgressPrefersIptablesWhenBothToolsAreInstalled pins the default firewall
// selection: iptables wins when both nft and iptables exist.
//
// WHY IPTABLES AND NOT NFT. Both frontends installed is the ordinary host (a
// Fedora box with iptables-nft and nft, a container engine's own DROP chains at
// priority 0 in `ip filter FORWARD`). The iptables backend inserts at position 1
// of that single chain (`-I FORWARD 1`, iptables.go), so its ACCEPT is consulted
// before the policy and the engine's jumps. The nft backend accepts in its own
// base chain, and an nft accept terminates THAT chain only: a later base chain's
// drop still discards the packet (nft(8), VERDICT STATEMENTS). Picking nft on such
// a host installs rules that read correctly and pass nothing.
//
// Deterministic: no host probe ordering, the lookup is pinned by bothBackends.
func TestEgressPrefersIptablesWhenBothToolsAreInstalled(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())

	if _, err := egressSliceAdapter(rec, bothBackends).Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	var sawIptables bool
	for _, c := range rec.Calls()[before:] {
		switch c.Name {
		case "iptables":
			sawIptables = true
		case "nft":
			t.Errorf("Egress used nft on a host that also has iptables: %s. An nft "+
				"base-chain accept cannot override a later base chain's drop, so this "+
				"selects the backend that cannot pre-empt a DROP policy", c.Line())
		}
	}
	if !sawIptables {
		t.Errorf("Egress emitted no iptables command on a host with both tools:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
}

// TestEgressFallsBackToNftWhenIptablesIsAbsent pins the fallback: only when
// iptables is not on PATH is nft selected.
func TestEgressFallsBackToNftWhenIptablesIsAbsent(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())

	if _, err := egressSliceAdapter(rec, nftBackendOnly).Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	var sawNft bool
	for _, c := range rec.Calls()[before:] {
		switch c.Name {
		case "nft":
			sawNft = true
		case "iptables":
			t.Errorf("Egress used iptables on an nft-only host: %s", c.Line())
		}
	}
	if !sawNft {
		t.Errorf("Egress emitted no nft command on an nft-only host:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
}

// TestNoFirewallToolErrorNamesBothInPreferenceOrder pins the error text: the
// operator sees the preferred tool first (iptables, then nft).
func TestNoFirewallToolErrorNamesBothInPreferenceOrder(t *testing.T) {
	rec := &testkit.Runner{}
	_, err := egressSliceAdapter(rec, noBackend).Egress(ctx(), egressAttachOK(t))
	if !errors.Is(err, ports.ErrNoFirewallTool) {
		t.Fatalf("Egress with no firewall tool = %v, want ErrNoFirewallTool", err)
	}
	want := "neither iptables nor nft"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the tools in preference order (%q)", err, want)
	}
}
