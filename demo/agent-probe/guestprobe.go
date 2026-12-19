package main

import "strings"

// pingCandidates is the ordered fallback chain for proving the guest can reach
// the host TAP. busybox ping (which is what alpine:3.20 ships) is tried first;
// /proc/net/arp is the last resort on images with neither ping nor ip.
func pingCandidates(target string) []string {
	return []string{
		"ping -c 2 -W 2 " + target,
		"ping -c 2 -w 4 " + target,
		"busybox ping -c 2 -W 2 " + target,
		"ip neigh show " + target,
		"cat /proc/net/arp",
	}
}

// probeSucceeded decides PASS/FAIL for a guest network probe from its output
// alone, so the host never has to trust the exit status of a command it ran
// through two layers of RPC.
func probeSucceeded(out string) bool {
	if out == "" {
		return false
	}
	if strings.Contains(out, "0 packets received") ||
		strings.Contains(out, "100% packet loss") ||
		strings.Contains(out, "Network is unreachable") {
		return false
	}
	if strings.Contains(out, "packets received") {
		return true
	}
	// ARP fallback: a resolving neighbour entry carries a MAC in the HW
	// address column. /proc/net/arp lists entries as `<ip> <HWtype> <Flags>
	// <HWaddress> <Mask> <Device>`; an empty-but-present entry has flags 0x0.
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if fields[0] != "IP" && strings.Count(fields[3], ":") == 5 {
			return true
		}
	}
	return false
}
