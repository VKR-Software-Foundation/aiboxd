package proc

import (
	"fmt"
	"net"
)

// FreePort asks the kernel for an unused TCP port on the loopback address and
// returns it, having closed the listener that held it.
//
// The close is what makes the answer usable: the daemon under test binds the
// port itself a moment later, and a listener still open here would make that
// bind fail with EADDRINUSE against our own probe. The window between the close
// and the daemon's bind is real but unavoidable without handing the socket over,
// which the `-config ... run` contract does not allow.
func FreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("pick a free port: %w", err)
	}
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		l.Close()
		return 0, fmt.Errorf("pick a free port: listener address %v is not a TCP address", l.Addr())
	}
	port := addr.Port
	if err := l.Close(); err != nil {
		return 0, fmt.Errorf("pick a free port: close probe listener: %w", err)
	}
	return port, nil
}
