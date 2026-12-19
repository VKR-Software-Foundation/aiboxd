package kata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/containerd/ttrpc"
	"google.golang.org/protobuf/types/known/emptypb"

	"aiboxd/internal/adapters/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
	"aiboxd/internal/adapters/kata/transport"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// The suite below is deliberately built the same way as
// transport/vsock_test.go: a unix listener that speaks Firecracker's
// CONNECT/OK handshake, then hands THE SAME connection to a genuine
// ttrpc.Server serving a stub AgentService. Nothing in the adapter's path is
// faked — handshake, ttrpc framing, protobuf encoding, adapter logic and the
// generated stubs are all real, so a test that passes has exercised them
// together rather than mocking the seam that was broken.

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
	network   domain.Attachment
}

func (m *testMachine) Ref() domain.MachineRef          { return 1 }
func (m *testMachine) ConsoleLogs() []string           { return nil }
func (m *testMachine) VsockPath() string               { return m.vsockPath }
func (m *testMachine) GuestNetwork() domain.Attachment { return m.network }

var _ ports.Machine = (*testMachine)(nil)

// withAgentTimeout bounds every assertion so a reader that never reaches EOF
// fails the test instead of hanging the suite.
func withAgentTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// TestProvisionSendsTheProvenSequence pins the full RPC order the demo
// established (demo/agent-probe/main.go:84-148). Each step is a precondition of
// the next, so the order IS the contract:
//
//	CreateSandbox                            (the agent must know its sandbox)
//	UpdateInterface, UpdateRoutes            (address before default route)
//	CreateContainer(pause), StartContainer   (the namespace must exist)
//	CreateContainer(real), StartContainer    (the real container joins it)
//
// CreateSandboxRequest has no Interfaces/Routes field (agent.pb.go:2015-2037),
// which is why the network is two separate RPCs here and not a
// field on the first one.
//
// This replaces TestAgentCreateSandboxSendsTheProvenSequence, which asserted the
// same sequence through the adapter's unexported-looking concrete CreateSandbox.
// Provision is now the only entry point on the port, so it is what is asserted.
func TestProvisionSendsTheProvenSequence(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	want := []string{
		"CreateSandbox",
		"UpdateInterface",
		"UpdateRoutes",
		"CreateContainer",
		"StartContainer",
		"CreateContainer",
		"StartContainer",
	}
	got := stub.methods()
	if len(got) != len(want) {
		t.Fatalf("RPC sequence = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("RPC sequence = %v, want %v", got, want)
		}
	}
}

// TestWaitReadyDoesNotProvision pins the split between waiting and provisioning:
// WaitReady is a liveness gate only. It dials, issues grpc.Health.Check, and
// returns. It must not send any creation RPC, because a second WaitReady that
// re-runs the sequence is the non-idempotency the split exists to remove.
//
// Health is a different ttrpc service from grpc.AgentService, so the stub's
// AgentService call log is empty on success; that emptiness IS the assertion.
func TestWaitReadyDoesNotProvision(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.WaitReady(ctx, m); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	if got := stub.methods(); len(got) != 0 {
		t.Fatalf("WaitReady sent %v, want no AgentService RPC at all: "+
			"the health check is the whole of WaitReady, and provisioning belongs to Provision", got)
	}
	for _, forbidden := range []string{"CreateSandbox", "CreateContainer", "StartContainer", "UpdateInterface", "UpdateRoutes"} {
		if _, ok := stub.payloads[forbidden]; ok {
			t.Fatalf("WaitReady sent %s; it must only check health", forbidden)
		}
	}
}

// TestProvisionUsesTheAppSuppliedSandboxID pins that the guest identity comes
// from the caller, not from the machine. The machine ref is 1 here, so any
// derivation from it (the old strconv.Itoa(int(m.Ref()))) would show up as "1"
// where a real sandbox id was supplied.
func TestProvisionUsesTheAppSuppliedSandboxID(t *testing.T) {
	const (
		sandboxID = "sb-a7f3c2"
		hostname  = "sb-otherend"
	)
	// Two different values on purpose: if Provision collapses them into one
	// field's value, this test still checks each separately below.
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	spec := ports.GuestSpec{SandboxID: sandboxID, Hostname: hostname, Network: testAttachment(),
		ImageConfig: domain.ImageConfig{Cmd: defaultContainerArgs()},
		DNS:         []string{"203.0.113.9"}}
	if err := a.Provision(ctx, m, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	req, ok := stub.last(t, "CreateSandbox").(*agentgrpc.CreateSandboxRequest)
	if !ok {
		t.Fatal("agent did not receive a CreateSandboxRequest")
	}
	if got := req.GetSandboxId(); got != sandboxID {
		t.Fatalf("CreateSandboxRequest.SandboxId = %q, want the app-supplied %q "+
			"(machine ref %d must not be the source)", got, sandboxID, m.Ref())
	}
	if got := req.GetHostname(); got != hostname {
		t.Fatalf("CreateSandboxRequest.Hostname = %q, want the app-supplied %q", got, hostname)
	}
	// The old derivation was the decimal machine ref. If it appears in either
	// field, the identity is still machine-derived.
	if ref := strconv.Itoa(int(m.Ref())); req.GetSandboxId() == ref || req.GetHostname() == ref {
		t.Fatalf("sandbox identity is still derived from the machine ref (%q)", ref)
	}
	if req.GetHostname() == "kata-demo" {
		t.Fatal("hostname is the old hardcoded value, not the GuestSpec's")
	}
}

// testGuestSpec is a GuestSpec with values that are distinguishable from every
// machine-derived value the adapter could accidentally use.
//
// ImageConfig is non-zero because the real container is now BUILT from it:
// CreateContainerFromImage refuses an image with no command, which is correct
// (an empty argv reaches the guest as a failure that names nothing). The argv
// here is the same placeholder shell CreateContainer used to substitute, so the
// RPC-sequence assertions keep describing the proven request.
func testGuestSpec() ports.GuestSpec {
	return ports.GuestSpec{
		SandboxID:   "sb-1",
		Hostname:    "sb-1",
		Network:     testAttachment(),
		ImageConfig: domain.ImageConfig{Cmd: defaultContainerArgs()},
		// DNS is set because Provision REFUSES a spec without resolvers (a guest
		// with an empty resolv.conf fails every name lookup). The value is a
		// documentation address, not a resolver this suite reaches: the stub
		// agent only records the request.
		DNS: []string{"203.0.113.9"},
	}
}

// TestAgentCreateSandboxSendsHostnameAndStorages pins the first RPC of the
// proven sequence: CreateSandbox carries the sandbox id and hostname, and an
// explicitly empty (non-nil) storage list.
func TestAgentCreateSandboxSendsHostnameAndStorages(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	spec := ports.GuestSpec{SandboxID: "sb-1", Hostname: "kata-demo", Network: testAttachment(),
		ImageConfig: domain.ImageConfig{Cmd: defaultContainerArgs()},
		DNS:         []string{"203.0.113.9"}}
	if err := a.Provision(ctx, m, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	got, ok := stub.last(t, "CreateSandbox").(*agentgrpc.CreateSandboxRequest)
	if !ok {
		t.Fatal("agent did not receive a CreateSandboxRequest")
	}
	if got.GetHostname() != "kata-demo" {
		t.Errorf("Hostname = %q, want %q", got.GetHostname(), "kata-demo")
	}
	if got.GetSandboxId() != "sb-1" {
		t.Errorf("SandboxId = %q, want %q", got.GetSandboxId(), "sb-1")
	}
	if n := len(got.GetStorages()); n != 0 {
		t.Errorf("Storages has %d entries, want none: the sandbox has no storage of its own", n)
	}
	if n := len(got.GetDns()); n == 0 {
		t.Error("Dns is empty: the guest has no nameserver, so https://<name> fails with " +
			"\"bad address\"; the agent writes this list to the sandbox resolv.conf")
	}
	if got.GetSandboxPidns() {
		t.Error("CreateSandbox sets SandboxPidns; the pause container is what creates the namespace here")
	}
	// The payload is asserted above. The surrounding sequence, including the
	// network RPCs that must follow it, is pinned by
	// TestProvisionSendsTheProvenSequence.
}

// TestAgentCreatesThePauseContainerBeforeTheRealOne pins the ordering the demo
// proved: the pause container registers the shared pid namespace that the real
// container then joins, so creating the real one first fails in the guest with
// EINVAL joining pidns and ENOMEM forking.
func TestAgentCreatesThePauseContainerBeforeTheRealOne(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	// CreateContainer is called twice; the second container's id tells the two
	// apart, so assert on the ids in arrival order rather than on method names.
	stub.mu.Lock()
	var containerIDs []string
	for _, c := range stub.calls {
		if c.method != "CreateContainer" {
			continue
		}
		req, ok := c.req.(*agentgrpc.CreateContainerRequest)
		if !ok {
			stub.mu.Unlock()
			t.Fatalf("CreateContainer received %T", c.req)
		}
		containerIDs = append(containerIDs, req.GetContainerId())
	}
	stub.mu.Unlock()

	if len(containerIDs) != 2 {
		t.Fatalf("CreateContainer called %d times (%v), want twice: pause then real", len(containerIDs), containerIDs)
	}
	if containerIDs[0] != PauseContainerID {
		t.Fatalf("first CreateContainer id = %q, want the pause container %q; "+
			"the real container cannot join a pid namespace that does not exist yet",
			containerIDs[0], PauseContainerID)
	}
	if containerIDs[1] == PauseContainerID {
		t.Fatalf("second CreateContainer id = %q, want the real container", containerIDs[1])
	}

	// StartContainer must also be pause-first, for the same reason: a created
	// but unstarted pause container registers nothing.
	stub.mu.Lock()
	var started []string
	for _, c := range stub.calls {
		if c.method != "StartContainer" {
			continue
		}
		req, ok := c.req.(*agentgrpc.StartContainerRequest)
		if !ok {
			stub.mu.Unlock()
			t.Fatalf("StartContainer received %T", c.req)
		}
		started = append(started, req.GetContainerId())
	}
	stub.mu.Unlock()
	if len(started) != 2 || started[0] != PauseContainerID {
		t.Fatalf("StartContainer order = %v, want the pause container started first", started)
	}
}

// TestAgentRealContainerCarriesSandboxPidns pins the wire fact that made exec
// work: only the real container sets SandboxPidns, because the pause container
// is the one CREATING the namespace.
func TestAgentRealContainerCarriesSandboxPidns(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	stub.mu.Lock()
	defer stub.mu.Unlock()
	var pause, real *agentgrpc.CreateContainerRequest
	for _, c := range stub.calls {
		if c.method != "CreateContainer" {
			continue
		}
		req := c.req.(*agentgrpc.CreateContainerRequest)
		if req.GetContainerId() == PauseContainerID {
			pause = req
		} else {
			real = req
		}
	}
	if pause == nil || real == nil {
		t.Fatalf("expected both a pause and a real container; got pause=%v real=%v", pause, real)
	}
	if pause.GetSandboxPidns() {
		t.Error("pause container sets SandboxPidns; it is the one creating the namespace")
	}
	if !real.GetSandboxPidns() {
		t.Error("real container does not set SandboxPidns; ExecProcess would fail joining pidns")
	}
}

// TestAgentExitStatusIsTheExitCodeNotARawWaitStatus is the guard against the
// transform a future reader is most likely to add back.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:706 sets
// resp.status = p.exit_code, and src/agent/src/signal.rs:36-37 maps
// WaitStatus::Exited(_, code) => code and Signaled(_, sig, _) => 128 + sig. The
// value on the wire is therefore the exit code itself. A `>>8` (the classic raw
// wait-status decode) would turn exit 1 into 0 AND SIGKILL's 137 into 0 — every
// failure reported as success. Both values below must arrive unchanged.
func TestAgentExitStatusIsTheExitCodeNotARawWaitStatus(t *testing.T) {
	for _, want := range []int32{1, 137} {
		want := want
		t.Run(fmt.Sprintf("status_%d", want), func(t *testing.T) {
			stub := newTestAgent()
			stub.onWait = func(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
				return &agentgrpc.WaitProcessResponse{Status: want}, nil
			}
			udsPath, _ := startAgentMuxer(t, stub)
			a := NewAgent(agentTestGuestPort)
			m := &testMachine{vsockPath: udsPath}

			ctx := withAgentTimeout(t)
			res, err := a.Exec(ctx, m, ports.Command{Path: "/bin/sh", Args: []string{"-c", "exit"}})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if got := int(res.ExitCode); got != int(want) {
				t.Fatalf("ExitCode = %d, want %d (the guest's exit code verbatim; a >>8 would give 0)",
					got, want)
			}
		})
	}
}

// TestAgentReadsUntilAnEmptyResponse pins the EOF rule.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:817-895 reads a nonblocking pipe
// inside a select! against an exit notifier: a read with no data buffered
// BLOCKS, and an empty response appears only at process exit after a 500 ms
// drain. An empty response therefore IS EOF, and the reader must stop on the
// first one — not poll, not sleep, not retry. The read count is
// asserted so a reader that saw the EOF but kept calling is caught too.
func TestAgentReadsUntilAnEmptyResponse(t *testing.T) {
	chunks := [][]byte{[]byte("hello "), []byte("world\n")}

	stub := newTestAgent()
	var stdoutCalls, stderrCalls int
	stub.onStdout = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		if stdoutCalls >= len(chunks) {
			stdoutCalls++
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		data := chunks[stdoutCalls]
		stdoutCalls++
		return &agentgrpc.ReadStreamResponse{Data: data}, nil
	}
	stub.onStderr = func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
		// One chunk, then empty: the same EOF rule must hold on both streams,
		// so stderr must not be left blocking while stdout finishes.
		stub.mu.Lock()
		stderrCalls++
		n := stderrCalls
		stub.mu.Unlock()
		if n > 1 {
			return &agentgrpc.ReadStreamResponse{}, nil
		}
		return &agentgrpc.ReadStreamResponse{Data: []byte("warn\n")}, nil
	}

	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	res, err := a.Exec(ctx, m, ports.Command{Path: "/bin/echo", Args: []string{"hello", "world"}})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got, want := string(res.Stdout), "hello world\n"; got != want {
		t.Fatalf("Stdout = %q, want %q", got, want)
	}
	if got, want := string(res.Stderr), "warn\n"; got != want {
		t.Fatalf("Stderr = %q, want %q", got, want)
	}

	// Two data chunks, then exactly one empty response that terminated the
	// read. A retrying reader would keep counting.
	const wantStdoutCalls = 3
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if stdoutCalls != wantStdoutCalls {
		t.Fatalf("ReadStdout called %d times, want %d (data, data, empty=EOF); "+
			"a reader that treats empty as retry never terminates (it would keep counting until the ctx deadline)",
			stdoutCalls, wantStdoutCalls)
	}
	var stderrReads int
	for _, c := range stub.calls {
		if c.method == "ReadStderr" {
			stderrReads++
		}
	}
	if stderrReads != 2 {
		t.Fatalf("ReadStderr called %d times, want 2 (one chunk, then the empty EOF response ends it)", stderrReads)
	}
}

// TestAgentDoesNotTreatAnEmptyResponseAsAnError pins the other half of the EOF
// rule: the first read of a stream that never wrote anything is empty, and that
// is a normal, zero-byte, successful result — not a channel failure.
func TestAgentDoesNotTreatAnEmptyResponseAsAnError(t *testing.T) {
	stub := newTestAgent() // every read returns an empty response
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	res, err := a.Exec(ctx, m, ports.Command{Path: "/bin/true"})
	if err != nil {
		t.Fatalf("Exec on a stream that only ever returned empty = %v, want nil (empty is EOF, not an error)", err)
	}
	if len(res.Stdout) != 0 || len(res.Stderr) != 0 {
		t.Fatalf("Stdout/Stderr = %q/%q, want both empty", res.Stdout, res.Stderr)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", res.ExitCode)
	}
}

// TestAgentSurfacesGuestStatusAsAnError keeps the guest's own message intact.
// The ttrpc client already turns a non-OK status into an error via
// status.ErrorProto; the adapter must wrap that, never replace it with a
// generic "rpc failed", because the message is the only thing that says why the
// guest refused.
func TestAgentSurfacesGuestStatusAsAnError(t *testing.T) {
	const guestMessage = "failed to create container"
	const noSuchFile = "no such file or directory"

	stub := newTestAgent()
	stub.onCreateCtr = func(context.Context, *agentgrpc.CreateContainerRequest) error {
		return fmt.Errorf("failed to create container: %w", errors.New(noSuchFile))
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	err := a.Provision(ctx, m, testGuestSpec())
	if err == nil {
		t.Fatal("Provision = nil error, want the guest's failure surfaced")
	}
	if !strings.Contains(err.Error(), guestMessage) || !strings.Contains(err.Error(), noSuchFile) {
		t.Fatalf("err = %v, want it to contain the guest's message %q", err, guestMessage+": "+noSuchFile)
	}
	// The method that failed must be named, or an operator cannot tell which
	// step of the sequence broke.
	if !strings.Contains(err.Error(), "CreateContainer") {
		t.Fatalf("err = %v, want it to name the failing RPC", err)
	}
}

// TestAgentCallHonoursContextCancellation proves the caller's ctx reaches the
// RPC. A blocking handler plus a short ctx must return a context error, not
// hang; every method uses the caller's context and never a background one.
func TestAgentCallHonoursContextCancellation(t *testing.T) {
	stub := newTestAgent()
	entered := make(chan struct{}, 1)
	stub.onCreateSandbox = func(ctx context.Context, _ *agentgrpc.CreateSandboxRequest) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- a.Provision(ctx, m, testGuestSpec())
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the RPC never reached the agent")
	}
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Provision = nil error after cancellation, want a context error")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want it to wrap context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Provision did not return after the context was cancelled; a background context would hang here")
	}
}

// TestAgentDialFailureIsTheTransportsNamedError keeps the failure classification
// that makes "the VM's agent is not there yet" distinguishable from "the call
// failed". The named error must survive the adapter's wrapping.
func TestAgentDialFailureIsTheTransportsNamedError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.sock")
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: missing}

	ctx := withAgentTimeout(t)
	err := a.Provision(ctx, m, testGuestSpec())
	if err == nil {
		t.Fatal("Provision on a machine whose socket does not exist = nil error")
	}
	if !errors.Is(err, transport.ErrDial) {
		t.Fatalf("err = %v, want it to wrap transport.ErrDial", err)
	}
}

// TestAgentDialsOncePerPortCall pins the documented trade: a fresh connection
// (and handshake) per call, so a dead VM cannot leave a cached client to
// invalidate. Two port calls therefore accept two connections.
func TestAgentDialsOncePerPortCall(t *testing.T) {
	stub := newTestAgent()
	udsPath, accepted := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, err := a.Exec(ctx, m, ports.Command{Path: "/bin/true"}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got := accepted(); got != 2 {
		t.Fatalf("muxer accepted %d connections for 2 port calls, want 2 (one dial per call)", got)
	}
}

// TestAgentPassesCommandPathArgsEnvAndDir pins the translation from
// ports.Command to the guest argv and environment. Args are appended to Path,
// which is what argv[0] must be for the binary to see its own name.
func TestAgentPassesCommandPathArgsEnvAndDir(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	ctx := withAgentTimeout(t)
	_, err := a.Exec(ctx, m, ports.Command{
		Path: "/bin/sh",
		Args: []string{"-c", "echo hi"},
		Env:  []string{"A=1", "B=2"},
		Dir:  "/work",
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}

	req, ok := stub.last(t, "ExecProcess").(*agentgrpc.ExecProcessRequest)
	if !ok {
		t.Fatal("agent did not receive an ExecProcessRequest")
	}
	if req.GetContainerId() != containerID {
		t.Errorf("ContainerId = %q, want %q", req.GetContainerId(), containerID)
	}
	proc := req.GetProcess()
	if proc == nil {
		t.Fatal("ExecProcessRequest carries no Process")
	}
	wantArgs := []string{"/bin/sh", "-c", "echo hi"}
	if len(proc.GetArgs()) != len(wantArgs) {
		t.Fatalf("Args = %v, want %v", proc.GetArgs(), wantArgs)
	}
	for i := range wantArgs {
		if proc.GetArgs()[i] != wantArgs[i] {
			t.Fatalf("Args[%d] = %q, want %q", i, proc.GetArgs()[i], wantArgs[i])
		}
	}
	if got := proc.GetEnv(); len(got) != 2 || got[0] != "A=1" || got[1] != "B=2" {
		t.Errorf("Env = %v, want [A=1 B=2]", got)
	}
	if proc.GetCwd() != "/work" {
		t.Errorf("Cwd = %q, want /work", proc.GetCwd())
	}
	if proc.GetTerminal() {
		t.Error("Terminal = true; this adapter is not a PTY and a TTY exec has no stdin pipe")
	}
}

// TestAgentUpdateInterfacePrecedesUpdateRoutes pins the network ordering the
// demo proved: `ip route add default via <host>` is meaningless until eth0 has
// an address, so the interface RPC goes first and a failure aborts before the
// route is attempted.
func TestAgentUpdateInterfacePrecedesUpdateRoutes(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	att := testAttachment()
	m := &testMachine{vsockPath: udsPath, network: att}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	// The interface payload must be built from the machine's own attachment,
	// never re-derived, so the VMM config and the guest cannot disagree.
	ifaceReq, ok := stub.last(t, "UpdateInterface").(*agentgrpc.UpdateInterfaceRequest)
	if !ok {
		t.Fatal("agent did not receive an UpdateInterfaceRequest")
	}
	if got := ifaceReq.GetInterface().GetHwAddr(); got != att.MAC {
		t.Errorf("UpdateInterface HwAddr = %q, want the machine's MAC %q", got, att.MAC)
	}
	if got := ifaceReq.GetInterface().GetIPAddresses()[0].GetAddress(); got != att.IP {
		t.Errorf("UpdateInterface address = %q, want %q", got, att.IP)
	}

	methods := stub.methods()
	ifIdx, routeIdx := -1, -1
	for i, name := range methods {
		if name == "UpdateInterface" && ifIdx < 0 {
			ifIdx = i
		}
		if name == "UpdateRoutes" && routeIdx < 0 {
			routeIdx = i
		}
	}
	if ifIdx < 0 || routeIdx < 0 {
		t.Fatalf("methods = %v, want both UpdateInterface and UpdateRoutes", methods)
	}
	if ifIdx > routeIdx {
		t.Fatalf("UpdateRoutes ran before UpdateInterface (%v); a default route over an address-less "+
			"interface is rejected in the guest", methods)
	}
}
