package main

import (
	"strings"
	"testing"
)

// The kernel rejected the payload with `Failure in LinkSetRequest for
// interface eth0: ... Invalid argument (os error 22)`. The cause is Mtu: 0.
//
// kata-containers 4.4.0, src/agent/src/netlink.rs, Handle::update_interface,
// the final LinkSetRequest:
//
//	let msg = LinkUnspec::new_with_index(link.index())
//	    .set_header(link.header.clone())
//	    .mtu(iface.mtu as _)
//	    .name(iface.name.clone())
//	    .arp(iface.raw_flags & libc::IFF_NOARP as u32 == 0)
//	    .up()
//	    .build();
//
// `.mtu()` and `.name()` are on the builder unconditionally: there is no
// `if mtu > 0` anywhere in update_interface, so whatever Mtu the request
// carries is put on the wire. The producer,
// src/runtime/virtcontainers/network.go generateVCNetworkStructures, always
// sends a real one:
//
//	Mtu: uint64(endpoint.Properties().Iface.MTU),
//
// Ifa.MTU on the host interface is 1500, so 1500 is what Kata itself sends and
// what the guest gets.
func TestGuestInterfaceCarriesKataMTU(t *testing.T) {
	iface, err := defaultGuestNetwork("aa:fc:00:00:00:01").guestInterface()
	if err != nil {
		t.Fatalf("guestInterface: %v", err)
	}
	if got := iface.GetMtu(); got != kataGuestMTU {
		t.Fatalf("Mtu = %d, want %d (the value Kata's runtime sends); "+
			"0 is rejected by the kernel with EINVAL on IFLA_MTU", got, kataGuestMTU)
	}
	if kataGuestMTU != 1500 {
		t.Fatalf("kataGuestMTU = %d, want 1500 (virtio-net default, and what "+
			"endpoint.Properties().Iface.MTU carries in Kata)", kataGuestMTU)
	}
}

// Mtu is not optional decoration: guard it the same way ipAddressSpec guards
// the address, so an out-of-range value fails locally with the value named
// instead of arriving as an opaque `os error 22`.
//
// The kernel's floor for IPv4 is 68 (ETH_MIN_MTU); the ceiling is bounded by
// the device's max_mtu, so the local guard only rejects what is certainly
// invalid: 0 (unset), and anything above the 65535 the netlink u32 field can
// legitimately carry for a virtio device.
func TestMTUSpecRejectsBadValues(t *testing.T) {
	cases := []struct {
		name    string
		mtu     uint64
		wantErr string
	}{
		{"unset is EINVAL", 0, "invalid guest MTU"},
		{"below the ipv4 floor", 67, "invalid guest MTU"},
		{"the ipv4 floor", 68, ""},
		{"kata default", 1500, ""},
		{"jumbo", 9000, ""},
		{"u32 ceiling", 65535, ""},
		{"nonsense", 65536, "invalid guest MTU"},
		{"max uint64", ^uint64(0), "invalid guest MTU"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := mtuSpec(tc.mtu)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("mtuSpec(%d): unexpected error %v", tc.mtu, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("mtuSpec(%d) accepted an invalid MTU; want %q", tc.mtu, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

// The shipped payload must pass its own guard, and guestInterface must refuse
// to build a message the kernel would reject. A guestNetwork whose mtu is
// zeroed models the bug that caused the live EINVAL.
func TestGuestInterfaceRejectsUnsetMTU(t *testing.T) {
	cfg := defaultGuestNetwork("aa:fc:00:00:00:01")
	if err := cfg.validate(); err != nil {
		t.Fatalf("the shipped payload must pass its own guard: %v", err)
	}

	bad := cfg
	bad.mtu = 0
	if _, err := bad.guestInterface(); err == nil {
		t.Fatal("guestInterface built a payload with Mtu 0; want a local error " +
			"(the kernel answers IFLA_MTU 0 with EINVAL)")
	}
}
