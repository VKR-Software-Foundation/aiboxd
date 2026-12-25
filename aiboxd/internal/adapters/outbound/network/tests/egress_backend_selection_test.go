package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/network/egress"
	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
)

// This file pins the RUNTIME backend selection on Egress: an explicitly
// configured `firewall-backend` wins, an empty or "auto" value probes the host
// through firewall.Detect, and anything else is refused by name.
//
// WHY AN EXPLICIT VALUE EXISTS AT ALL. Detection is the right default, but an
// operator who knows their host (a pure-nft appliance, or a container image with
// only one frontend) must be able to say so without the daemon re-deciding on
// every start, and a typo in that setting must be a loud error rather than a
// silent fall back to the probe.

// egressWithBackend builds an Egress with the given configured backend and a
// pinned lookup, so the selection is observable without touching the host.
//
// The lookup answers "sysctl" whenever it resolves a firewall frontend: the
// forwarding step needs it, and a fixture that modelled a host with a firewall but
// no sysctl would fail on an unrelated step instead of the selection under test.
func egressWithBackend(rec ports.Runner, backend string, present ...string) *egress.Egress {
	look := lookPathSays(present...)
	return &egress.Egress{Runner: rec,
		LookPath: func(name string) (string, error) {
			if name == "sysctl" {
				return "/usr/sbin/sysctl", nil
			}
			return look(name)
		},
		FirewallBackend: backend}
}

// TestEgressHonoursExplicitIptablesBackend: firewall-backend = "iptables" selects
// iptables even on a host that also has nft.
//
// MUTATION: ignore FirewallBackend and always detect → red on a both-frontends
// host only if detection moved; this pins the explicit path independently.
func TestEgressHonoursExplicitIptablesBackend(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())

	if _, err := egressWithBackend(rec, firewall.BackendIPTables, "iptables", "nft").
		Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress with firewall-backend=iptables: %v", err)
	}
	assertOnlyToolUsed(t, rec.Lines()[before:], "iptables")
}

// TestEgressHonoursExplicitNftBackend: firewall-backend = "nft" selects nft even
// on a host that also has iptables, so the operator's choice is not second-guessed
// by the preference order.
func TestEgressHonoursExplicitNftBackend(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())

	if _, err := egressWithBackend(rec, firewall.BackendNFT, "iptables", "nft").
		Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress with firewall-backend=nft: %v", err)
	}
	assertOnlyToolUsed(t, rec.Lines()[before:], "nft")
}

// TestEgressExplicitBackendMustBeInstalled: naming a backend the host does not
// have is an error naming that tool, not a silent switch to the other one. A
// sandbox wired by a different tool than the operator configured is a policy
// change nobody asked for.
func TestEgressExplicitBackendMustBeInstalled(t *testing.T) {
	for _, tc := range []struct {
		backend string
		present []string
		want    string
	}{
		{backend: firewall.BackendIPTables, present: []string{"nft"}, want: "iptables"},
		{backend: firewall.BackendNFT, present: []string{"iptables"}, want: "nft"},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			rec := &testkit.Runner{}
			before := len(rec.Lines())
			_, err := egressWithBackend(rec, tc.backend, tc.present...).Egress(ctx(), egressAttachOK(t))
			if !errors.Is(err, ports.ErrNoFirewallTool) {
				t.Fatalf("Egress with firewall-backend=%s on a host without it = %v, want ErrNoFirewallTool",
					tc.backend, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name the missing %s", err, tc.want)
			}
			if got := rec.Lines()[before:]; len(got) != 0 {
				t.Errorf("Egress touched the host before failing:\n  %s", strings.Join(got, "\n  "))
			}
		})
	}
}

// TestEgressAutoAndEmptyProbeTheHost: "auto" and "" both mean "ask the host", and
// the answer is iptables whenever it exists. The empty value is the zero field, so
// a caller that never set it still gets the probed behaviour rather than a
// silent no-op.
func TestEgressAutoAndEmptyProbeTheHost(t *testing.T) {
	for _, backend := range []string{"", firewall.BackendAuto} {
		name := backend
		if name == "" {
			name = "empty"
		}
		t.Run(name, func(t *testing.T) {
			rec := &testkit.Runner{}
			testkit.UplinkTo(rec)
			testkit.ProxyARPAnswers(rec, "1")
			before := len(rec.Lines())
			if _, err := egressWithBackend(rec, backend, "iptables", "nft").
				Egress(ctx(), egressAttachOK(t)); err != nil {
				t.Fatalf("Egress with firewall-backend=%q: %v", backend, err)
			}
			assertOnlyToolUsed(t, rec.Lines()[before:], "iptables")
		})
	}
}

// TestEgressAutoFallsBackToNftWhenIptablesIsAbsent: the probe's other half. This
// duplicates the nft-only host case deliberately, because it is the case the
// preference rule must NOT break.
func TestEgressAutoFallsBackToNftWhenIptablesIsAbsent(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())
	if _, err := egressWithBackend(rec, firewall.BackendAuto, "nft").
		Egress(ctx(), egressAttachOK(t)); err != nil {
		t.Fatalf("Egress with firewall-backend=auto on an nft-only host: %v", err)
	}
	assertOnlyToolUsed(t, rec.Lines()[before:], "nft")
}

// TestEgressRejectsAnUnknownBackendByName: a typo in the setting is refused with
// the accepted values listed, and it is refused BEFORE the host is touched — the
// alternative is a daemon that quietly runs whatever the probe finds.
func TestEgressRejectsAnUnknownBackendByName(t *testing.T) {
	rec := &testkit.Runner{}
	before := len(rec.Lines())
	_, err := egressWithBackend(rec, "netfilter", "iptables", "nft").Egress(ctx(), egressAttachOK(t))
	if err == nil {
		t.Fatal("Egress with firewall-backend=netfilter returned no error")
	}
	for _, want := range []string{"netfilter", firewall.BackendAuto, firewall.BackendIPTables, firewall.BackendNFT} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q; the operator has to see the accepted values", err, want)
		}
	}
	if got := rec.Lines()[before:]; len(got) != 0 {
		t.Errorf("Egress touched the host with an unknown backend:\n  %s", strings.Join(got, "\n  "))
	}
}

// TestEgressPinnedFirewallStillWins: the Firewall field is the test seam the whole
// slice's suite depends on, so it must keep winning over the configured backend.
//
// MUTATION: check FirewallBackend before Firewall → every fixture that pins a
// tool stops being used.
func TestEgressPinnedFirewallStillWins(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	att := egressAttachOK(t)
	before := len(rec.Lines())
	// A pinned tool whose Name matches nothing on the host: any attempt to
	// resolve a backend from the lookup would fail instead.
	eg := &egress.Egress{
		Runner: rec,
		LookPath: func(name string) (string, error) {
			if name == "sysctl" {
				return "/usr/sbin/sysctl", nil
			}
			return "", errors.New("not found")
		},
		FirewallBackend: firewall.BackendAuto,
		Firewall:        iptablesTool(),
	}
	if _, err := eg.Egress(ctx(), att); err != nil {
		t.Fatalf("Egress with a pinned Firewall and an empty host: %v", err)
	}
	if got := rec.Lines()[before:]; len(got) == 0 {
		t.Fatal("Egress with a pinned Firewall emitted nothing")
	}
}

// assertOnlyToolUsed fails if any recorded line ran a firewall binary other than
// want. It reports the offending line so the failure shows the whole selection,
// not just the mismatch.
func assertOnlyToolUsed(t *testing.T, lines []string, want string) {
	t.Helper()
	other := "nft"
	if want == "nft" {
		other = "iptables"
	}
	saw := false
	for _, l := range lines {
		if strings.HasPrefix(l, want+" ") {
			saw = true
		}
		if strings.HasPrefix(l, other+" ") {
			t.Errorf("Egress used %s on a host where %s was selected: %s", other, want, l)
		}
	}
	if !saw {
		t.Errorf("Egress emitted no %s command; emitted:\n  %s", want, strings.Join(lines, "\n  "))
	}
}
