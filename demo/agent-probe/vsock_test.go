package main

import (
	"bufio"
	"net"
	"strings"
	"testing"
)

// fakeFC dials nothing itself; dialFunc is injected so the handshake logic can
// be exercised against a real net.Pipe without a Firecracker instance.
func TestVsockDialHandshakeOK(t *testing.T) {
	host, guest := net.Pipe()
	defer host.Close()

	var sawRequest string
	go func() {
		r := bufio.NewReader(guest)
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		sawRequest = line
		guest.Write([]byte("OK 1024\n"))
		guest.Close()
	}()

	conn, _, err := connectVsockConn(host, 1024)
	if err != nil {
		t.Fatalf("connectVsockConn: %v", err)
	}
	defer conn.Close()

	if want := "CONNECT 1024\n"; sawRequest != want {
		t.Fatalf("handshake request = %q, want %q", sawRequest, want)
	}
}

func TestVsockDialHandshakeRejected(t *testing.T) {
	host, guest := net.Pipe()
	defer host.Close()

	go func() {
		r := bufio.NewReader(guest)
		r.ReadString('\n')
		guest.Write([]byte("ERR unsupported\n"))
		guest.Close()
	}()

	_, _, err := connectVsockConn(host, 1024)
	if err == nil {
		t.Fatal("expected error on ERR response, got nil")
	}
	if !strings.Contains(err.Error(), "ERR unsupported") {
		t.Fatalf("error should carry agent response, got %v", err)
	}
}

// The "OK <port>" line carries the host-side port Firecracker allocated for
// this muxer connection, NOT the guest port that was requested.
// (firecracker src/vmm/src/devices/virtio/vsock/unix/muxer.rs: format!("OK {}\n", key.local_port)).
func TestVsockDialHandshakeHostAssignedPort(t *testing.T) {
	host, guest := net.Pipe()
	defer host.Close()

	go func() {
		r := bufio.NewReader(guest)
		r.ReadString('\n')
		guest.Write([]byte("OK 1073741824\n"))
		guest.Close()
	}()

	conn, _, err := connectVsockConn(host, 1024)
	if err != nil {
		t.Fatalf("host-assigned OK port must be accepted, got: %v", err)
	}
	defer conn.Close()
}

func TestVsockDialHandshakeClosedWithoutReply(t *testing.T) {
	host, guest := net.Pipe()
	defer host.Close()

	// Firecracker terminates the connection when nobody listens on the port.
	go func() {
		r := bufio.NewReader(guest)
		r.ReadString('\n')
		guest.Close()
	}()

	_, _, err := connectVsockConn(host, 1024)
	if err == nil {
		t.Fatal("expected error when Firecracker closes without an OK line")
	}
}
