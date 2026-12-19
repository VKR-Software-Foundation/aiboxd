package main

import "testing"

// The live dump plainly contained `link/ether aa:fc:00:00:00:01`, but the
// `M5 SKIP: guest dump did not expose a stable hwAddr field` line fired
// anyway: parseEthHwAddr only understood the `ip -br addr` shape (a line that
// starts with eth0). BusyBox `ip link show` puts the name on the numbered link
// line and the address on a continuation line starting with four spaces, so
// the value that was visible in the log was never parsed.
func TestParseEthHwAddrFromFullIPLinkShow(t *testing.T) {
	const dump = "2: eth0: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 state UP \n" +
		"    link/ether aa:fc:00:00:00:01 brd ff:ff:ff:ff:ff:ff\n" +
		"    inet 10.0.0.2/30 scope global eth0\n"

	if got, want := parseEthHwAddr(dump), "aa:fc:00:00:00:01"; got != want {
		t.Fatalf("parseEthHwAddr = %q, want %q from link/ether", got, want)
	}
}

// The dump also carries the MAC from sysfs, with no label at all. A bare
// `aa:fc:00:00:00:01` line must be accepted when the link line names eth0.
func TestParseEthHwAddrFromSysfsRow(t *testing.T) {
	const dump = "$ cat /sys/class/net/eth0/address  (exit 0)\n" +
		"aa:fc:00:00:00:01\n"

	if got, want := parseEthHwAddr(dump), "aa:fc:00:00:00:01"; got != want {
		t.Fatalf("parseEthHwAddr = %q, want %q from the sysfs row", got, want)
	}
}

// `ip link show` reports `link/ether 00:00:00:00:00:00` and the broadcast
// before any address is applied. A null MAC must never be handed back as the
// observed one: it would read as a mismatch against fc.json.
func TestParseEthHwAddrIgnoresNullAndBroadcast(t *testing.T) {
	if got := parseEthHwAddr("link/ether 00:00:00:00:00:00 brd ff:ff:ff:ff:ff:ff\n"); got != "" {
		t.Fatalf("parseEthHwAddr = %q, want empty for an all-zero MAC", got)
	}
	if got := parseEthHwAddr("    link/ether aa:fc:00:00:00:01 brd ff:ff:ff:ff:ff:ff\n"); got != "aa:fc:00:00:00:01" {
		t.Fatalf("parseEthHwAddr = %q, want the link/ether MAC, not the broadcast", got)
	}
}

// The skip line must only fire when no MAC is genuinely present. A dump that
// carries one is exactly the case the old parser got wrong.
func TestHwAddrPresent(t *testing.T) {
	if !hwAddrPresent("    link/ether aa:fc:00:00:00:01 brd ff:ff:ff:ff:ff:ff\n") {
		t.Fatal("hwAddrPresent said no for a dump that plainly carries link/ether")
	}
	if hwAddrPresent("$ ip link show dev eth0  (exit 127)\nip: not found\n") {
		t.Fatal("hwAddrPresent said yes for a dump with no MAC in it")
	}
}
