package main

import (
	"strings"
	"testing"

	tptypes "kata-agent-probe/internal/kata/protocols"
)

// The guest address must match the TAP the jailer put us in: 10.0.0.0/30 has
// two usable hosts, .1 is the TAP inside the netns and .2 is the guest.
func TestGuestNetworkConfigShape(t *testing.T) {
	cfg := defaultGuestNetwork("aa:fc:00:00:00:01")

	if cfg.interfaceName != "eth0" {
		t.Errorf("interfaceName = %q, want eth0", cfg.interfaceName)
	}
	if cfg.hwAddr != "aa:fc:00:00:00:01" {
		t.Errorf("hwAddr = %q, want the fc.json guest_mac", cfg.hwAddr)
	}
	if cfg.address.String() != "10.0.0.2" {
		t.Errorf("address = %s, want 10.0.0.2", cfg.address)
	}
	if cfg.mask != "30" {
		t.Errorf("mask = %q, want 30", cfg.mask)
	}
	if cfg.gateway.String() != "10.0.0.1" {
		t.Errorf("gateway = %s, want 10.0.0.1 (the TAP in the host netns)", cfg.gateway)
	}
}

// The kernel-facing /30 is split across two fields on the wire: Address is a
// BARE IP and the prefix travels only in Mask.
//
// kata-agent 4.4.0 (src/agent/src/netlink.rs, Handle::update_interface):
//
//	let ip = IpAddr::from_str(ip_address.address())?;
//	let mask = ip_address.mask().parse::<u8>()?;
//	let net = IpNetwork::new(ip, mask)?;
//
// IpAddr::from_str rejects "10.0.0.2/30" with AddrParseError ("invalid IP
// address syntax"), and mask is parsed as a u8, so it is "30", not a dotted
// netmask.
func TestGuestInterfaceSplitsIPAndPrefix(t *testing.T) {
	iface, err := defaultGuestNetwork("aa:fc:00:00:00:01").guestInterface()
	if err != nil {
		t.Fatalf("guestInterface: %v", err)
	}

	if iface.GetName() != "eth0" {
		t.Errorf("Name = %q, want eth0", iface.GetName())
	}
	if iface.GetDevice() != "eth0" {
		t.Errorf("Device = %q, want eth0", iface.GetDevice())
	}
	addrs := iface.GetIPAddresses()
	if len(addrs) != 1 {
		t.Fatalf("IPAddresses = %d entries, want 1", len(addrs))
	}
	if addrs[0].GetAddress() != "10.0.0.2" {
		t.Errorf("Address = %q, want the bare IP 10.0.0.2 with no /prefix", addrs[0].GetAddress())
	}
	if strings.Contains(addrs[0].GetAddress(), "/") {
		t.Errorf("Address = %q must not carry a prefix; Mask carries it", addrs[0].GetAddress())
	}
	if addrs[0].GetMask() != "30" {
		t.Errorf("Mask = %q, want the bare prefix length 30", addrs[0].GetMask())
	}
}

// The only IPFamily values the proto defines are v4=0 and v6=1
// (types.pb.go:30-35). A v4 address reported as v6 makes the agent delete the
// v4 address it just added.
func TestGuestIPAddressFamilyIsV4(t *testing.T) {
	iface, err := defaultGuestNetwork("aa:fc:00:00:00:01").guestInterface()
	if err != nil {
		t.Fatalf("guestInterface: %v", err)
	}
	addrs := iface.GetIPAddresses()
	fam := addrs[0].GetFamily()
	if fam != tptypes.IPFamily_v4 {
		t.Fatalf("family = %v, want IPFamily_v4 (%d)", fam, tptypes.IPFamily_v4)
	}
	if fam != 0 {
		t.Fatalf("IPFamily_v4 must be the zero value, got %d", fam)
	}
}

// guestRoute feeds UpdateRoutes. Dest must be the quad-zero prefix form
// `ip route add` accepts; family must be v4 or the agent skips it.
func TestGuestDefaultRouteShape(t *testing.T) {
	route := defaultGuestNetwork("aa:fc:00:00:00:01").guestRoute()

	if route.GetDest() != "0.0.0.0/0" {
		t.Errorf("Dest = %q, want 0.0.0.0/0", route.GetDest())
	}
	if route.GetGateway() != "10.0.0.1" {
		t.Errorf("Gateway = %q, want 10.0.0.1", route.GetGateway())
	}
	if route.GetDevice() != "eth0" {
		t.Errorf("Device = %q, want eth0", route.GetDevice())
	}
	if route.GetFamily() != tptypes.IPFamily_v4 {
		t.Errorf("Family = %v, want IPFamily_v4", route.GetFamily())
	}
}

// The hwAddr on the wire is the GUEST MAC, never the host device name.
// kata-agent's netlink::update_interface locates the guest link with
// find_link(LinkFilter::Address(&iface.hwAddr)), which parses the value as a
// MAC; a device name makes the agent fail with "Failed to parse MAC address".
func TestGuestInterfaceHwAddrIsGuestMAC(t *testing.T) {
	iface, err := defaultGuestNetwork("aa:fc:00:00:00:01").guestInterface()
	if err != nil {
		t.Fatalf("guestInterface: %v", err)
	}
	if got := iface.GetHwAddr(); got != "aa:fc:00:00:00:01" {
		t.Fatalf("HwAddr = %q, want the fc.json guest_mac aa:fc:00:00:00:01", got)
	}
}

// The TAP name belongs nowhere in the UpdateInterface payload: the agent never
// reads a host device name from it.
func TestGuestInterfaceCarriesNoHostTapName(t *testing.T) {
	iface, err := defaultGuestNetwork("aa:fc:00:00:00:01").guestInterface()
	if err != nil {
		t.Fatalf("guestInterface: %v", err)
	}
	for field, value := range map[string]string{
		"Device":     iface.GetDevice(),
		"Name":       iface.GetName(),
		"HwAddr":     iface.GetHwAddr(),
		"DevicePath": iface.GetDevicePath(),
		"Type":       iface.GetType(),
	} {
		if strings.Contains(value, "tap") {
			t.Errorf("%s = %q, must not carry the host TAP name", field, value)
		}
	}
}

// The hwAddr the guest reports must equal fc.json guest_mac, otherwise
// Firecracker dropped every frame before it left the VM.
func TestHwAddrMismatchIsReported(t *testing.T) {
	cfg := defaultGuestNetwork("aa:fc:00:00:00:01")
	if err := cfg.verifyObservedAddr("00:11:22:33:44:55"); err == nil {
		t.Fatal("expected a mismatch error when guest hwAddr differs from fc.json guest_mac")
	}
	if err := cfg.verifyObservedAddr("AA:FC:00:00:00:01"); err != nil {
		t.Fatalf("hwAddr comparison must be case-insensitive, got %v", err)
	}
	// A guest that cannot report its hwAddr at all is a skip, not a failure.
	if err := cfg.verifyObservedAddr(""); err != nil {
		t.Fatalf("empty observed hwAddr must be tolerated, got %v", err)
	}
}
