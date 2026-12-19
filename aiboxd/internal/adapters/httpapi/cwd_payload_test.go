package httpapi_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/containerd/ttrpc"
	"google.golang.org/protobuf/types/known/emptypb"

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/adapters/httpapi"
	"aiboxd/internal/adapters/kata"
	"aiboxd/internal/adapters/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
	"aiboxd/internal/app"
	"aiboxd/internal/domain"
)

// This file is the anti-drop pin for cwd.
//
// The defect class it guards is "a field the wire accepts that the guest never
// sees": cwd is read off the POST .../cmd body, and if any hop between the
// handler and the kata payload forgets it, nothing fails. The command simply
// runs in the payload's default directory, and `make conformance` still passes
// because the fake ignores ports.Command.Dir entirely.
//
// So this test spans the hops that the per-layer tests cannot: a real HTTP
// request against a real server, wired to the REAL kata adapter, over a stub
// agent that speaks the real vsock handshake and ttrpc framing. It then reads
// Cwd off the ExecProcessRequest that adapter actually sent over the wire. A
// layer that drops cwd fails here and nowhere else.
//
// The proto field is verified rather than assumed: ExecProcessRequest.Process is
// a grpc.Process (protocols/grpc/oci.pb.go:159-176) whose field 6 is
//
//	Cwd string `protobuf:"bytes,6,opt,name=Cwd,proto3" json:"Cwd,omitempty"`
//
// i.e. Process.Cwd, documented as "the current working directory for the
// process and must be relative to the container's root".

// cwdGuestPort is kata-agent's DEFAULT_AGENT_VSOCK_PORT.
const cwdGuestPort = 1024

// cwdHostPort is the port the stub muxer reports in its handshake reply.
const cwdHostPort = 5300000

// TestCwdReachesTheKataPayload is the whole-path assertion.
//
// The value is deliberately not the payload's default: execProcess sets
// Process.Cwd to "/" (payloads.go:577) before the adapter overrides it, so a
// working directory of "/" would be indistinguishable from a dropped one.
func TestCwdReachesTheKataPayload(t *testing.T) {
	const wantCwd = "/vercel/sandbox/work/sub"

	stub := newCwdAgent()
	udsPath := startCwdMuxer(t, stub)

	rec := fake.NewRecorder()
	deps := app.Deps{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Agent:     fake.NewAgent(rec),
		Artifacts: fake.NewArtifactStore(rec),
		IDs:       fake.NewIDs(),
		// The kata adapter is the real ports.ExecStreamer, so this exercises
		// the production translation of ports.Command.Dir rather than a fake
		// that ignores it.
		Stream: kata.NewAgent(cwdGuestPort),
	}
	deps.Machines = app.NewMachines()
	deps.Locks = app.NewLocks()
	// The explicit-snapshot port and its registry are validated by Deps, so a
	// fixture that left them nil could not construct a use case at all.
	deps.Snapshots = fake.NewSnapshotStore(rec)
	deps.Registry = app.NewSnapshotRegistry()

	// The admission counter is the repo this fixture's creates write to, so
	// Deps.validate has a counter and the count is the real one. The limit stays
	// unconfigured: this test is about the guest's working directory.
	repo := app.NewRepo()
	deps.Sandboxes = repo
	createUC := app.NewCreateSandbox(deps)
	imageMap, err := httpapi.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	srv := httpapi.NewSandboxServer(createUC, repo, imageMap, serverOptions())
	srv.SetCommandRunner(app.NewRunCommand(deps, repo))

	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	sb, err := createUC.CreateSandbox(context.Background(), app.CreateCommand{
		Image: "vercel/sandbox/universal:latest",
		// A resolver is required by the use case; this test exercises the exec
		// cwd, not DNS, and the fakes only record the value.
		DNS: []string{"203.0.113.9"},
	})
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	repo.Put(sb)

	// Create already registered the machine handle in deps.Machines
	// (create.go:149). Its VsockPath is the fake runtime's, not the stub
	// muxer's, so it is replaced with a handle that carries the SAME ref — the
	// ref is how the app resolves the handle from the aggregate — but points at
	// the stub.
	deps.Machines.Put(stubMachine{ref: sb.MachineRef(), udsPath: udsPath})

	// The first boot's session id is "sess_" + sandbox id (domain.SessionID).
	sessionID := "sess_" + sb.ID()

	body := `{"command":"pwd","args":[],"cwd":"` + wantCwd + `","env":{},"sudo":false,"wait":true,"logs":true}`
	req, err := http.NewRequest(http.MethodPost,
		ts.URL+"/v2/sandboxes/sessions/"+sessionID+"/cmd", strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	authorize(t, req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST cmd: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST cmd status = %d, want 200; body: %s", resp.StatusCode, bodyBytes)
	}
	// execReq is the ExecProcessRequest the kata adapter actually sent; named
	// apart from req, which is the HTTP request this test now builds itself.
	execReq := stub.last()
	if execReq == nil {
		t.Fatal("the kata adapter never sent an ExecProcessRequest")
	}
	proc := execReq.GetProcess()
	if proc == nil {
		t.Fatal("ExecProcessRequest carries no Process")
	}
	if got := proc.GetCwd(); got != wantCwd {
		t.Fatalf("ExecProcessRequest.Process.Cwd = %q, want %q\n"+
			"cwd was specified on POST .../cmd and is what the guest chdirs to; a "+
			"different value means a hop between the handler and the payload dropped "+
			"it, and the guest runs in the payload default (%q) with no error",
			got, wantCwd, "/")
	}
}

// cwdAgent is the stub AgentService. Only ExecProcess is meaningful; everything
// else satisfies the generated interface so the server can serve.
type cwdAgent struct {
	mu      sync.Mutex
	execReq *agentgrpc.ExecProcessRequest
}

func newCwdAgent() *cwdAgent { return &cwdAgent{} }

func (a *cwdAgent) last() *agentgrpc.ExecProcessRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.execReq
}

func (a *cwdAgent) CreateSandbox(context.Context, *agentgrpc.CreateSandboxRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) CreateContainer(context.Context, *agentgrpc.CreateContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) StartContainer(context.Context, *agentgrpc.StartContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) ExecProcess(_ context.Context, req *agentgrpc.ExecProcessRequest) (*emptypb.Empty, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.execReq = req
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) WaitProcess(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
	return &agentgrpc.WaitProcessResponse{Status: 0}, nil
}

func (a *cwdAgent) ReadStdout(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
	return &agentgrpc.ReadStreamResponse{}, nil
}

func (a *cwdAgent) ReadStderr(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
	return &agentgrpc.ReadStreamResponse{}, nil
}

func (a *cwdAgent) RemoveContainer(context.Context, *agentgrpc.RemoveContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) SignalProcess(context.Context, *agentgrpc.SignalProcessRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) UpdateContainer(context.Context, *agentgrpc.UpdateContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) UpdateEphemeralMounts(context.Context, *agentgrpc.UpdateEphemeralMountsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) StatsContainer(context.Context, *agentgrpc.StatsContainerRequest) (*agentgrpc.StatsContainerResponse, error) {
	return &agentgrpc.StatsContainerResponse{}, nil
}

func (a *cwdAgent) PauseContainer(context.Context, *agentgrpc.PauseContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) ResumeContainer(context.Context, *agentgrpc.ResumeContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) RemoveStaleVirtiofsShareMounts(context.Context, *agentgrpc.RemoveStaleVirtiofsShareMountsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) GetDiagnosticData(context.Context, *agentgrpc.GetDiagnosticDataRequest) (*agentgrpc.GetDiagnosticDataResponse, error) {
	return &agentgrpc.GetDiagnosticDataResponse{}, nil
}

func (a *cwdAgent) WriteStdin(context.Context, *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error) {
	return &agentgrpc.WriteStreamResponse{}, nil
}

func (a *cwdAgent) CloseStdin(context.Context, *agentgrpc.CloseStdinRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) TtyWinResize(context.Context, *agentgrpc.TtyWinResizeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) UpdateInterface(context.Context, *agentgrpc.UpdateInterfaceRequest) (*protocols.Interface, error) {
	return nil, nil
}

func (a *cwdAgent) ListInterfaces(context.Context, *agentgrpc.ListInterfacesRequest) (*agentgrpc.Interfaces, error) {
	return &agentgrpc.Interfaces{}, nil
}

func (a *cwdAgent) UpdateRoutes(context.Context, *agentgrpc.UpdateRoutesRequest) (*agentgrpc.Routes, error) {
	return nil, nil
}

func (a *cwdAgent) ListRoutes(context.Context, *agentgrpc.ListRoutesRequest) (*agentgrpc.Routes, error) {
	return &agentgrpc.Routes{}, nil
}

func (a *cwdAgent) AddARPNeighbors(context.Context, *agentgrpc.AddARPNeighborsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) GetIPTables(context.Context, *agentgrpc.GetIPTablesRequest) (*agentgrpc.GetIPTablesResponse, error) {
	return &agentgrpc.GetIPTablesResponse{}, nil
}

func (a *cwdAgent) SetIPTables(context.Context, *agentgrpc.SetIPTablesRequest) (*agentgrpc.SetIPTablesResponse, error) {
	return &agentgrpc.SetIPTablesResponse{}, nil
}

func (a *cwdAgent) GetMetrics(context.Context, *agentgrpc.GetMetricsRequest) (*agentgrpc.Metrics, error) {
	return &agentgrpc.Metrics{}, nil
}

func (a *cwdAgent) MemAgentMemcgSet(context.Context, *agentgrpc.MemAgentMemcgConfig) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) MemAgentCompactSet(context.Context, *agentgrpc.MemAgentCompactConfig) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) DestroySandbox(context.Context, *agentgrpc.DestroySandboxRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) OnlineCPUMem(context.Context, *agentgrpc.OnlineCPUMemRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) ReseedRandomDev(context.Context, *agentgrpc.ReseedRandomDevRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) GetGuestDetails(context.Context, *agentgrpc.GuestDetailsRequest) (*agentgrpc.GuestDetailsResponse, error) {
	return &agentgrpc.GuestDetailsResponse{}, nil
}

func (a *cwdAgent) MemHotplugByProbe(context.Context, *agentgrpc.MemHotplugByProbeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) SetGuestDateTime(context.Context, *agentgrpc.SetGuestDateTimeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) CopyFile(context.Context, *agentgrpc.CopyFileRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) GetOOMEvent(context.Context, *agentgrpc.GetOOMEventRequest) (*agentgrpc.OOMEvent, error) {
	return &agentgrpc.OOMEvent{}, nil
}

func (a *cwdAgent) AddSwap(context.Context, *agentgrpc.AddSwapRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) AddSwapPath(context.Context, *agentgrpc.AddSwapPathRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) GetVolumeStats(context.Context, *agentgrpc.VolumeStatsRequest) (*agentgrpc.VolumeStatsResponse, error) {
	return &agentgrpc.VolumeStatsResponse{}, nil
}

func (a *cwdAgent) ResizeVolume(context.Context, *agentgrpc.ResizeVolumeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *cwdAgent) SetPolicy(context.Context, *agentgrpc.SetPolicyRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

var _ agentgrpc.AgentServiceService = (*cwdAgent)(nil)

// cwdHealth answers the readiness Check the adapter sends before its first
// command; without it WaitReady could never succeed.
type cwdHealth struct{}

func (cwdHealth) Check(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
	return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
}

func (cwdHealth) Version(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.VersionCheckResponse, error) {
	return &agentgrpc.VersionCheckResponse{}, nil
}

var _ agentgrpc.HealthService = cwdHealth{}

// startCwdMuxer listens on a UDS, answers the CONNECT/OK handshake on every
// accepted connection and hands the same conn to a real ttrpc.Server serving
// svc. It mirrors the in-package harness (kata/agent_test.go:350) so nothing on
// the adapter's path is faked.
func startCwdMuxer(t *testing.T, svc agentgrpc.AgentServiceService) string {
	t.Helper()
	udsPath := filepath.Join(t.TempDir(), "fc.sock")
	ln, err := net.Listen("unix", udsPath)
	if err != nil {
		t.Fatalf("listen %s: %v", udsPath, err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveCwdHandshakeThenTTRPC(conn, svc)
		}
	}()
	return udsPath
}

// serveCwdHandshakeThenTTRPC performs the muxer half of the vsock handshake byte
// by byte, then serves ttrpc on that same connection.
func serveCwdHandshakeThenTTRPC(conn net.Conn, svc agentgrpc.AgentServiceService) {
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
	if _, err := conn.Write([]byte(fmt.Sprintf("OK %d\n", cwdHostPort))); err != nil {
		_ = conn.Close()
		return
	}

	srv, err := ttrpc.NewServer()
	if err != nil {
		_ = conn.Close()
		return
	}
	agentgrpc.RegisterAgentServiceService(srv, svc)
	agentgrpc.RegisterHealthService(srv, cwdHealth{})
	_ = srv.Serve(context.Background(), &cwdOneConn{conn: conn, stop: make(chan struct{})})
}

// cwdOneConn yields exactly one already-accepted connection, then blocks until
// closed.
type cwdOneConn struct {
	conn net.Conn
	once bool
	stop chan struct{}
}

func (l *cwdOneConn) Accept() (net.Conn, error) {
	if !l.once {
		l.once = true
		return l.conn, nil
	}
	<-l.stop
	return nil, net.ErrClosed
}

func (l *cwdOneConn) Close() error {
	select {
	case <-l.stop:
	default:
		close(l.stop)
	}
	return nil
}

func (l *cwdOneConn) Addr() net.Addr { return l.conn.LocalAddr() }

// stubMachine is the ports.Machine the app's Machines map hands the adapter. Its
// VsockPath is the stub muxer, so the real adapter dials it. It carries the ref
// the aggregate stored, because that ref is the lookup key in app.Machines.
type stubMachine struct {
	ref     domain.MachineRef
	udsPath string
}

func (m stubMachine) Ref() domain.MachineRef          { return m.ref }
func (m stubMachine) ConsoleLogs() []string           { return nil }
func (m stubMachine) VsockPath() string               { return m.udsPath }
func (m stubMachine) GuestNetwork() domain.Attachment { return domain.Attachment{} }
