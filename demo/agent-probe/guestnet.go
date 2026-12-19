package main

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	tptypes "kata-agent-probe/internal/kata/protocols"
)

// guestNetwork is the addressing contract between the host TAP setup and the
// guest NIC. Firecracker has no DHCP, so kata-agent has to be told both ends
// of the /30 by hand.
type guestNetwork struct {
	interfaceName string
	hwAddr        string
	address       net.IP
	mask          string
	gateway       net.IP
	mtu           uint64
}

// kataGuestMTU is the value Kata's own runtime puts in Interface.Mtu. The
// agent does NOT treat Mtu as optional: 0 is applied to IFLA_MTU and the
// kernel answers EINVAL.
//
// kata-containers 4.4.0, src/runtime/virtcontainers/network.go,
// generateVCNetworkStructures:
//
//	ifc := pbTypes.Interface{
//	    IPAddresses: ipAddresses,
//	    Device:      endpoint.Name(),
//	    Name:        endpoint.Name(),
//	    Mtu:         uint64(endpoint.Properties().Iface.MTU),
//
// endpoint.Properties().Iface.MTU is the host-side netlink Ifa.MTU, 1500 for a
// default ethernet device. The agent side (src/agent/src/netlink.rs,
// Handle::update_interface) builds the final request with
// `.mtu(iface.mtu as _)` unconditionally, so the guest NIC must be told 1500.
const kataGuestMTU = 1500

// defaultGuestNetwork mirrors the TAP configuration done by run.sh:
//
//	ip netns exec <ns> ip addr add 10.0.0.1/30 dev tap0
//
// so the guest is .2 and its only next hop is .1.
func defaultGuestNetwork(guestMAC string) guestNetwork {
	return guestNetwork{
		interfaceName: "eth0",
		hwAddr:        guestMAC,
		address:       net.IPv4(10, 0, 0, 2).To4(),
		mask:          "30",
		gateway:       net.IPv4(10, 0, 0, 1).To4(),
		mtu:           kataGuestMTU,
	}
}

// ipAddress is the validated, wire-ready form of one types.IPAddress.
type ipAddress struct {
	Address string
	Mask    string
}

// ipAddressSpec validates the two strings kata-agent parses out of every
// IPAddress and returns them unchanged, so nothing malformed can reach the wire.
//
// The formats are not a choice, they are what the agent's parser accepts.
// kata-containers 4.4.0, src/agent/src/netlink.rs, Handle::update_interface:
//
//	for ip_address in &iface.IPAddresses {
//	    let ip = IpAddr::from_str(ip_address.address())?;
//	    let mask = ip_address.mask().parse::<u8>()?;
//
//	    let net = IpNetwork::new(ip, mask)?;
//
// So Address is a bare IP literal (IpAddr::from_str rejects a CIDR form such as
// the address followed by "/30" with
// std::net::AddrParseError, whose Display is "invalid IP address syntax") and
// Mask is a bare decimal prefix length that fits a u8 (a dotted netmask such as
// "255.255.255.252" fails u8 parsing). This is also exactly what the runtime
// produces in src/runtime/virtcontainers/network.go, generateVCNetworkStructures:
//
//	ipAddress := pbTypes.IPAddress{
//	    Family:  pbTypes.IPFamily_v4,
//	    Address: addr.IP.String(),
//	    Mask:    fmt.Sprintf("%d", netMask),
//	}
func ipAddressSpec(addr, prefix string) (ipAddress, error) {
	ip := net.ParseIP(addr)
	if ip == nil {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: expected a bare IPv4 literal "+
			"such as \"10.0.0.2\" with no /prefix (kata-agent parses it with IpAddr::from_str)", addr)
	}
	if ip.To4() == nil {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: %s is not an IPv4 address", addr, addr)
	}

	bits, err := strconv.ParseUint(prefix, 10, 8)
	if err != nil {
		return ipAddress{}, fmt.Errorf("invalid guest prefix length %q: expected a bare decimal "+
			"0..32 such as \"30\" (kata-agent parses it with str::parse::<u8>)", prefix)
	}
	if bits > 32 {
		return ipAddress{}, fmt.Errorf("invalid guest prefix length %q: %d exceeds 32 for an IPv4 "+
			"address", prefix, bits)
	}

	return ipAddress{Address: addr, Mask: prefix}, nil
}

// mtuSpec is the pre-RPC gate for Interface.Mtu, in the same style as
// ipAddressSpec: it rejects locally what the kernel would reject opaquely.
//
// The kernel's floor for an IPv4-carrying device is ETH_MIN_MTU (68); IFLA_MTU
// 0 is rejected outright. The upper bound here is the netlink u32 field's
// useful range for a virtio device, so only values that are certainly invalid
// (0, or beyond 65535) are refused. This is exactly the class of mistake that
// produced the live failure:
//
//	Failure in LinkSetRequest for interface eth0: Received a netlink error
//	message Invalid argument (os error 22)
func mtuSpec(mtu uint64) error {
	const minMTU, maxMTU = 68, 65535
	if mtu < minMTU || mtu > maxMTU {
		return fmt.Errorf("invalid guest MTU %d: expected %d..%d; "+
			"kata-agent applies Interface.Mtu with `.mtu(iface.mtu as _)` unconditionally "+
			"(src/agent/src/netlink.rs, Handle::update_interface), so 0 reaches the kernel "+
			"as IFLA_MTU 0 and returns EINVAL", mtu, minMTU, maxMTU)
	}
	return nil
}

// guestInterface is the UpdateInterface payload.
//
// IPAddresses[i] is split across two fields: Address is the BARE IP and Mask is
// the bare decimal prefix length, because kata-agent feeds each to
// IpAddr::from_str and str::parse::<u8> respectively
// (src/agent/src/netlink.rs, Handle::update_interface). Interfaces itself has no
// address field: types.proto defines IPAddress{family,address,mask} and
// Interface{device,name,IPAddresses,mtu,hwAddr,devicePath,type,raw_flags}
// (src/libs/protocols/protos/types.proto).
//
// HwAddr must be the GUEST MAC (the same value as fc.json "guest_mac"). In
// kata-agent 4.4.0 netlink::update_interface locates the link with
// `find_link(LinkFilter::Address(&iface.hwAddr))`, and that filter runs the
// value through `parse_mac_address`. A host device name here fails inside the
// agent with `Failed to parse MAC address: <value>`. The host TAP name belongs
// nowhere in this message.
//
// Mtu is mandatory, not optional. update_interface builds its final
// LinkSetRequest with `.mtu(iface.mtu as _)` and `.name(iface.name.clone())`
// unconditionally, so the value goes to IFLA_MTU as-is. Kata's own runtime
// sends the host device MTU (1500); 0 is what produced `Invalid argument
// (os error 22)` live.
//
// Name is both the rename target (`.name(iface.name.clone())`) and the label
// update_interface compares against the located link's current name
// (`if link.name() != iface.name`). It is the guest-side netdev name, so
// "eth0" is correct for this single-NIC probe, matching Kata's producer
// (`Name: endpoint.Name()`, which for a TAP endpoint is virt name "eth0").
func (g guestNetwork) guestInterface() (*tptypes.Interface, error) {
	spec, err := ipAddressSpec(g.address.String(), g.mask)
	if err != nil {
		return nil, err
	}
	if err := mtuSpec(g.mtu); err != nil {
		return nil, err
	}
	return &tptypes.Interface{
		Device: g.interfaceName,
		Name:   g.interfaceName,
		IPAddresses: []*tptypes.IPAddress{
			{
				Family:  tptypes.IPFamily_v4,
				Address: spec.Address,
				Mask:    spec.Mask,
			},
		},
		HwAddr: g.hwAddr,
		Mtu:    g.mtu,
	}, nil
}

// validate is the pre-RPC gate for the addressing half of the payload, the
// same way configureNetwork gates the MAC. It covers MTU too, because both are
// values the kernel, not the caller, gets to reject.
func (g guestNetwork) validate() error {
	if _, err := ipAddressSpec(g.address.String(), g.mask); err != nil {
		return err
	}
	return mtuSpec(g.mtu)
}

// guestRoute is the UpdateRoutes payload: the only reachable next hop.
func (g guestNetwork) guestRoute() *tptypes.Route {
	return &tptypes.Route{
		Dest:    "0.0.0.0/0",
		Gateway: g.gateway.String(),
		Device:  g.interfaceName,
		Family:  tptypes.IPFamily_v4,
	}
}

// verifyObservedAddr compares the MAC the guest reports against the one
// Firecracker was configured with. An empty observation is tolerated: some
// busybox builds give no stable `ip link` output, and that is a skip.
func (g guestNetwork) verifyObservedAddr(observed string) error {
	if observed == "" {
		return nil
	}
	if !strings.EqualFold(observed, g.hwAddr) {
		return fmt.Errorf("guest eth0 hwAddr %s != fc.json guest_mac %s: "+
			"Firecracker programmed the other MAC, so no frame can match", observed, g.hwAddr)
	}
	return nil
}
