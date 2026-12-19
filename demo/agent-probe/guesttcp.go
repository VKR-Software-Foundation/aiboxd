package main

import (
	"fmt"
	"strings"
)

// tcpProbePort is the host-side listener run.sh starts inside the netns. It is
// the TCP counterpart of the ICMP probe: a completed TCP connect proves the
// guest initiated traffic and the host answered, and it needs no capability
// beyond an ordinary socket.
//
// The port is well above 1024 on purpose. A connect to a privileged port would
// need CAP_NET_BIND_SERVICE on the *listener* side, not the guest, but keeping
// it unprivileged also keeps `nc -l <port>` working in the netns without help.
const tcpProbePort = 18080

// tcpConnectCandidates is the ordered chain for the guest-side connect. BusyBox
// nc is what alpine:3.20 ships, and `nc -w <secs> HOST PORT` is its connect
// timeout form: a listener that closes the connection immediately still makes
// this exit 0. `nc` with no `-w` is tried second in case a build rejects it.
func tcpConnectCandidates(host string, port int) []string {
	return []string{
		fmt.Sprintf("nc -w 2 %s %d", host, port),
		fmt.Sprintf("nc %s %d", host, port),
	}
}

// tcpReachOK is the line run.sh greps. It is separate from the ICMP line on
// purpose: the two checks settle different properties and must not be able to
// mask each other.
func tcpReachOK(host string, port int) string {
	return fmt.Sprintf("M5 OK: guest reaches %s (tcp %d)", host, port)
}

// tcpSucceeded decides whether one connect attempt completed. A successful
// BusyBox nc prints nothing at all and exits 0, so the exit status is the
// verdict; a printout that names a failure is still read as a failure in case
// an implementation reports errors on stdout with a 0 status.
func tcpSucceeded(out guestExecOutput) bool {
	if out.timedOut || out.exit != 0 {
		return false
	}
	for _, bad := range []string{
		"Connection refused",
		"connection refused",
		"Network is unreachable",
		"Operation timed out",
		"not found",
	} {
		if strings.Contains(out.stdout, bad) {
			return false
		}
	}
	return true
}

// ncUnavailable reports whether the guest answered by saying it has no nc, so
// the probe can say that explicitly instead of silently skipping the check.
func ncUnavailable(out guestExecOutput) bool {
	return strings.Contains(out.stdout, "nc: not found") ||
		strings.Contains(out.stdout, "nc: applet not found")
}
