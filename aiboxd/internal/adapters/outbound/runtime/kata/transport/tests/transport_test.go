package tests

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/containerd/ttrpc"

	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
)

// fakeHealth is a real ttrpc service registered on a real ttrpc.Server. The
// transport is therefore exercised against the genuine wire format and the
// genuine status encoding, not against a stand-in protocol that could differ
// from what a kata-agent does.
type fakeHealth struct {
	onCheck func(ctx context.Context, req *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error)
}

func (f *fakeHealth) Check(ctx context.Context, req *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
	if f.onCheck != nil {
		return f.onCheck(ctx, req)
	}
	return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
}

func (f *fakeHealth) Version(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.VersionCheckResponse, error) {
	return &agentgrpc.VersionCheckResponse{AgentVersion: "4.4.0"}, nil
}

// startServer starts a real ttrpc server on a UDS inside t.TempDir and returns
// its path. The socket file never escapes the test's temp directory.
func startServer(t *testing.T, svc agentgrpc.HealthService) string {
	t.Helper()
	udsPath := filepath.Join(t.TempDir(), "kata.sock")
	ln, err := net.Listen("unix", udsPath)
	if err != nil {
		t.Fatalf("listen %s: %v", udsPath, err)
	}
	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Fatalf("ttrpc.NewServer: %v", err)
	}
	agentgrpc.RegisterHealthService(srv, svc)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = srv.Shutdown(context.Background())
		_ = ln.Close()
		<-done
	})
	return udsPath
}

// TestCallRoundTripsGeneratedMessages proves the transport speaks to a genuine
// ttrpc endpoint: a real CheckRequest is decoded on the server side and the
// real response fields come back intact.
func TestCallRoundTripsGeneratedMessages(t *testing.T) {
	var seenService string
	udsPath := startServer(t, &fakeHealth{
		onCheck: func(_ context.Context, req *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
			seenService = req.GetService()
			return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
		},
	})

	c, err := transport.New(udsPath)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	req := &agentgrpc.CheckRequest{Service: "grpc.Health"}
	var resp agentgrpc.HealthCheckResponse
	if err := c.Call(context.Background(), "grpc.Health", "Check", req, &resp); err != nil {
		t.Fatalf("Call: %v", err)
	}
	if seenService != "grpc.Health" {
		t.Fatalf("server decoded Service = %q, want %q", seenService, "grpc.Health")
	}
	if resp.Status != agentgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING", resp.Status)
	}
}

// TestCallReturnsErrorOnNonOKStatus is the defect guard. ttrpc itself turns a
// non-OK Response status into an error (client.go:181-183); a wrapper that
// discarded that would make an empty response look like success, which is the
// failure mode that hides every downstream bug.
//
// The handler returns a plain error, which the ttrpc server encodes as a
// status (services.go:87), so this exercises a real non-OK status rather than
// a client-side error.
func TestCallReturnsErrorOnNonOKStatus(t *testing.T) {
	udsPath := startServer(t, &fakeHealth{
		onCheck: func(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
			return nil, errors.New("no such container")
		},
	})

	c, err := transport.New(udsPath)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	var resp agentgrpc.HealthCheckResponse
	err = c.Call(context.Background(), "grpc.Health", "Check", &agentgrpc.CheckRequest{}, &resp)
	if err == nil {
		t.Fatal("Call returned nil for a non-OK status; the error was swallowed")
	}
	if resp.Status == agentgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("response was populated despite the error: status=%v", resp.Status)
	}
	if !strings.Contains(err.Error(), "no such container") {
		t.Fatalf("err = %v, want it to carry the agent's message %q", err, "no such container")
	}
	// The status code must survive too, not just the text: a caller switches
	// on the code, so a wrapper that flattened it to a bare error would be
	// unusable above this layer.
	if !strings.Contains(err.Error(), "Unknown") && !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("err = %v, want the encoded status code to survive", err)
	}
}

// TestCallHonoursContextDeadline proves a slow handler cannot pin the caller
// past its deadline.
func TestCallHonoursContextDeadline(t *testing.T) {
	udsPath := startServer(t, &fakeHealth{
		onCheck: func(ctx context.Context, _ *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Second):
				return &agentgrpc.HealthCheckResponse{}, nil
			}
		},
	})

	c, err := transport.New(udsPath)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var resp agentgrpc.HealthCheckResponse
	start := time.Now()
	err = c.Call(ctx, "grpc.Health", "Check", &agentgrpc.CheckRequest{}, &resp)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("Call with an expired deadline = nil, want error")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		if !strings.Contains(err.Error(), "DeadlineExceeded") {
			t.Fatalf("err = %v, want a deadline error", err)
		}
	}
	// Generous bound: the point is that it returned at all, not that it is
	// fast. Without a deadline this would sit for the handler's 10s.
	if elapsed > 5*time.Second {
		t.Fatalf("Call took %v; the deadline was not honoured", elapsed)
	}
}

// TestCallRejectsUnknownMethod proves an unregistered method fails rather than
// hanging: the server must answer with an error the client surfaces.
func TestCallRejectsUnknownMethod(t *testing.T) {
	udsPath := startServer(t, &fakeHealth{})

	c, err := transport.New(udsPath)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()

	done := make(chan error, 1)
	go func() {
		var resp agentgrpc.HealthCheckResponse
		done <- c.Call(context.Background(), "grpc.Health", "NoSuchMethod", &agentgrpc.CheckRequest{}, &resp)
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Call to an unknown method = nil, want error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Call to an unknown method hung")
	}
}

// TestTransportRequiresAnExistingSocket pins the constructor as the place the
// dial happens. Deferring the failure to the first Call would turn a
// misconfiguration into a confusing mid-operation error.
func TestTransportRequiresAnExistingSocket(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.sock")
	c, err := transport.New(missing)
	if err == nil {
		if c != nil {
			_ = c.Close()
		}
		t.Fatal("New on a non-existent path = nil error, want a dial failure")
	}
	if c != nil {
		t.Fatal("New returned a client alongside an error")
	}
	if !errors.Is(err, transport.ErrDial) {
		t.Fatalf("err = %v, want it to wrap transport.ErrDial", err)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("err = %v, want it to name the path", err)
	}
}
