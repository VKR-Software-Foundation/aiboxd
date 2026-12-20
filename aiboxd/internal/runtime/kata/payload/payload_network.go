package payload

import (
	"aiboxd/internal/runtime/kata/protocols"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/sandbox/model"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// guestIfname is the guest-side netdev name for this single-NIC design. It is
// both the rename target (Interface.Name) and the route's Device.
const guestIfname = "eth0"

// guestMTU is the MTU the guest NIC is told to use.
//
// It is a constant, not a parameter, because kata-agent has no notion of an
// absent MTU: src/agent/src/netlink.rs Handle::update_interface builds its
// LinkSetRequest with `.mtu(iface.mtu as _)` unconditionally, so a zero goes to
// the kernel as IFLA_MTU 0 and comes back as
//
//	Failure in LinkSetRequest for interface eth0: Received a netlink error
//	message Invalid argument (os error 22)
//
// Kata's own runtime sends the host device MTU (1500 for a default ethernet
// device) in src/runtime/virtcontainers/network.go generateVCNetworkStructures.
// Making it a constant is the "zero must be impossible to construct" guard:
// there is no argument through which a caller could pass 0.
const guestMTU uint64 = 1500

// guestNameserverLoopback is the network no guest nameserver may be in.
//
// A resolver in 127.0.0.0/8 is reachable only through the interface that owns
// the address, and every sandbox gets its own network namespace with its own
// loopback: 127.0.0.53 (systemd-resolved's stub) is the host's resolver and
// nothing at all inside the sandbox. The concrete symptom is
// `wget: bad address 'httpbin.org'` in a guest that looks correctly configured.
//
// The CHECK that refuses it lives where the addresses are chosen
// (cmd/aiboxd), because only that code can raise its voice at startup with
// the flag named. Nothing here filters silently: a filtered list would reach the
// guest as "no resolver", which is the same failure with a quieter signature.
//
// It is used by the tests in this package to prove that such an address is
// passed through verbatim rather than filtered into silence; no payload builder
// consults it.
var guestNameserverLoopback = net.IPv4(127, 0, 0, 0)

// guestMTUValue returns the MTU every UpdateInterface payload carries. It
// exists so a test can assert the constant without reaching into the builder.
func guestMTUValue() (uint64, error) { return guestMTU, nil }

// UpdateInterface builds the UpdateInterface request for the guest NIC.
//
// The four fields that each failed at least once:
//
//   - Device and Name are both the guest netdev name. kata-agent does not read
//     Device (types.pb.go:194, field 1), but it does read Name (field 2) as the
//     rename target and as the key it compares the located link against, so
//     both are set as the proven demo payload does.
//   - HwAddr is the GUEST MAC — model.Attachment.MAC, the same value the
//     Firecracker config consumes. kata-agent locates the link with
//     LinkFilter::Address(&iface.hwAddr) and parses it with parse_mac_address,
//     so a host device name here fails inside the agent with
//     "Failed to parse MAC address: <value>".
//   - IPAddresses[0].Address is the bare IP. The agent parses it with
//     IpAddr::from_str, which rejects a "/30" suffix.
//   - IPAddresses[0].Mask is the bare decimal prefix length. The agent parses it
//     with str::parse::<u8>, so a dotted netmask fails.
//
// The payload is built from the attachment only; it cannot fail, because the
// attachment is validated when it is recorded on the sandbox
// (model.Attachment.validate) and the values here are read straight from it.
func UpdateInterface(att model.Attachment) *agentgrpc.UpdateInterfaceRequest {
	iface, err := guestInterfaceFor(att)
	if err != nil {
		// Unreachable for a validated attachment; returning the interface
		// without the offending field would hide the defect, so the payload is
		// built with the values that exist and the caller's guard
		// (InterfaceAttachment) reports the problem before the RPC.
		iface = &protocols.Interface{Device: guestIfname, Name: guestIfname}
	}
	return &agentgrpc.UpdateInterfaceRequest{Interface: iface}
}

// InterfaceAttachment validates an attachment for use as an UpdateInterface
// payload, in the same spirit as the demo's pre-RPC gate: a malformed value
// reports itself here instead of coming back as an agent-side anyhow backtrace.
func InterfaceAttachment(att model.Attachment) error {
	_, err := guestInterfaceFor(att)
	return err
}

// guestInterfaceFor is the single place the types.Interface is assembled.
func guestInterfaceFor(att model.Attachment) (*protocols.Interface, error) {
	ip, err := ipAddressSpec(att.IP(), att.PrefixLen())
	if err != nil {
		return nil, err
	}
	hw, err := validateHwAddr(att.MAC())
	if err != nil {
		return nil, err
	}
	return &protocols.Interface{
		Device: guestIfname,
		Name:   guestIfname,
		IPAddresses: []*protocols.IPAddress{
			{
				Family:  protocols.IPFamily_v4,
				Address: ip.Address,
				Mask:    ip.Mask,
			},
		},
		HwAddr: hw,
		Mtu:    guestMTU,
	}, nil
}

// ipAddress is the validated, wire-ready split of one types.IPAddress.
type ipAddress struct {
	Address string
	Mask    string
}

// ipAddressSpec validates the two strings kata-agent parses out of every
// IPAddress and returns them unchanged, so nothing malformed reaches the wire.
//
//	kata-containers 4.4.0, src/agent/src/netlink.rs, Handle::update_interface:
//	    let ip = IpAddr::from_str(ip_address.address())?;
//	    let mask = ip_address.mask().parse::<u8>()?;
//	    let net = IpNetwork::new(ip, mask)?;
//
// and the runtime produces the same pairing in src/runtime/virtcontainers/
// network.go generateVCNetworkStructures: Address is addr.IP.String(), Mask is
// fmt.Sprintf("%d", netMask).
func ipAddressSpec(addr string, prefixLen int) (ipAddress, error) {
	// A CIDR form is the classic mistake: net.ParseIP would accept nothing and
	// the message would not explain why, so the slash is called out by name.
	if strings.Contains(addr, "/") {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: Address must be the bare IP "+
			"with no /prefix (kata-agent parses it with IpAddr::from_str, which rejects CIDR)", addr)
	}
	ip := net.ParseIP(addr)
	if ip == nil {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: expected a bare IPv4 literal "+
			"such as \"10.0.0.2\" (kata-agent parses it with IpAddr::from_str)", addr)
	}
	if ip.To4() == nil {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: not an IPv4 address", addr)
	}
	if prefixLen < 0 || prefixLen > 32 {
		return ipAddress{}, fmt.Errorf("invalid guest prefix length %d: expected 0..32", prefixLen)
	}
	return ipAddress{Address: addr, Mask: strconv.Itoa(prefixLen)}, nil
}

// validateMask rejects anything that str::parse::<u8> would reject. It also
// rejects 33..255, which parse as a u8 but are impossible prefixes.
func validateMask(mask string) error {
	if mask == "" {
		return fmt.Errorf("empty mask: kata-agent parses it with str::parse::<u8> and requires a " +
			"bare decimal prefix length such as \"30\"")
	}
	if strings.Contains(mask, ".") {
		return fmt.Errorf("invalid mask %q: a dotted netmask is not accepted; kata-agent parses "+
			"Mask with str::parse::<u8>, so it must be the bare decimal prefix length \"30\"", mask)
	}
	n, err := strconv.ParseUint(mask, 10, 8)
	if err != nil {
		return fmt.Errorf("invalid mask %q: kata-agent parses it with str::parse::<u8>, so it "+
			"must be a bare decimal prefix length such as \"30\"", mask)
	}
	if n > 32 {
		return fmt.Errorf("invalid mask %q: %d exceeds 32 for an IPv4 address", mask, n)
	}
	return nil
}

// validateHwAddr checks that the attachment MAC is the six-octet colon form.
// The domain already validated it on Attach; this is the payload-side echo, so
// an Attachment constructed by a path that skipped Attach cannot reach the
// agent with a host device name in the MAC field.
func validateHwAddr(mac string) (string, error) {
	if mac == "" {
		return "", fmt.Errorf("empty MAC: kata-agent locates the link by HwAddr and parses it as a " +
			"MAC address")
	}
	if len(mac) != 17 || strings.Count(mac, ":") != 5 {
		return "", fmt.Errorf("invalid MAC %q: expected six colon-separated hex octets; "+
			"kata-agent parses HwAddr with parse_mac_address and fails with "+
			"\"Failed to parse MAC address\"", mac)
	}
	if _, err := net.ParseMAC(mac); err != nil {
		return "", fmt.Errorf("invalid MAC %q: %w", mac, err)
	}
	return mac, nil
}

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
