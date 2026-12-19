package main

import (
	"context"
	"fmt"
	"net"

	tptypes "kata-agent-probe/internal/kata/protocols"
	agentgrpc "kata-agent-probe/internal/kata/protocols/grpc"
)

// networker is the slice of AgentService configureNetwork needs, so the
// ordering rules are testable without a live agent.
type networker interface {
	UpdateInterface(context.Context, *agentgrpc.UpdateInterfaceRequest) (*tptypes.Interface, error)
	UpdateRoutes(context.Context, *agentgrpc.UpdateRoutesRequest) (*agentgrpc.Routes, error)
}

// configureNetwork pushes the guest NIC addressing after CreateSandbox.
// CreateSandboxRequest carries no Interfaces/Routes field
// (agent.pb.go:2015-2037, for grpc 1.32.0); the agent exposes them as the
// separate UpdateInterface and UpdateRoutes RPCs (agent_ttrpc.pb.go:31-32).
//
// Order matters: `ip route add default via 10.0.0.1` is meaningless until
// eth0 has an address, so the interface goes first and a failure aborts.
func configureNetwork(ctx context.Context, n networker, enabled bool, guestMAC string) error {
	if !enabled {
		return nil
	}
	// kata-agent parses Interface.HwAddr as a MAC inside the RPC. Validate it
	// here so a mistake reports itself instead of coming back as an agent-side
	// anyhow backtrace ("Failed to parse MAC address: tap0").
	if _, err := net.ParseMAC(guestMAC); err != nil {
		return fmt.Errorf("invalid guest MAC %q: expected 6 colon-separated hex octets: %w", guestMAC, err)
	}
	net := defaultGuestNetwork(guestMAC)

	// Same reasoning for the address half: kata-agent parses Address with
	// IpAddr::from_str and Mask with str::parse::<u8>, so a "/30" suffix or a
	// dotted netmask comes back as `update interface: invalid IP address
	// syntax`. Build the payload from validated values only.
	iface, err := net.guestInterface()
	if err != nil {
		return err
	}

	updated, err := n.UpdateInterface(ctx, &agentgrpc.UpdateInterfaceRequest{
		Interface: iface,
	})
	if err != nil {
		return err
	}
	// The RPC answer is the agent's own view of the link it just configured.
	// Print it before UpdateRoutes so a later failure still carries the state
	// that was actually applied.
	printGuestInterfaceReply(updated)

	if _, err := n.UpdateRoutes(ctx, &agentgrpc.UpdateRoutesRequest{
		Routes: &agentgrpc.Routes{Routes: []*tptypes.Route{net.guestRoute()}},
	}); err != nil {
		return err
	}
	return nil
}
