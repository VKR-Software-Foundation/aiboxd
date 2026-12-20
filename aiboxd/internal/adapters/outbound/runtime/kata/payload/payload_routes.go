package payload

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/sandbox/model"
	"fmt"
	"net"
)

// hostAddress returns the host side of the guest's prefix: the only reachable
// next hop. This mirrors the TAP configuration
//
//	ip addr add 10.0.0.1/30 dev tap0
//
// with the guest at 10.0.0.2. A /30 has exactly two usable addresses, so the
// host is the network base + 1 and the guest is base + 2. The host is therefore
// not derivable from the guest by a fixed offset or a bit flip in general: for
// 10.0.0.2/30 the host is 10.0.0.1 (guest minus one), while a guest at
// 10.0.0.1/30 would put the host at 10.0.0.2. Deriving from the network base
// is correct for both.
//
// Any other prefix is an error, never an empty string. No other prefix has a
// single unambiguous "other end" for a point-to-point TAP pair, so none is
// invented; and an empty gateway is worse than a refusal, because kata-agent
// parses the gateway with IpAddr::from_str and would fail inside the guest,
// far from the cause.
func hostAddress(att model.Attachment) (string, error) {
	v4 := net.ParseIP(att.IP()).To4()
	if v4 == nil {
		return "", fmt.Errorf("cannot derive the host gateway for guest IP %q: not an IPv4 "+
			"address", att.IP())
	}
	if att.PrefixLen() != 30 {
		return "", fmt.Errorf("unsupported guest prefix /%d for %q: only /30 is supported, "+
			"because a point-to-point TAP pair needs exactly one unambiguous "+
			"other end (kata-agent parses the route Gateway with IpAddr::from_str, so an "+
			"empty or invented gateway fails inside the guest)", att.PrefixLen(), att.IP())
	}
	network := v4.Mask(net.CIDRMask(30, 32))
	host := make(net.IP, len(network))
	copy(host, network)
	host[3]++
	return host.String(), nil
}

// UpdateRoutes builds the default-route request. The guest has exactly one
// reachable next hop, the host side of its /30.
//
// It returns an error rather than a request with an empty Gateway: a default
// route with no gateway is not a route, and the guest-side parse error names
// nothing the caller can act on.
func UpdateRoutes(att model.Attachment) (*agentgrpc.UpdateRoutesRequest, error) {
	gateway, err := hostAddress(att)
	if err != nil {
		return nil, fmt.Errorf("build default route: %w", err)
	}
	return &agentgrpc.UpdateRoutesRequest{
		Routes: &agentgrpc.Routes{Routes: []*protocols.Route{{
			Dest:    "0.0.0.0/0",
			Gateway: gateway,
			Device:  guestIfname,
			Family:  protocols.IPFamily_v4,
		}}},
	}, nil
}
