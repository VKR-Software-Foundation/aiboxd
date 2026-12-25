package firewall

import (
	"fmt"

	"aiboxd/internal/adapters/outbound/network/ports"
)

// This file answers ONE question: which of the two frontends this host should be
// driven through. It is the shared probe — the egress step calls it for the
// `auto` default and `aiboxd install` calls it to write the answer into
// config.toml — so the daemon and the installer cannot disagree about a host.

// The three values of the `firewall-backend` setting. They are written into
// config.toml and parsed back out of a flag, so they are part of the file format.
const (
	// BackendAuto probes the host at egress time. It is the default: a fresh
	// install writes the detected value, and auto covers the case where the
	// frontends change after the install.
	BackendAuto = "auto"
	// BackendIPTables drives iptables(8).
	BackendIPTables = "iptables"
	// BackendNFT drives nft(8).
	BackendNFT = "nft"
)

// Detect returns the firewall backend this host should use.
//
// iptables wins when both frontends are installed: its `-I FORWARD 1` inserts at
// position 1 of the single `ip filter FORWARD` chain, ahead of that chain's DROP
// policy and a container engine's jumps into it. An nft `accept` verdict does not
// have that property — it terminates only the base chain it appears in, and
// evaluation continues in the next base chain at the hook, where a drop still
// discards the packet (nft(8), VERDICT STATEMENTS). Both frontends present is the
// ordinary host (iptables-nft ships beside nft), so preferring nft there is
// preferring the backend that cannot override a DROP.
//
// nft is chosen only when iptables is absent, and neither present is
// ErrNoFirewallTool naming both. Setting firewall-backend to "nft" explicitly
// therefore INHERITS the nftables limitation described above: the accept cannot
// override a later base chain's drop, so a host policy that drops forwarded
// traffic still needs its own rule. That limitation is the whole reason the
// preference above exists; a pinned `nft` is honoured as the operator's call, not
// as a claim that the backend is equivalent.
//
// The lookup is a parameter rather than
// exec.LookPath so both callers use their own seam and no test depends on what
// the machine running it has installed.
func Detect(lookPath func(string) (string, error)) (string, error) {
	for _, name := range []string{BackendIPTables, BackendNFT} {
		if _, err := lookPath(name); err == nil {
			return name, nil
		}
	}
	return "", fmt.Errorf("%w: neither %s nor %s is installed; the sandbox cannot reach "+
		"the internet without NAT, so this is a host configuration error rather than a "+
		"sandbox one", ports.ErrNoFirewallTool, BackendIPTables, BackendNFT)
}
