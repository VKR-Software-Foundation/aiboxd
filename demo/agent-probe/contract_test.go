package main

import (
	"fmt"
	"testing"
)

// run.sh greps the probe's stdout for these exact lines. If the probe's
// wording changes without the script's grep changing, STEP4/STEP6 report a
// false FAIL even though the network is fine. Pin the contract here.
func TestRunScriptOutputContract(t *testing.T) {
	net := defaultGuestNetwork("aa:fc:00:00:00:01")
	wantPrefix := fmt.Sprintf("%s/%s", net.address, net.mask)
	wantGW := net.gateway.String()

	carries := fmt.Sprintf("M5 OK: guest eth0 carries %s", wantPrefix)
	reaches := fmt.Sprintf("M5 OK: guest reaches %s", wantGW)
	tcpReaches := tcpReachOK(wantGW, tcpProbePort)

	const scriptCarries = "M5 OK: guest eth0 carries 10.0.0.2/30"
	const scriptReaches = "M5 OK: guest reaches 10.0.0.1"
	const scriptTCPReaches = "M5 OK: guest reaches 10.0.0.1 (tcp 18080)"

	if carries != scriptCarries {
		t.Fatalf("probe line %q != run.sh grep %q", carries, scriptCarries)
	}
	if reaches != scriptReaches {
		t.Fatalf("probe line %q != run.sh grep %q", reaches, scriptReaches)
	}
	// STEP6b's TCP line carries a suffix, and run.sh anchors the ICMP grep
	// with `$` precisely so this suffix cannot satisfy it.
	if tcpReaches != scriptTCPReaches {
		t.Fatalf("probe TCP line %q != run.sh grep %q", tcpReaches, scriptTCPReaches)
	}

	// run.sh downgrades STEP4 to a note when the address text was not
	// observable, so the NOTE line is part of the contract too.
	const scriptNote = "M5 NOTE: guest address not observable from ip output"
	if guestAddrNote != scriptNote {
		t.Fatalf("probe line %q != run.sh grep %q", guestAddrNote, scriptNote)
	}
}
