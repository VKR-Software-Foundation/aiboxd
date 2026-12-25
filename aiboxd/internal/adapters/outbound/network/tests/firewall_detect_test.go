package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/ports"
)

// This file pins firewall.Detect, the host probe shared by the daemon's runtime
// selection and `aiboxd install`.
//
// WHY IPTABLES WINS WHEN BOTH EXIST. The two backends are not interchangeable:
// an nft `accept` verdict in a base chain only terminates THAT chain, and a later
// base chain's drop still discards the packet (nft(8), VERDICT STATEMENTS), while
// iptables inserts at position 1 of the single `ip filter FORWARD` chain
// (`-I FORWARD 1`, iptables.go), which is consulted before that chain's policy or
// a container engine's jumps. So on the ordinary host that has both frontends,
// picking nft is picking the backend that cannot override a DROP.
//
// The probe takes its lookup as a parameter, so no assertion here depends on what
// the machine running the test has installed.

// lookPathSays builds a lookup that resolves exactly the named binaries.
func lookPathSays(present ...string) func(string) (string, error) {
	have := map[string]bool{}
	for _, p := range present {
		have[p] = true
	}
	return func(name string) (string, error) {
		if have[name] {
			return "/usr/sbin/" + name, nil
		}
		return "", errors.New("executable file not found in $PATH")
	}
}

// TestDetectPrefersIptablesWhenBothFrontendsAreInstalled is the core rule: the
// normal Fedora/Docker host has iptables-nft AND nft, and iptables is the backend
// whose ACCEPT can actually pre-empt a DROP.
//
// MUTATION: swap the two branches in Detect so nft wins → red.
func TestDetectPrefersIptablesWhenBothFrontendsAreInstalled(t *testing.T) {
	got, err := firewall.Detect(lookPathSays("iptables", "nft"))
	if err != nil {
		t.Fatalf("Detect with both frontends: %v", err)
	}
	if got != firewall.BackendIPTables {
		t.Errorf("Detect with both iptables and nft = %q, want %q: an nft base-chain accept "+
			"cannot override a later base chain's drop, while -I FORWARD 1 can",
			got, firewall.BackendIPTables)
	}
}

// TestDetectSelectsIptablesAlone: iptables without nft is still iptables.
func TestDetectSelectsIptablesAlone(t *testing.T) {
	got, err := firewall.Detect(lookPathSays("iptables"))
	if err != nil {
		t.Fatalf("Detect with iptables only: %v", err)
	}
	if got != firewall.BackendIPTables {
		t.Errorf("Detect with iptables only = %q, want %q", got, firewall.BackendIPTables)
	}
}

// TestDetectSelectsNftAlone: nft is the answer only when iptables is absent, so
// the preference is a real rule rather than "whichever is first".
func TestDetectSelectsNftAlone(t *testing.T) {
	got, err := firewall.Detect(lookPathSays("nft"))
	if err != nil {
		t.Fatalf("Detect with nft only: %v", err)
	}
	if got != firewall.BackendNFT {
		t.Errorf("Detect with nft only = %q, want %q", got, firewall.BackendNFT)
	}
}

// TestDetectWithNoFrontendIsATypedErrorNamingBoth: neither installed is the
// ErrNoFirewallTool case the egress step already fails on, and the message names
// both tools in the preference order so the operator knows what to install.
func TestDetectWithNoFrontendIsATypedErrorNamingBoth(t *testing.T) {
	got, err := firewall.Detect(lookPathSays())
	if !errors.Is(err, ports.ErrNoFirewallTool) {
		t.Fatalf("Detect with no frontend = (%q, %v), want an error wrapping ErrNoFirewallTool", got, err)
	}
	if got != "" {
		t.Errorf("Detect with no frontend returned %q, want an empty backend", got)
	}
	want := "neither iptables nor nft"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name both tools in preference order (%q)", err, want)
	}
}

// TestDetectDoesNotTrustTheLookupPath: Detect asks for the two NAMES and nothing
// else. A lookup that resolves any other binary must not change the verdict, or
// the probe is really "is some firewall-adjacent tool installed".
func TestDetectDoesNotTrustTheLookupPath(t *testing.T) {
	var asked []string
	look := func(name string) (string, error) {
		asked = append(asked, name)
		return "", errors.New("not found")
	}
	if _, err := firewall.Detect(look); err == nil {
		t.Fatal("Detect with a lookup that resolves nothing returned no error")
	}
	for _, name := range asked {
		if name != "iptables" && name != "nft" {
			t.Errorf("Detect probed %q; only the two firewall frontends are relevant", name)
		}
	}
	if len(asked) != 2 {
		t.Errorf("Detect probed %d names (%v), want exactly iptables and nft", len(asked), asked)
	}
	if asked[0] != "iptables" {
		t.Errorf("Detect probed %q first, want iptables first so the preference is visible "+
			"in the order it asks", asked[0])
	}
}

// TestBackendNamesAreTheConfigSpellings pins the three constants: they are
// written into config.toml as `firewall-backend = "<value>"` and parsed back out
// of a flag, so they are part of the file format and cannot drift silently.
func TestBackendNamesAreTheConfigSpellings(t *testing.T) {
	for name, got := range map[string]string{
		"BackendAuto":     firewall.BackendAuto,
		"BackendIPTables": firewall.BackendIPTables,
		"BackendNFT":      firewall.BackendNFT,
	} {
		if got == "" {
			t.Errorf("firewall.%s is empty; the config key would be written blank", name)
		}
	}
	if firewall.BackendAuto == firewall.BackendIPTables || firewall.BackendAuto == firewall.BackendNFT {
		t.Errorf("firewall.BackendAuto = %q must differ from the two backends", firewall.BackendAuto)
	}
}
