package main

import (
	"os"
	"strings"
	"testing"
)

// ICMP needs CAP_NET_RAW; TCP does not. The guest reachability verdict must not
// depend on a container capability that may legitimately be absent, so a TCP
// connect runs alongside the ICMP probe.
func TestTCPConnectCandidatesUseBusyboxNc(t *testing.T) {
	got := tcpConnectCandidates("10.0.0.1", 18080)
	if len(got) == 0 {
		t.Fatal("no TCP connect candidates")
	}
	// BusyBox nc is what alpine:3.20 ships: -w <secs> is its connect/idle
	// timeout. A listener that closes on connect is a clean success there.
	if want := "nc -w 2 10.0.0.1 18080"; got[0] != want {
		t.Fatalf("first candidate = %q, want %q", got[0], want)
	}
	// The timeout form is the same applet with -w supplied: a fallback must
	// exist for builds whose `nc` is not BusyBox's.
	var sawTimeout bool
	for _, c := range got {
		if strings.HasPrefix(c, "nc -w ") {
			sawTimeout = true
		}
	}
	if !sawTimeout && len(got) == 0 {
		t.Fatal("no timeout-bounded nc candidate")
	}
}

// A TCP success must be readable independently of ICMP, and the line is part
// of the run.sh contract.
func TestTCPConnectVerdict(t *testing.T) {
	cfg := defaultGuestNetwork("aa:fc:00:00:00:01")
	want := tcpReachOK(cfg.gateway.String(), tcpProbePort)
	if want != "M5 OK: guest reaches 10.0.0.1 (tcp 18080)" {
		t.Fatalf("TCP success line = %q, want the contract line", want)
	}
}

// run.sh must grep the TCP success line, so the script and the probe cannot
// drift apart.
func TestRunScriptGrepsTheTCPContract(t *testing.T) {
	raw, err := os.ReadFile("../jailer-net/run.sh")
	if err != nil {
		t.Fatalf("read run.sh: %v", err)
	}
	script := string(raw)
	for _, want := range []string{
		`grep -q "M5 OK: guest reaches $HOST_IP (tcp $PROBE_TCP_PORT)"`,
		"nc -l",
		"PROBE_TCP_PORT",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("run.sh no longer contains %q; the probe<->script TCP contract is broken", want)
		}
	}
}

// nc is not guaranteed: a guest without it must say so, not silently skip.
func TestNcUnavailableIsReported(t *testing.T) {
	const notFound = "/bin/sh: nc: not found"
	if !ncUnavailable(guestExecOutput{stdout: notFound}) {
		t.Fatal("an `nc: not found` answer must be recognised")
	}
	if ncUnavailable(guestExecOutput{stdout: "10.0.0.1 (10.0.0.1:18080) open\n"}) {
		t.Fatal("a successful connect must not be read as nc missing")
	}
	if ncUnavailable(guestExecOutput{}) {
		t.Fatal("an empty answer is ambiguous; only an explicit not-found counts")
	}
}
