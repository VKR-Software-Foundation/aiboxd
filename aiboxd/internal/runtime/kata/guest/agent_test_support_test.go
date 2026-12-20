package guest

import (
	"aiboxd/internal/runtime/kata/protocols"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/sandbox/model"
	"aiboxd/internal/sandbox/ports"
	"bytes"
	"context"
	"fmt"
	"github.com/containerd/ttrpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The kata adapter's tests drive the agent muxer, the provisioning sequence and
// the stream/stdin callbacks through package-private constructors
// (newTestAgent, startAgentMuxer, newVirtualClock). Those are not a public
// surface worth exporting — exporting them would make the test scaffolding part
// of the adapter's API — so the tests that need them live beside the adapter in
// package guest, grouped here by behaviour rather than by source file.
//
// Everything else about this slice is asserted from ../tests (package tests,
// black box).

// ==== from agent_test.go ====
// The suite below is deliberately built the same way as
// transport/vsock_test.go: a unix listener that speaks Firecracker's
// CONNECT/OK handshake, then hands THE SAME connection to a genuine
// ttrpc.Server serving a stub AgentService. Nothing in the adapter's path is
// faked — handshake, ttrpc framing, protobuf encoding, adapter logic and the
// generated stubs are all real, so a test that passes has exercised them
// together rather than mocking the seam that was broken.

// The shared agent transport harness: a unix listener speaking the CONNECT/OK handshake in front of a real ttrpc.Server serving a stub AgentService, plus the machine and timeout fixtures.

const (
	// agentTestGuestPort is the kata-agent's DEFAULT_AGENT_VSOCK_PORT
	// (demo/agent-probe/main.go:19).
	agentTestGuestPort = 1024
	// agentTestHostPort is what the fake muxer replies with. The real muxer
	// allocates from near 2^30 upwards, never echoing the guest port.
	agentTestHostPort = 5300000
)

// recordedCall is one RPC the stub agent received, in arrival order.
type recordedCall struct {
	method string
	req    any
}

// testAgent is the stub AgentService. Handler fields default to canned success
// so a test only overrides the methods its assertion is about.
type testAgent struct {
	mu       sync.Mutex
	calls    []recordedCall
	payloads map[string]any

	onCreateSandbox func(context.Context, *agentgrpc.CreateSandboxRequest) error
	onCreateCtr     func(context.Context, *agentgrpc.CreateContainerRequest) error
	onExec          func(context.Context, *agentgrpc.ExecProcessRequest) error
	onWait          func(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error)
	onStdout        func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error)
	onStderr        func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error)
	onInterface     func(context.Context, *agentgrpc.UpdateInterfaceRequest) error
	onRoutes        func(context.Context, *agentgrpc.UpdateRoutesRequest) error
	onWrite         func(context.Context, *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error)
	onClose         func(context.Context, *agentgrpc.CloseStdinRequest) error
}

func newTestAgent() *testAgent {
	return &testAgent{payloads: map[string]any{}}
}

func (a *testAgent) record(method string, req any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, recordedCall{method: method, req: req})
	a.payloads[method] = req
}

// methods returns the RPC names the agent received, in arrival order.
func (a *testAgent) methods() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, len(a.calls))
	for i, c := range a.calls {
		out[i] = c.method
	}
	return out
}

// last returns the most recent request recorded for method.
func (a *testAgent) last(t *testing.T, method string) any {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.payloads[method]
	if !ok {
		t.Fatalf("agent never received %s; got %v", method, a.methodsLocked())
	}
	return v
}

func (a *testAgent) methodsLocked() []string {
	out := make([]string, len(a.calls))
	for i, c := range a.calls {
		out[i] = c.method
	}
	return out
}

func (a *testAgent) CreateSandbox(ctx context.Context, req *agentgrpc.CreateSandboxRequest) (*emptypb.Empty, error) {
	a.record("CreateSandbox", req)
	if a.onCreateSandbox != nil {
		if err := a.onCreateSandbox(ctx, req); err != nil {
			return nil, err
		}
	}
	return &emptypb.Empty{}, nil
}

func (a *testAgent) CreateContainer(ctx context.Context, req *agentgrpc.CreateContainerRequest) (*emptypb.Empty, error) {
	a.record("CreateContainer", req)
	if a.onCreateCtr != nil {
		if err := a.onCreateCtr(ctx, req); err != nil {
			return nil, err
		}
	}
	return &emptypb.Empty{}, nil
}

func (a *testAgent) StartContainer(_ context.Context, req *agentgrpc.StartContainerRequest) (*emptypb.Empty, error) {
	a.record("StartContainer", req)
	return &emptypb.Empty{}, nil
}

func (a *testAgent) ExecProcess(ctx context.Context, req *agentgrpc.ExecProcessRequest) (*emptypb.Empty, error) {
	a.record("ExecProcess", req)
	if a.onExec != nil {
		if err := a.onExec(ctx, req); err != nil {
			return nil, err
		}
	}
	return &emptypb.Empty{}, nil
}

func (a *testAgent) WaitProcess(ctx context.Context, req *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
	a.record("WaitProcess", req)
	if a.onWait != nil {
		return a.onWait(ctx, req)
	}
	return &agentgrpc.WaitProcessResponse{Status: 0}, nil
}

func (a *testAgent) ReadStdout(ctx context.Context, req *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
	a.record("ReadStdout", req)
	if a.onStdout != nil {
		return a.onStdout(ctx, req)
	}
	// An unstubbed stream is empty, i.e. already at EOF.
	return &agentgrpc.ReadStreamResponse{}, nil
}

func (a *testAgent) ReadStderr(ctx context.Context, req *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
	a.record("ReadStderr", req)
	if a.onStderr != nil {
		return a.onStderr(ctx, req)
	}
	return &agentgrpc.ReadStreamResponse{}, nil
}

func (a *testAgent) UpdateInterface(ctx context.Context, req *agentgrpc.UpdateInterfaceRequest) (*protocols.Interface, error) {
	a.record("UpdateInterface", req)
	if a.onInterface != nil {
		if err := a.onInterface(ctx, req); err != nil {
			return nil, err
		}
	}
	return req.GetInterface(), nil
}

func (a *testAgent) UpdateRoutes(ctx context.Context, req *agentgrpc.UpdateRoutesRequest) (*agentgrpc.Routes, error) {
	a.record("UpdateRoutes", req)
	if a.onRoutes != nil {
		if err := a.onRoutes(ctx, req); err != nil {
			return nil, err
		}
	}
	return req.GetRoutes(), nil
}

// The remaining AgentServiceService methods are never called by this adapter;
// they exist so the stub satisfies the generated interface.

func (a *testAgent) RemoveContainer(context.Context, *agentgrpc.RemoveContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) SignalProcess(ctx context.Context, req *agentgrpc.SignalProcessRequest) (*emptypb.Empty, error) {
	// Recorded even though the adapter never calls it today: the streaming
	// tests assert that cancelling or closing a stream sends NO kill, and an
	// unrecorded method makes that assertion vacuous (agent_test.go: the only
	// earlier reason it was silent is that nothing had to prove its absence).
	a.record("SignalProcess", req)
	return &emptypb.Empty{}, nil
}

func (a *testAgent) UpdateContainer(context.Context, *agentgrpc.UpdateContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) UpdateEphemeralMounts(context.Context, *agentgrpc.UpdateEphemeralMountsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) StatsContainer(context.Context, *agentgrpc.StatsContainerRequest) (*agentgrpc.StatsContainerResponse, error) {
	return &agentgrpc.StatsContainerResponse{}, nil
}

func (a *testAgent) PauseContainer(context.Context, *agentgrpc.PauseContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) ResumeContainer(context.Context, *agentgrpc.ResumeContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) RemoveStaleVirtiofsShareMounts(context.Context, *agentgrpc.RemoveStaleVirtiofsShareMountsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) GetDiagnosticData(context.Context, *agentgrpc.GetDiagnosticDataRequest) (*agentgrpc.GetDiagnosticDataResponse, error) {
	return &agentgrpc.GetDiagnosticDataResponse{}, nil
}

// WriteStdin and CloseStdin are RECORDED and stubbable, unlike the rest of the
// handlers this adapter never calls: the stdin tests assert BOTH the payload the
// guest receives and the number it reports back (WriteStreamResponse.Len is the
// only thing that can say "the guest took fewer bytes"), so an unrecorded
// default would make those assertions vacuous.
//
// The default answers Len = len(data), i.e. "the guest took everything", which
// is the case that must NOT be assumed: onWrite exists so a short write can be
// driven.
func (a *testAgent) WriteStdin(ctx context.Context, req *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error) {
	a.record("WriteStdin", req)
	if a.onWrite != nil {
		return a.onWrite(ctx, req)
	}
	return &agentgrpc.WriteStreamResponse{Len: uint32(len(req.GetData()))}, nil
}

func (a *testAgent) CloseStdin(ctx context.Context, req *agentgrpc.CloseStdinRequest) (*emptypb.Empty, error) {
	a.record("CloseStdin", req)
	if a.onClose != nil {
		if err := a.onClose(ctx, req); err != nil {
			return nil, err
		}
	}
	return &emptypb.Empty{}, nil
}

func (a *testAgent) TtyWinResize(context.Context, *agentgrpc.TtyWinResizeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) ListInterfaces(context.Context, *agentgrpc.ListInterfacesRequest) (*agentgrpc.Interfaces, error) {
	return &agentgrpc.Interfaces{}, nil
}

func (a *testAgent) ListRoutes(context.Context, *agentgrpc.ListRoutesRequest) (*agentgrpc.Routes, error) {
	return &agentgrpc.Routes{}, nil
}

func (a *testAgent) AddARPNeighbors(context.Context, *agentgrpc.AddARPNeighborsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) GetIPTables(context.Context, *agentgrpc.GetIPTablesRequest) (*agentgrpc.GetIPTablesResponse, error) {
	return &agentgrpc.GetIPTablesResponse{}, nil
}

func (a *testAgent) SetIPTables(context.Context, *agentgrpc.SetIPTablesRequest) (*agentgrpc.SetIPTablesResponse, error) {
	return &agentgrpc.SetIPTablesResponse{}, nil
}

func (a *testAgent) GetMetrics(context.Context, *agentgrpc.GetMetricsRequest) (*agentgrpc.Metrics, error) {
	return &agentgrpc.Metrics{}, nil
}

func (a *testAgent) MemAgentMemcgSet(context.Context, *agentgrpc.MemAgentMemcgConfig) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) MemAgentCompactSet(context.Context, *agentgrpc.MemAgentCompactConfig) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) DestroySandbox(context.Context, *agentgrpc.DestroySandboxRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) OnlineCPUMem(context.Context, *agentgrpc.OnlineCPUMemRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) ReseedRandomDev(context.Context, *agentgrpc.ReseedRandomDevRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) GetGuestDetails(context.Context, *agentgrpc.GuestDetailsRequest) (*agentgrpc.GuestDetailsResponse, error) {
	return &agentgrpc.GuestDetailsResponse{}, nil
}

func (a *testAgent) MemHotplugByProbe(context.Context, *agentgrpc.MemHotplugByProbeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) SetGuestDateTime(context.Context, *agentgrpc.SetGuestDateTimeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) CopyFile(context.Context, *agentgrpc.CopyFileRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) GetOOMEvent(context.Context, *agentgrpc.GetOOMEventRequest) (*agentgrpc.OOMEvent, error) {
	return &agentgrpc.OOMEvent{}, nil
}

func (a *testAgent) AddSwap(context.Context, *agentgrpc.AddSwapRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) AddSwapPath(context.Context, *agentgrpc.AddSwapPathRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) GetVolumeStats(context.Context, *agentgrpc.VolumeStatsRequest) (*agentgrpc.VolumeStatsResponse, error) {
	return &agentgrpc.VolumeStatsResponse{}, nil
}

func (a *testAgent) ResizeVolume(context.Context, *agentgrpc.ResizeVolumeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *testAgent) SetPolicy(context.Context, *agentgrpc.SetPolicyRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

var _ agentgrpc.AgentServiceService = (*testAgent)(nil)

// testHealth answers grpc.Health with SERVING, the status the demo saw
// (demo/agent-probe/main.go:73).
type testHealth struct{}

func (testHealth) Check(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
	return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
}

func (testHealth) Version(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.VersionCheckResponse, error) {
	return &agentgrpc.VersionCheckResponse{}, nil
}

var _ agentgrpc.HealthService = testHealth{}

// startAgentMuxer listens on a UDS in t.TempDir, answers the CONNECT/OK text
// handshake on every accepted connection, and hands the same connection to a
// real ttrpc.Server serving svc.
//
// accepted counts the connections the muxer served, so a test can assert the
// adapter dials once per port call rather than caching a client.
func startAgentMuxer(t *testing.T, svc agentgrpc.AgentServiceService) (udsPath string, accepted func() int) {
	t.Helper()
	udsPath = filepath.Join(t.TempDir(), "fc.sock")
	ln, err := net.Listen("unix", udsPath)
	if err != nil {
		t.Fatalf("listen %s: %v", udsPath, err)
	}

	var (
		mu   sync.Mutex
		seen int
	)
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			seen++
			mu.Unlock()
			go serveHandshakeThenTTRPC(conn, svc)
		}
	}()

	accepted = func() int {
		mu.Lock()
		defer mu.Unlock()
		return seen
	}
	return udsPath, accepted
}

// serveHandshakeThenTTRPC performs the muxer half of the vsock handshake byte
// by byte (so nothing past the newline is swallowed before ttrpc sees it), then
// serves ttrpc on that same conn. It deliberately leaks the goroutine until the
// process exits: the test's cleanup closes the listener, and a handed-off conn
// is owned by the ttrpc server.
func serveHandshakeThenTTRPC(conn net.Conn, svc agentgrpc.AgentServiceService) {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var line []byte
	buf := make([]byte, 1)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			line = append(line, buf[0])
			if buf[0] == '\n' {
				break
			}
		}
		if err != nil {
			_ = conn.Close()
			return
		}
	}
	_ = conn.SetReadDeadline(time.Time{})

	if !bytes.HasPrefix(line, []byte("CONNECT ")) {
		_ = conn.Close()
		return
	}
	if _, err := conn.Write([]byte(fmt.Sprintf("OK %d\n", agentTestHostPort))); err != nil {
		_ = conn.Close()
		return
	}

	srv, err := ttrpc.NewServer()
	if err != nil {
		_ = conn.Close()
		return
	}
	agentgrpc.RegisterAgentServiceService(srv, svc)
	// WaitReady opens with a grpc.Health Check; without that service
	// registered the call fails with Unimplemented and readiness could never be
	// reached.
	agentgrpc.RegisterHealthService(srv, &testHealth{})
	// A single-connection listener: the conn is already accepted by the muxer,
	// so Serve must serve it in place instead of creating a second socket.
	_ = srv.Serve(context.Background(), &oneConnListener{conn: conn, stop: make(chan struct{})})
}

// oneConnListener yields exactly one already-accepted connection, then blocks
// until closed.
type oneConnListener struct {
	conn net.Conn
	once bool
	stop chan struct{}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	if !l.once {
		l.once = true
		return l.conn, nil
	}
	<-l.stop
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error {
	select {
	case <-l.stop:
	default:
		close(l.stop)
	}
	return nil
}

func (l *oneConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

// testMachine is a ports.Machine whose only meaningful field is the vsock path.
type testMachine struct {
	vsockPath string
	network   model.Attachment
}

func (m *testMachine) Ref() model.MachineRef { return 1 }

func (m *testMachine) ConsoleLogs() []string { return nil }

func (m *testMachine) VsockPath() string { return m.vsockPath }

func (m *testMachine) GuestNetwork() model.Attachment { return m.network }

var _ ports.Machine = (*testMachine)(nil)

// testAttachment is the canonical /30 the demo ran: guest .2, host TAP .1.
// The MAC is the one Firecracker was configured with in the demo
// (aa:fc:00:00:00:01), so a payload built from it is byte-identical in that
// field to the working run.
func testAttachment() model.Attachment {
	att, err := model.NewAttachment(model.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap0",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		panic("testAttachment: " + err.Error())
	}
	return att
}

// withAgentTimeout bounds every assertion so a reader that never reaches EOF
// fails the test instead of hanging the suite.
func withAgentTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}
