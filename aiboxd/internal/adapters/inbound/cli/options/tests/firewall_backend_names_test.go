package tests

import (
	"flag"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options/flags"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/adapters/outbound/network/firewall"
)

// TestFirewallBackendNamesAgree pins the one duplication the `firewall-backend`
// setting cannot avoid.
//
// The strings are part of the file format and are accepted from a flag, so the
// options layer and the firewall slice must spell them identically. They are
// copied rather than imported because the options leaf names no outbound adapter
// (options/tests/imports_test.go holds that allow-list CLOSED), so nothing in the
// build would catch a divergence: a renamed constant in firewall would keep
// compiling while every config.toml and -firewall-backend value written by the
// CLI had silently stopped matching. This test is that missing link, and it is
// the named pin both comments cite.
func TestFirewallBackendNamesAgree(t *testing.T) {
	// What -firewall-backend falls back to when neither the config file nor the
	// environment names a value.
	if got, want := model.FirewallBackendDefault, firewall.BackendAuto; got != want {
		t.Errorf("model.FirewallBackendDefault = %q, firewall.BackendAuto = %q: the CLI default "+
			"and the file-format value must be one spelling", got, want)
	}
	// The registered flag's default is the shared constant, so "no flag, no env,
	// no config file" resolves to the spelling firewall.Detect's caller reads as
	// "probe" rather than to the zero string.
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	o := flags.RegisterFlags(fs)
	if got, want := fs.Lookup("firewall-backend").DefValue, firewall.BackendAuto; got != want {
		t.Errorf("-firewall-backend default = %q, want %q", got, want)
	}
	if got, want := o.FirewallBackend, firewall.BackendAuto; got != want {
		t.Errorf("model.Options.FirewallBackend after registration = %q, want %q", got, want)
	}
	// The two concrete frontends: the values egress.firewallTool switches on and
	// install writes into config.toml.
	for _, tc := range []struct {
		name string
		got  string
		want string
	}{
		{name: "auto", got: firewall.BackendAuto, want: "auto"},
		{name: "iptables", got: firewall.BackendIPTables, want: "iptables"},
		{name: "nft", got: firewall.BackendNFT, want: "nft"},
	} {
		if tc.got != tc.want {
			t.Errorf("firewall backend %s is spelled %q, want %q: the spelling is written "+
				"into config.toml and parsed from -firewall-backend", tc.name, tc.got, tc.want)
		}
	}
}
