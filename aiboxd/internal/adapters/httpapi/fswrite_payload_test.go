package httpapi_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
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

// This file is the anti-drop pin for the fs/write route, asserted over the REAL
// wire: a real HTTP request against a real server, wired to the REAL kata
// adapter, over a stub agent that speaks the real vsock handshake and ttrpc
// framing.
//
// WHAT CHANGED AND WHY: this file used to assert the CopyFileRequests the adapter
// sent, i.e. that each tar entry became a CopyFile to
// /run/kata-containers/shared/containers/<path>. Those assertions pinned the
// DELIVERY MECHANISM, and the mechanism was the defect — that path is a guest
// path no container can see. They were replaced by assertions on the exec the
// adapter actually sends to the container (ExecProcess), which is the mechanism
// fs/read and fs/mkdir were already using successfully.
//
// Everything that is a PROTOCOL contract rather than a mechanism is kept verbatim:
// the x-cwd base, the "{}" success body and its content type, the 400 +
// path_escapes_base refusal, the "nothing written before a refusal" rule, and the
// behaviour of an entry with a traversal. Those are what the SDK parses.
//
// The proto is verified rather than assumed. ExecProcessRequest carries
// ContainerId, ExecId and Process{Args, Env, Cwd, User, ...}, and the bytes are
// delivered by the command those args name.
//
// and the SDK's request is api-client.js:386-409 -> write-file-archive.js:
// POST .../fs/write, content-type application/gzip, x-cwd: extractDir, and a
// tar.gz whose entry names are RELATIVE to extractDir
// (utils/normalizePath.js:16-21). The captured exchange confirms it:
// capture.jsonl:7 sends x-cwd "/" with a tar whose one entry is "tmp/hello.txt".

// fsWriteGuestPort is kata-agent's DEFAULT_AGENT_VSOCK_PORT.
const fsWriteGuestPort = 1024

// fsWriteHostPort is the port the stub muxer reports in its handshake reply.
const fsWriteHostPort = 5300001

// TestFsWriteDeliversEveryEntryInsideTheContainer writes a tar with a directory
// entry, a file inside it and a second file at the cwd root, then asserts that
// every entry reached the CONTAINER — through ExecProcess on the agent the same
// adapter uses — at the path the archive named.
//
// The cwd is deliberately NOT "/": an implementation that ignored x-cwd and
// joined everything to "/" would still pass with extractDir "/", exactly as the
// payload's default Cwd "/" masks a dropped cwd. A non-default
// base makes the difference observable.
//
// WHAT THIS NO LONGER DOES: it does not assert a CopyFileRequest, because there
// is no CopyFile. The bytes travel in the exec's argv, so the assertion is that
// the command names the resolved path and that the payload decodes back to the
// entry's content.
func TestFsWriteDeliversEveryEntryInsideTheContainer(t *testing.T) {
	const base = "/home/user/project"

	stub := newFsWriteAgent()
	udsPath := startFsWriteMuxer(t, stub)

	rec := fake.NewRecorder()
	deps := app.Deps{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Agent:     fake.NewAgent(rec),
		Artifacts: fake.NewArtifactStore(rec),
		IDs:       fake.NewIDs(),
		Stream:    kata.NewAgent(fsWriteGuestPort),
	}
	deps.Machines = app.NewMachines()
	deps.Locks = app.NewLocks()
	// The explicit-snapshot port and its registry are validated by Deps, so a
	// fixture that left them nil could not construct a use case at all.
	deps.Snapshots = fake.NewSnapshotStore(rec)
	deps.Registry = app.NewSnapshotRegistry()

	// The admission counter is the repo this fixture's creates write to, so
	// Deps.validate has a counter and the count is the real one. The limit stays
	// unconfigured: these tests are about fs/write, not capacity.
	repo := app.NewRepo()
	deps.Sandboxes = repo
	createUC := app.NewCreateSandbox(deps)
	imageMap, err := httpapi.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	srv := httpapi.NewSandboxServer(createUC, repo, imageMap, serverOptions())
	srv.SetCommandRunner(app.NewRunCommand(deps, repo))
	// fs/write goes through the SAME agent seam the command runner does: the
	// kata adapter is the real implementation of it, and the machine registry
	// is the one create already populated.
	srv.SetFileSystem(kata.NewAgent(fsWriteGuestPort), deps.Machines)

	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	sb, err := createUC.CreateSandbox(context.Background(), app.CreateCommand{
		Image: "vercel/sandbox/universal:latest",
		// A resolver is required by the use case (a guest with none fails every
		// name lookup); these tests exercise fs/write, not DNS, and the fakes
		// only record the value.
		DNS: []string{"203.0.113.9"},
	})
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	repo.Put(sb)
	deps.Machines.Put(fsWriteMachine{ref: sb.MachineRef(), udsPath: udsPath})

	sessionID := "sess_" + sb.ID()

	archive := buildTarGz(t, []tarEntry{
		{name: "src", typ: tar.TypeDir, mode: 0o755},
		{name: "src/main.go", typ: tar.TypeReg, mode: 0o644, data: []byte("package main\n")},
		{name: "README.md", typ: tar.TypeReg, mode: 0o600, data: []byte("# hi\n")},
	})

	req, err := http.NewRequest(http.MethodPost,
		ts.URL+"/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("x-cwd", base)
	authorize(t, req)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST fs/write: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST fs/write status = %d, want 200; body: %s", resp.StatusCode, body)
	}

	execs := stub.execs()
	// A directory entry needs no exec of its own: the file commands create their
	// parents with mkdir -p, which is what the old CopyFile path got from the
	// agent's mkdir_all (rpc.rs:2356-2373). Each small file is open + one chunk
	// + install, so two files are six execs and no more.
	if len(stub.isolatedExecs()) != 6 {
		t.Fatalf("the container received %d ExecProcess calls, want 6 (open, chunk, install "+
			"for each of 2 files); got %+v", len(stub.isolatedExecs()), stub.isolatedExecs())
	}
	for _, want := range []struct{ path, content string }{
		{base + "/src/main.go", "package main\n"},
		{base + "/README.md", "# hi\n"},
	} {
		cmds := execs[want.path]
		if len(cmds) == 0 {
			t.Fatalf("no exec addresses %q; the container received: %v", want.path, execs)
		}
		got, ok := decodeDeliveredContent(cmds)
		if !ok {
			t.Fatalf("the execs for %q carry no decodable payload: %v", want.path, cmds)
		}
		if got != want.content {
			t.Errorf("content delivered to %q = %q, want %q", want.path, got, want.content)
		}
	}
}

// execs maps each resolved path the ExecProcess commands address to the command
// texts of that FILE's delivery, in call order, so a test can ask "what was
// delivered to THIS path".
//
// A file's delivery is OPEN + one APPEND per chunk + INSTALL. Only the open and
// the install name the entry (as parent and target); the appends name the
// STAGING path. Grouping is therefore per delivery: a command belongs to the
// file whose staging path it names, and the install — the one command naming the
// target — pulls its file's appends in with it.
//
// It is keyed on the delivered paths rather than on call order: the mechanism is
// free to batch or order files as it likes, and a test that pinned the order
// would be pinning an implementation detail instead of a delivery.
func (a *fsWriteAgent) execs() map[string][]string {
	a.mu.Lock()
	defer a.mu.Unlock()

	// First pass: staging path -> entry path, learned from each install command
	// (the only one that names both).
	stagingOf := map[string]string{}
	for _, req := range a.ex {
		joined := strings.Join(req.GetProcess().GetArgs(), " ")
		stage, target, ok := parseInstall(joined)
		if ok {
			stagingOf[stage] = target
		}
	}

	out := make(map[string][]string)
	for _, req := range a.ex {
		joined := strings.Join(req.GetProcess().GetArgs(), " ")
		for stage, target := range stagingOf {
			if strings.Contains(joined, stage) || strings.Contains(joined, target) {
				out[target] = append(out[target], joined)
				break
			}
		}
	}
	return out
}

// parseInstall splits `<…> chmod -- <mode> '<staging>' && mv -f -- '<staging>' '<target>'`
// into the staging path and the target, so a test can group a file's execs.
func parseInstall(joined string) (staging, target string, ok bool) {
	i := strings.Index(joined, "mv -f -- '")
	if i < 0 {
		return "", "", false
	}
	rest := joined[i+len("mv -f -- '"):]
	j := strings.Index(rest, "'")
	if j < 0 {
		return "", "", false
	}
	staging = rest[:j]
	rest = strings.TrimPrefix(rest[j+1:], " '")
	k := strings.Index(rest, "'")
	if k < 0 {
		return "", "", false
	}
	return staging, rest[:k], true
}

// decodeDeliveredContent lifts the base64 payloads out of the commands that
// address a path and concatenates the decoded chunks, so the assertion is on the
// BYTES the container would write rather than on the encoding.
//
// A file is delivered by several execs (open, one append per chunk, install), so
// this reads every append targeting the same staging file, in call order, and
// joins them: that is exactly what the guest's `>>` produces.
func decodeDeliveredContent(cmds []string) (string, bool) {
	var out []byte
	found := false
	for _, cmd := range cmds {
		rest := cmd
		for {
			i := strings.Index(rest, "printf %s '")
			if i < 0 {
				break
			}
			rest = rest[i+len("printf %s '"):]
			j := strings.Index(rest, "'")
			if j < 0 {
				return "", false
			}
			data, err := base64.StdEncoding.DecodeString(rest[:j])
			if err != nil {
				return "", false
			}
			out = append(out, data...)
			found = true
			rest = rest[j:]
		}
	}
	return string(out), found
}

// TestFsWriteRejectsPathTraversal asserts a tar entry that escapes the base is
// refused with a named error, and that NOTHING was written: a traversal that is
// detected only after the escaping file was created has not been prevented.
func TestFsWriteRejectsPathTraversal(t *testing.T) {
	const base = "/home/user/project"

	stub := newFsWriteAgent()
	udsPath := startFsWriteMuxer(t, stub)

	rec := fake.NewRecorder()
	deps := app.Deps{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Agent:     fake.NewAgent(rec),
		Artifacts: fake.NewArtifactStore(rec),
		IDs:       fake.NewIDs(),
		Stream:    kata.NewAgent(fsWriteGuestPort),
	}
	deps.Machines = app.NewMachines()
	deps.Locks = app.NewLocks()
	// The explicit-snapshot port and its registry are validated by Deps, so a
	// fixture that left them nil could not construct a use case at all.
	deps.Snapshots = fake.NewSnapshotStore(rec)
	deps.Registry = app.NewSnapshotRegistry()

	// The admission counter is the repo this fixture's creates write to, so
	// Deps.validate has a counter and the count is the real one. The limit stays
	// unconfigured: these tests are about fs/write, not capacity.
	repo := app.NewRepo()
	deps.Sandboxes = repo
	createUC := app.NewCreateSandbox(deps)
	imageMap, err := httpapi.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	srv := httpapi.NewSandboxServer(createUC, repo, imageMap, serverOptions())
	srv.SetFileSystem(kata.NewAgent(fsWriteGuestPort), deps.Machines)

	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	sb, err := createUC.CreateSandbox(context.Background(), app.CreateCommand{
		Image: "vercel/sandbox/universal:latest",
		// A resolver is required by the use case (a guest with none fails every
		// name lookup); these tests exercise fs/write, not DNS, and the fakes
		// only record the value.
		DNS: []string{"203.0.113.9"},
	})
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	repo.Put(sb)
	deps.Machines.Put(fsWriteMachine{ref: sb.MachineRef(), udsPath: udsPath})
	sessionID := "sess_" + sb.ID()

	archive := buildTarGz(t, []tarEntry{
		{name: "inside.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("ok\n")},
		{name: "../../etc/evil.conf", typ: tar.TypeReg, mode: 0o644, data: []byte("pwned\n")},
	})

	req, err := http.NewRequest(http.MethodPost,
		ts.URL+"/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("x-cwd", base)
	authorize(t, req)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST fs/write: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST fs/write status = %d, want 400; body: %s", resp.StatusCode, body)
	}
	if code := errorCode(t, body); code != "path_escapes_base" {
		t.Fatalf("error.code = %q, want %q; body: %s", code, "path_escapes_base", body)
	}
	// The traversal is refused BEFORE anything is written, so the container sees
	// nothing at all — not even the legitimate first entry.
	if n := len(stub.isolatedExecs()); n != 0 {
		t.Fatalf("the container received %d ExecProcess calls for a refused archive; want 0", n)
	}
}

// errorCode lifts error.code out of the envelope the SDK parses.
func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	const key = `"code":"`
	i := strings.Index(string(body), key)
	if i < 0 {
		t.Fatalf("no error.code in body: %s", body)
	}
	rest := string(body)[i+len(key):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		t.Fatalf("unterminated error.code in body: %s", body)
	}
	return rest[:j]
}

// TestFsWriteAnswersTheEmptyObjectTheSDKParses pins the success body.
//
// writeFileArchive ends with parseOrThrow(EmptyResponse, response)
// (write-file-archive.js), and EmptyResponse is `z.object({})`
// (api-client/validators.js:164). The captured success body is exactly "{}"
// with content-type application/json (capture.jsonl:8), so anything richer is a
// shape the SDK was never proven to accept.
func TestFsWriteAnswersTheEmptyObjectTheSDKParses(t *testing.T) {
	stub := newFsWriteAgent()
	udsPath := startFsWriteMuxer(t, stub)

	rec := fake.NewRecorder()
	deps := app.Deps{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Agent:     fake.NewAgent(rec),
		Artifacts: fake.NewArtifactStore(rec),
		IDs:       fake.NewIDs(),
		Stream:    kata.NewAgent(fsWriteGuestPort),
	}
	deps.Machines = app.NewMachines()
	deps.Locks = app.NewLocks()
	// The explicit-snapshot port and its registry are validated by Deps, so a
	// fixture that left them nil could not construct a use case at all.
	deps.Snapshots = fake.NewSnapshotStore(rec)
	deps.Registry = app.NewSnapshotRegistry()

	// The admission counter is the repo this fixture's creates write to, so
	// Deps.validate has a counter and the count is the real one. The limit stays
	// unconfigured: these tests are about fs/write, not capacity.
	repo := app.NewRepo()
	deps.Sandboxes = repo
	createUC := app.NewCreateSandbox(deps)
	imageMap, err := httpapi.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	srv := httpapi.NewSandboxServer(createUC, repo, imageMap, serverOptions())
	srv.SetFileSystem(kata.NewAgent(fsWriteGuestPort), deps.Machines)

	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	sb, err := createUC.CreateSandbox(context.Background(), app.CreateCommand{
		Image: "vercel/sandbox/universal:latest",
		// A resolver is required by the use case (a guest with none fails every
		// name lookup); these tests exercise fs/write, not DNS, and the fakes
		// only record the value.
		DNS: []string{"203.0.113.9"},
	})
	if err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	repo.Put(sb)
	deps.Machines.Put(fsWriteMachine{ref: sb.MachineRef(), udsPath: udsPath})
	sessionID := "sess_" + sb.ID()

	archive := buildTarGz(t, []tarEntry{
		{name: "tmp/hello.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("hello world\n")},
	})
	req, err := http.NewRequest(http.MethodPost,
		ts.URL+"/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("x-cwd", "/")
	authorize(t, req)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST fs/write: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if got := strings.TrimSpace(string(body)); got != "{}" {
		t.Errorf("body = %q, want %q (EmptyResponse is z.object({}), validators.js:164)", got, "{}")
	}
}

// --- tar fixture -----------------------------------------------------------

type tarEntry struct {
	name string
	typ  byte
	mode int64
	data []byte
}

// buildTarGz produces a gzipped tar the way the SDK's FileWriter does
// (file-writer.js:78-91): entry name, size, mode; no uid/gid, which the tar
// writer leaves zero.
func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     e.name,
			Mode:     e.mode,
			Typeflag: e.typ,
			Size:     int64(len(e.data)),
		}); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatalf("tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// --- stub agent ------------------------------------------------------------

// fsWriteAgent is the stub AgentService. Only ExecProcess is meaningful — that is
// what fs/write now sends, and it is the same RPC fs/read and fs/mkdir use.
// CopyFile is still implemented, because the generated interface requires it, but
// it records into its own slice: a test can therefore assert that the route did
// NOT fall back to the guest-shared-dir copy, which is the defect this suite
// exists for.
type fsWriteAgent struct {
	mu sync.Mutex
	ex []*agentgrpc.ExecProcessRequest
	cp []*agentgrpc.CopyFileRequest
}

func newFsWriteAgent() *fsWriteAgent { return &fsWriteAgent{} }

// isolatedExecs is ExecProcess minus the empty Shell fields the adapter sets: the
// request carries ContainerId, ExecId and Process{Args, Env, Cwd, User}, and the
// bytes live in Args.
func (a *fsWriteAgent) isolatedExecs() []*agentgrpc.ExecProcessRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*agentgrpc.ExecProcessRequest(nil), a.ex...)
}

// copies exposes the CopyFile calls, so a test can assert there were none.
func (a *fsWriteAgent) copies() []*agentgrpc.CopyFileRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*agentgrpc.CopyFileRequest(nil), a.cp...)
}

func (a *fsWriteAgent) CopyFile(_ context.Context, req *agentgrpc.CopyFileRequest) (*emptypb.Empty, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cp = append(a.cp, req)
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) CreateSandbox(context.Context, *agentgrpc.CreateSandboxRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) CreateContainer(context.Context, *agentgrpc.CreateContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) StartContainer(context.Context, *agentgrpc.StartContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) ExecProcess(_ context.Context, req *agentgrpc.ExecProcessRequest) (*emptypb.Empty, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ex = append(a.ex, req)
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) WaitProcess(context.Context, *agentgrpc.WaitProcessRequest) (*agentgrpc.WaitProcessResponse, error) {
	return &agentgrpc.WaitProcessResponse{Status: 0}, nil
}

func (a *fsWriteAgent) ReadStdout(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
	return &agentgrpc.ReadStreamResponse{}, nil
}

func (a *fsWriteAgent) ReadStderr(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error) {
	return &agentgrpc.ReadStreamResponse{}, nil
}

func (a *fsWriteAgent) RemoveContainer(context.Context, *agentgrpc.RemoveContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) SignalProcess(context.Context, *agentgrpc.SignalProcessRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) UpdateContainer(context.Context, *agentgrpc.UpdateContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) UpdateEphemeralMounts(context.Context, *agentgrpc.UpdateEphemeralMountsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) StatsContainer(context.Context, *agentgrpc.StatsContainerRequest) (*agentgrpc.StatsContainerResponse, error) {
	return &agentgrpc.StatsContainerResponse{}, nil
}

func (a *fsWriteAgent) PauseContainer(context.Context, *agentgrpc.PauseContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) ResumeContainer(context.Context, *agentgrpc.ResumeContainerRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) RemoveStaleVirtiofsShareMounts(context.Context, *agentgrpc.RemoveStaleVirtiofsShareMountsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) GetDiagnosticData(context.Context, *agentgrpc.GetDiagnosticDataRequest) (*agentgrpc.GetDiagnosticDataResponse, error) {
	return &agentgrpc.GetDiagnosticDataResponse{}, nil
}

func (a *fsWriteAgent) WriteStdin(context.Context, *agentgrpc.WriteStreamRequest) (*agentgrpc.WriteStreamResponse, error) {
	return &agentgrpc.WriteStreamResponse{}, nil
}

func (a *fsWriteAgent) CloseStdin(context.Context, *agentgrpc.CloseStdinRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) TtyWinResize(context.Context, *agentgrpc.TtyWinResizeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) UpdateInterface(context.Context, *agentgrpc.UpdateInterfaceRequest) (*protocols.Interface, error) {
	return nil, nil
}

func (a *fsWriteAgent) ListInterfaces(context.Context, *agentgrpc.ListInterfacesRequest) (*agentgrpc.Interfaces, error) {
	return &agentgrpc.Interfaces{}, nil
}

func (a *fsWriteAgent) UpdateRoutes(context.Context, *agentgrpc.UpdateRoutesRequest) (*agentgrpc.Routes, error) {
	return nil, nil
}

func (a *fsWriteAgent) ListRoutes(context.Context, *agentgrpc.ListRoutesRequest) (*agentgrpc.Routes, error) {
	return &agentgrpc.Routes{}, nil
}

func (a *fsWriteAgent) AddARPNeighbors(context.Context, *agentgrpc.AddARPNeighborsRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) GetIPTables(context.Context, *agentgrpc.GetIPTablesRequest) (*agentgrpc.GetIPTablesResponse, error) {
	return &agentgrpc.GetIPTablesResponse{}, nil
}

func (a *fsWriteAgent) SetIPTables(context.Context, *agentgrpc.SetIPTablesRequest) (*agentgrpc.SetIPTablesResponse, error) {
	return &agentgrpc.SetIPTablesResponse{}, nil
}

func (a *fsWriteAgent) GetMetrics(context.Context, *agentgrpc.GetMetricsRequest) (*agentgrpc.Metrics, error) {
	return &agentgrpc.Metrics{}, nil
}

func (a *fsWriteAgent) MemAgentMemcgSet(context.Context, *agentgrpc.MemAgentMemcgConfig) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) MemAgentCompactSet(context.Context, *agentgrpc.MemAgentCompactConfig) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) DestroySandbox(context.Context, *agentgrpc.DestroySandboxRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) OnlineCPUMem(context.Context, *agentgrpc.OnlineCPUMemRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) ReseedRandomDev(context.Context, *agentgrpc.ReseedRandomDevRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) GetGuestDetails(context.Context, *agentgrpc.GuestDetailsRequest) (*agentgrpc.GuestDetailsResponse, error) {
	return &agentgrpc.GuestDetailsResponse{}, nil
}

func (a *fsWriteAgent) MemHotplugByProbe(context.Context, *agentgrpc.MemHotplugByProbeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) SetGuestDateTime(context.Context, *agentgrpc.SetGuestDateTimeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) GetOOMEvent(context.Context, *agentgrpc.GetOOMEventRequest) (*agentgrpc.OOMEvent, error) {
	return &agentgrpc.OOMEvent{}, nil
}

func (a *fsWriteAgent) AddSwap(context.Context, *agentgrpc.AddSwapRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) AddSwapPath(context.Context, *agentgrpc.AddSwapPathRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) GetVolumeStats(context.Context, *agentgrpc.VolumeStatsRequest) (*agentgrpc.VolumeStatsResponse, error) {
	return &agentgrpc.VolumeStatsResponse{}, nil
}

func (a *fsWriteAgent) ResizeVolume(context.Context, *agentgrpc.ResizeVolumeRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (a *fsWriteAgent) SetPolicy(context.Context, *agentgrpc.SetPolicyRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

var _ agentgrpc.AgentServiceService = (*fsWriteAgent)(nil)

// fsWriteHealth answers the readiness Check the adapter sends before its first
// call; without it no dial could complete.
type fsWriteHealth struct{}

func (fsWriteHealth) Check(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
	return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
}

func (fsWriteHealth) Version(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.VersionCheckResponse, error) {
	return &agentgrpc.VersionCheckResponse{}, nil
}

var _ agentgrpc.HealthService = fsWriteHealth{}

// startFsWriteMuxer listens on a UDS, answers the CONNECT/OK handshake on every
// accepted connection and hands the same conn to a real ttrpc.Server serving
// svc. It mirrors startCwdMuxer so nothing on the adapter's path is faked.
func startFsWriteMuxer(t *testing.T, svc agentgrpc.AgentServiceService) string {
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
			go serveFsWriteHandshakeThenTTRPC(conn, svc)
		}
	}()
	return udsPath
}

func serveFsWriteHandshakeThenTTRPC(conn net.Conn, svc agentgrpc.AgentServiceService) {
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
	if _, err := conn.Write([]byte(fmt.Sprintf("OK %d\n", fsWriteHostPort))); err != nil {
		_ = conn.Close()
		return
	}

	srv, err := ttrpc.NewServer()
	if err != nil {
		_ = conn.Close()
		return
	}
	agentgrpc.RegisterAgentServiceService(srv, svc)
	agentgrpc.RegisterHealthService(srv, fsWriteHealth{})
	_ = srv.Serve(context.Background(), &fsWriteOneConn{conn: conn, stop: make(chan struct{})})
}

type fsWriteOneConn struct {
	conn net.Conn
	once bool
	stop chan struct{}
}

func (l *fsWriteOneConn) Accept() (net.Conn, error) {
	if !l.once {
		l.once = true
		return l.conn, nil
	}
	<-l.stop
	return nil, net.ErrClosed
}

func (l *fsWriteOneConn) Close() error {
	select {
	case <-l.stop:
	default:
		close(l.stop)
	}
	return nil
}

func (l *fsWriteOneConn) Addr() net.Addr { return l.conn.LocalAddr() }

// fsWriteMachine is the ports.Machine the app's Machines map hands the adapter.
type fsWriteMachine struct {
	ref     domain.MachineRef
	udsPath string
}

func (m fsWriteMachine) Ref() domain.MachineRef          { return m.ref }
func (m fsWriteMachine) ConsoleLogs() []string           { return nil }
func (m fsWriteMachine) VsockPath() string               { return m.udsPath }
func (m fsWriteMachine) GuestNetwork() domain.Attachment { return domain.Attachment{} }
