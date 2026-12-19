package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tptypes "kata-agent-probe/internal/kata/protocols"
	agentgrpc "kata-agent-probe/internal/kata/protocols/grpc"
)

// fakeNetworker records what configureNetwork sent, in order.
type fakeNetworker struct {
	interfaces    int
	routes        int
	order         string
	ifaceAddr     string
	ifaceMask     string
	ifaceMTU      uint64
	routeGW       string
	failInterface bool
}

func (f *fakeNetworker) UpdateInterface(_ context.Context, req *agentgrpc.UpdateInterfaceRequest) (*tptypes.Interface, error) {
	f.interfaces++
	if f.order == "" {
		f.order = "iface"
	} else {
		f.order += ",iface"
	}
	for _, a := range req.GetInterface().GetIPAddresses() {
		f.ifaceAddr = a.GetAddress()
		f.ifaceMask = a.GetMask()
	}
	f.ifaceMTU = req.GetInterface().GetMtu()
	if f.failInterface {
		return nil, errors.New("interface update rejected")
	}
	return req.GetInterface(), nil
}

func (f *fakeNetworker) UpdateRoutes(_ context.Context, req *agentgrpc.UpdateRoutesRequest) (*agentgrpc.Routes, error) {
	f.routes++
	if f.order == "" {
		f.order = "route"
	} else {
		f.order += ",route"
	}
	for _, r := range req.GetRoutes().GetRoutes() {
		f.routeGW = r.GetGateway()
	}
	return req.GetRoutes(), nil
}

// configureNetwork must be a no-op when the caller did not ask for a NIC:
// the no-jailer demo has no TAP and must keep working unchanged.
func TestConfigureNetworkSkippedWhenUnset(t *testing.T) {
	calls := &fakeNetworker{}
	if err := configureNetwork(t.Context(), calls, false, "aa:fc:00:00:00:01"); err != nil {
		t.Fatalf("configureNetwork: %v", err)
	}
	if calls.interfaces != 0 || calls.routes != 0 {
		t.Fatalf("made %d/%d calls without -net; want 0/0", calls.interfaces, calls.routes)
	}
}

// With -net, the interface must be configured before the default route:
// `ip route add default via 10.0.0.1` fails if eth0 has no address yet.
func TestConfigureNetworkOrdersInterfaceThenRoute(t *testing.T) {
	calls := &fakeNetworker{}
	if err := configureNetwork(t.Context(), calls, true, "aa:fc:00:00:00:01"); err != nil {
		t.Fatalf("configureNetwork: %v", err)
	}
	if calls.interfaces != 1 {
		t.Fatalf("UpdateInterface calls = %d, want 1", calls.interfaces)
	}
	if calls.routes != 1 {
		t.Fatalf("UpdateRoutes calls = %d, want 1", calls.routes)
	}
	if calls.order != "iface,route" {
		t.Fatalf("call order = %q, want iface,route", calls.order)
	}
	if got := calls.ifaceAddr; got != "10.0.0.2" {
		t.Fatalf("interface Address = %q, want the bare IP 10.0.0.2 (the /30 rides in Mask)", got)
	}
	if got := calls.ifaceMask; got != "30" {
		t.Fatalf("interface Mask = %q, want 30", got)
	}
	if got := calls.routeGW; got != "10.0.0.1" {
		t.Fatalf("route gateway = %q, want 10.0.0.1", got)
	}
	if got := calls.ifaceMTU; got != kataGuestMTU {
		t.Fatalf("interface Mtu = %d, want %d; Mtu 0 reaches the kernel as IFLA_MTU 0 "+
			"and comes back as `Invalid argument (os error 22)`", got, kataGuestMTU)
	}
}

// A failed UpdateInterface must abort before UpdateRoutes, because a route
// without an address only produces a confusing secondary error.
func TestConfigureNetworkStopsOnInterfaceError(t *testing.T) {
	calls := &fakeNetworker{failInterface: true}
	if err := configureNetwork(t.Context(), calls, true, "aa:fc:00:00:00:01"); err == nil {
		t.Fatal("expected the interface error to propagate")
	}
	if calls.routes != 0 {
		t.Fatalf("UpdateRoutes ran after UpdateInterface failed (%d times)", calls.routes)
	}
}

// A device name in HwAddr makes kata-agent answer with an anyhow backtrace
// ("Failed to parse MAC address ... invalid digit found in string"), which is
// useless at the call site. Reject it locally, before the RPC, with a message
// that names the offending value.
func TestConfigureNetworkRejectsNonMACGuestMAC(t *testing.T) {
	for _, bad := range []string{"tap0", "eth0", "aa:fc:00:00:00", "aa:fc:00:00:00:01:02", "aa:fc:zz:00:00:01", ""} {
		t.Run(bad, func(t *testing.T) {
			calls := &fakeNetworker{}
			err := configureNetwork(t.Context(), calls, true, bad)
			if err == nil {
				t.Fatalf("guest MAC %q was accepted; want a local validation error", bad)
			}
			if calls.interfaces != 0 || calls.routes != 0 {
				t.Fatalf("sent %d/%d RPCs for invalid guest MAC %q; want 0/0", calls.interfaces, calls.routes, bad)
			}
			if want := fmt.Sprintf("invalid guest MAC %q", bad); !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
			if want := "expected 6 colon-separated hex octets"; !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		})
	}
}

// The guard must not reject a well-formed guest MAC that the agent accepts.
func TestConfigureNetworkAcceptsGuestMAC(t *testing.T) {
	calls := &fakeNetworker{}
	if err := configureNetwork(t.Context(), calls, true, "aa:fc:00:00:00:01"); err != nil {
		t.Fatalf("configureNetwork: %v", err)
	}
	if calls.interfaces != 1 {
		t.Fatalf("UpdateInterface calls = %d, want 1", calls.interfaces)
	}
}

// The whole point of the guard is the operator-facing text. Pin it: this is
// what replaces kata-agent's anyhow backtrace.
func TestConfigureNetworkGuestMACErrorMessage(t *testing.T) {
	err := configureNetwork(t.Context(), &fakeNetworker{}, true, "tap0")
	if err == nil {
		t.Fatal("expected an error for guest MAC tap0")
	}
	if got, want := err.Error(), `invalid guest MAC "tap0": expected 6 colon-separated hex octets`; !strings.HasPrefix(got, want) {
		t.Fatalf("error = %q, want prefix %q", got, want)
	}
}

// kata-agent answers a bad IPAddress with `update interface: <AddrParseError>`,
// which is what produced "invalid IP address syntax" live. The payload itself
// must be rejected locally instead, naming the offending value.
func TestIPAddressSpecRejectsBadAddress(t *testing.T) {
	cases := []struct {
		name    string
		addr    string
		prefix  string
		wantErr string
	}{
		{"cidr suffix is not a bare IP", "10.0.0.2/30", "30", "invalid guest IP address"},
		{"problem statement case: cidr with no mask use", "10.0.0.2/30", "", "invalid guest IP address"},
		{"dotted quad typo", "10.0.0.256", "30", "invalid guest IP address"},
		{"device name instead of an IP", "eth0", "30", "invalid guest IP address"},
		{"empty address", "", "30", "invalid guest IP address"},
		{"ipv6 is not v4", "fd00::2", "64", "not an IPv4 address"},
		{"prefix 33 is out of range for v4", "10.0.0.2", "33", "invalid guest prefix length"},
		{"prefix is not decimal", "10.0.0.2", "0x1e", "invalid guest prefix length"},
		{"dotted netmask is not a prefix length", "10.0.0.2", "255.255.255.252", "invalid guest prefix length"},
		{"empty prefix", "10.0.0.2", "", "invalid guest prefix length"},
		{"negative prefix", "10.0.0.2", "-1", "invalid guest prefix length"},
		{"valid bare v4 /30", "10.0.0.2", "30", ""},
		{"valid bare v4 /32", "10.0.0.2", "32", ""},
		// /0 parses as a valid Netmask (it is the quad-zero network) and
		// IpNetwork::new(ip, 0) is legal, so it is NOT rejected here; the
		// /30 contract is enforced at the guestNetwork level instead.
		{"prefix 0 is syntactically legal", "10.0.0.2", "0", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ipAddressSpec(tc.addr, tc.prefix)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ipAddressSpec(%q, %q): unexpected error %v", tc.addr, tc.prefix, err)
				}
				if got.Address != tc.addr || got.Mask != tc.prefix {
					t.Fatalf("ipAddressSpec(%q, %q) = {%q, %q}, want the values verbatim", tc.addr, tc.prefix, got.Address, got.Mask)
				}
				return
			}
			if err == nil {
				t.Fatalf("ipAddressSpec(%q, %q) accepted a bad address; want %q", tc.addr, tc.prefix, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not contain %q", err, tc.wantErr)
			}
			if tc.addr != "" && !strings.Contains(tc.wantErr, "prefix") && !strings.Contains(err.Error(), tc.addr) {
				t.Errorf("error %q must name the offending value %q", err, tc.addr)
			}
			if tc.prefix != "" && strings.Contains(tc.wantErr, "prefix") && !strings.Contains(err.Error(), tc.prefix) {
				t.Errorf("error %q must name the offending prefix %q", err, tc.prefix)
			}
		})
	}
}

// The default /30 contract is finite: 10.0.0.0/30 has .1 (TAP) and .2 (guest).
// Prefix 0 would claim the whole internet is on-link, so it must be refused
// where the demo addresses are actually chosen.
func TestDefaultGuestNetworkPrefixIsInRangeForDemo(t *testing.T) {
	cfg := defaultGuestNetwork("aa:fc:00:00:00:01")
	if _, err := ipAddressSpec(cfg.address.String(), cfg.mask); err != nil {
		t.Fatalf("the shipped /30 payload must pass its own guard: %v", err)
	}
	if cfg.mask != "30" {
		t.Fatalf("mask = %q, want the /30 that run.sh gives the TAP", cfg.mask)
	}
	// A malformed payload must never reach the wire.
	bad := cfg
	bad.address = []byte{10, 0, 0, 2}
	bad.mask = "33"
	if err := bad.validate(); err == nil {
		t.Fatal("guestNetwork.validate accepted prefix 33; want a local error")
	}
}
