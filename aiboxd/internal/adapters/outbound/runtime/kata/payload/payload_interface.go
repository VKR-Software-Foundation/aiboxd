package payload

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/sandbox/model"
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
