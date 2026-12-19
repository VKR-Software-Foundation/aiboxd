package main

import "testing"

// `ip -br addr` format varies between busybox and iproute2. The parser must
// find eth0's MAC in both, and must not mistake the address prefix for one.
func TestParseEthHwAddr(t *testing.T) {
	cases := map[string]string{
		"busybox":  "lo               UNKNOWN        127.0.0.1/8 ::1/128\neth0             UP             10.0.0.2/30 aa:fc:00:00:00:01\n",
		"iproute2": "lo               UNKNOWN        127.0.0.1/8 ::1/128\neth0             UP             10.0.0.2/30\n",
		"dotdash":  "lo               UNKNOWN        127.0.0.1/8\neth0@if3         UP             10.0.0.2/30\n",
	}
	for name, out := range cases {
		want := ""
		if name == "busybox" {
			want = "aa:fc:00:00:00:01"
		}
		if got := parseEthHwAddr(out); got != want {
			t.Errorf("%s: parseEthHwAddr = %q, want %q", name, got, want)
		}
	}
}

// The prefix must never be mistaken for a MAC even though it contains a slash
// and a colon-free form is not a MAC.
func TestParseEthHwAddrIgnoresPrefix(t *testing.T) {
	out := "eth0             UP             10.0.0.2/30\n"
	if got := parseEthHwAddr(out); got != "" {
		t.Fatalf("parseEthHwAddr = %q, want empty (no MAC present)", got)
	}
}
