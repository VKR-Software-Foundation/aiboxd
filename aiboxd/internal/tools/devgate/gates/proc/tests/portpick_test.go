package tests

import (
	"net"
	"testing"

	"aiboxd/internal/tools/devgate/gates/proc"
)

// TestFreePortIsInRangeAndReleased asserts both halves of the contract: the port
// is a normal user port, and the listener that reported it is CLOSED.
//
// The second half is proved by binding the same port again. A FreePort that
// forgot to Close would return a port its own probe still holds, and the daemon
// under test would fail to bind it with EADDRINUSE — the exact bug the close
// exists to prevent.
func TestFreePortIsInRangeAndReleased(t *testing.T) {
	port, err := proc.FreePort()
	if err != nil {
		t.Fatalf("FreePort() error: %v", err)
	}
	if port < 1024 || port > 65535 {
		t.Fatalf("FreePort() = %d, want a user port in 1024..65535", port)
	}
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	l, err := net.ListenTCP("tcp", addr)
	if err != nil {
		t.Fatalf("rebind %s: %v; FreePort left its probe listener open", addr, err)
	}
	l.Close()
}

// TestFreePortGivesDistinctPorts is a weak but real check that the value is
// ephemeral rather than a constant: two calls in a row are normally different,
// and a hard-coded answer would not be.
func TestFreePortGivesDistinctPorts(t *testing.T) {
	first, err := proc.FreePort()
	if err != nil {
		t.Fatalf("FreePort() error: %v", err)
	}
	second, err := proc.FreePort()
	if err != nil {
		t.Fatalf("FreePort() error: %v", err)
	}
	if first == second {
		t.Errorf("both calls returned port %d; the function is not asking the kernel", first)
	}
}
