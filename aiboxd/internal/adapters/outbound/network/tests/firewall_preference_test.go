package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
)

// TestEgressPrefersNftWhenBothToolsAreInstalled pins the default firewall
// selection: nft (and therefore the nft backend) wins when both nft and
// iptables exist, so a host with iptables-nft does not fall back to legacy
// iptables. Deterministic: no host probe ordering.
func TestEgressPrefersNftWhenBothToolsAreInstalled(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())

	if _, err := egressSliceAdapter(rec, bothBackends).Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	var sawNft bool
	for _, c := range rec.Calls()[before:] {
		switch c.Name {
		case "nft":
			sawNft = true
		case "iptables":
			t.Errorf("Egress used iptables on a host that has nft: %s", c.Line())
		}
	}
	if !sawNft {
		t.Errorf("Egress emitted no nft command on a host with both tools:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
}

// TestEgressFallsBackToIptablesWhenNftIsAbsent pins the fallback: only when
// nft is not on PATH is iptables selected.
func TestEgressFallsBackToIptablesWhenNftIsAbsent(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())

	if _, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	var sawIptables bool
	for _, c := range rec.Calls()[before:] {
		switch c.Name {
		case "iptables":
			sawIptables = true
		case "nft":
			t.Errorf("Egress used nft on an iptables-only host: %s", c.Line())
		}
	}
	if !sawIptables {
		t.Errorf("Egress emitted no iptables command on an iptables-only host:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
}

// TestNoFirewallToolErrorNamesBothInPreferenceOrder pins the error text: the
// operator sees the preferred tool first (nft, then iptables).
func TestNoFirewallToolErrorNamesBothInPreferenceOrder(t *testing.T) {
	rec := &testkit.Runner{}
	_, err := egressSliceAdapter(rec, noBackend).Egress(ctx(), egressAttachOK(t))
	if !errors.Is(err, ports.ErrNoFirewallTool) {
		t.Fatalf("Egress with no firewall tool = %v, want ErrNoFirewallTool", err)
	}
	want := "neither nft nor iptables"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the tools in preference order (%q)", err, want)
	}
}
