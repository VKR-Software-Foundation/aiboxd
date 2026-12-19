package main

import "testing"

// busybox ping has no -W; util-linux ping does not have -c without -W in the
// form we want. The candidate list must try busybox first because the
// production artifact is alpine.
func TestPingCandidatesPreferBusybox(t *testing.T) {
	got := pingCandidates("10.0.0.1")
	if len(got) == 0 {
		t.Fatal("no ping candidates")
	}
	if got[0] != "ping -c 2 -W 2 10.0.0.1" {
		t.Fatalf("first candidate = %q, want busybox form", got[0])
	}
	// A guest with no ping at all must fall through to ARP, never silently
	// report success.
	if last := got[len(got)-1]; last != "cat /proc/net/arp" {
		t.Fatalf("last candidate = %q, want the ARP fallback", last)
	}
}

// The verdict parser is what the host reads to decide PASS/FAIL, so it must
// not treat "1 packets transmitted, 0 received" as success.
func TestPingOutputVerdict(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want bool
	}{
		{"ok", "2 packets transmitted, 2 packets received, 0% packet loss", true},
		{"loss", "2 packets transmitted, 0 packets received, 100% packet loss", false},
		{"busybox-unreachable", "ping: sendto: Network is unreachable", false},
		{"arp-hit", "10.0.0.1  0x1  0x2  aa:bb:cc:dd:ee:ff  *  tap0", true},
		{"arp-empty", "IP address       HW type     Flags       HW address            Mask     Device", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := probeSucceeded(c.out); got != c.want {
				t.Fatalf("probeSucceeded(%q) = %v, want %v", c.out, got, c.want)
			}
		})
	}
}
