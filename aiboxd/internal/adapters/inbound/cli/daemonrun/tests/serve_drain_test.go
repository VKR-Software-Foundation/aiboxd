package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"
)

// drainGateStream is a minimal ExecStream whose output channels are already at
// EOF and whose Wait blocks until release. It is what makes ServeHTTP's
// post-Shutdown Drain observable.
type drainGateStream struct {
	release <-chan struct{}
	closed  chan struct{}
	once    sync.Once

	mu     sync.Mutex
	closes int
}

func (s *drainGateStream) Stdout() <-chan []byte {
	ch := make(chan []byte)
	close(ch)
	return ch
}

func (s *drainGateStream) Stderr() <-chan []byte {
	ch := make(chan []byte)
	close(ch)
	return ch
}

func (s *drainGateStream) ContainerID() string { return "ctr-drain" }
func (s *drainGateStream) ExecID() string      { return "exec-drain" }

func (s *drainGateStream) Wait(ctx context.Context) (command.ExecResult, error) {
	select {
	case <-s.release:
		return command.ExecResult{ExitCode: 0}, nil
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
}

func (s *drainGateStream) Close() error {
	s.mu.Lock()
	s.closes++
	s.mu.Unlock()
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *drainGateStream) closeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes
}

type drainGateStreamer struct {
	stream command.ExecStream
}

func (s *drainGateStreamer) Start(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error) {
	return s.stream, nil
}

// TestServeHTTPShutdownWaitsForDetachedDrain: after http.Server.Shutdown the
// daemon must wait for tracked detached stream work under the same bounded
// shutdown timeout, so a detached command answered 200 still records Finish and
// Close before ServeHTTP returns.
func TestServeHTTPShutdownWaitsForDetachedDrain(t *testing.T) {
	rec := fake.NewRecorder()
	repo := sandbox.NewRepo()
	agent := fake.NewAgent(rec)
	machines := sandbox.NewMachines()
	locks := sandbox.NewLocks()
	sbDeps := sandbox.Deps{
		Runtime:    fake.NewRuntime(rec),
		Network:    fake.NewNetwork(rec),
		GuestAgent: agent,
		Artifacts:  fake.NewArtifactStore(rec),
		IDs:        fake.NewIDs(),
		Machines:   machines,
		Locks:      locks,
		Sandboxes:  repo,
	}
	release := make(chan struct{})
	stream := &drainGateStream{release: release, closed: make(chan struct{})}
	cmdDeps := command.Deps{
		Deps:    sbDeps,
		Control: agent,
		Stream:  &drainGateStreamer{stream: stream},
	}
	snapDeps := snapshot.Deps{
		Deps:      sbDeps,
		Snapshots: fake.NewSnapshotStore(rec),
		Registry:  snapshot.NewSnapshotRegistry(),
	}
	images, err := daemon.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := make(chan string, 16)
	const token = "test-token"
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- daemonrun.ServeHTTP(ctx, daemonrun.ServeConfig{
			Addr:            "127.0.0.1:0",
			Create:          sandbox.NewCreateSandbox(sbDeps),
			Run:             command.NewRunCommand(cmdDeps, repo),
			Stop:            sandbox.NewStopSandbox(sbDeps, repo),
			Repo:            repo,
			Images:          images,
			Deps:            sbDeps,
			CmdDeps:         cmdDeps,
			SnapDeps:        snapDeps,
			BackendName:     options.BackendFake,
			GIDPolicy:       kernel.GIDRoot,
			AuthToken:       token,
			ChrootBase:      t.TempDir(),
			DNS:             []string{"203.0.113.9"},
			Logw:            channelWriter{ch: logs},
			ShutdownTimeout: 200 * time.Millisecond,
		})
	}()

	var servingLine string
	deadline := time.After(3 * time.Second)
	for servingLine == "" {
		select {
		case line := <-logs:
			if strings.Contains(line, "http://") {
				servingLine = line
			}
		case <-deadline:
			t.Fatal("timed out waiting for the daemon to log its serving address")
		}
	}
	idx := strings.Index(servingLine, "http://")
	base := strings.Fields(servingLine[idx:])[0]

	do := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), method, base+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	createResp := do(http.MethodPost, "/v3/sandboxes",
		`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"drain","ports":[3000]}`)
	createBody, err := io.ReadAll(createResp.Body)
	_ = createResp.Body.Close()
	if err != nil {
		t.Fatalf("read create response: %v", err)
	}
	if createResp.StatusCode != http.StatusOK {
		t.Fatalf("create status = %d; body %s", createResp.StatusCode, createBody)
	}
	var created daemon.CreateSandboxResponse
	if err := json.Unmarshal(createBody, &created); err != nil {
		t.Fatalf("decode create: %v; body %s", err, createBody)
	}

	cmdResp := do(http.MethodPost, "/v2/sandboxes/sessions/"+created.Session.ID+"/cmd",
		`{"command":"sleep","args":[],"env":{},"sudo":false}`)
	cmdBody, err := io.ReadAll(cmdResp.Body)
	_ = cmdResp.Body.Close()
	if err != nil {
		t.Fatalf("read command response: %v", err)
	}
	if cmdResp.StatusCode != http.StatusOK {
		t.Fatalf("detached command status = %d; body %s", cmdResp.StatusCode, cmdBody)
	}

	cancel()
	select {
	case err := <-serveDone:
		if err == nil {
			t.Fatal("ServeHTTP returned nil while the detached stream was still draining")
		}
		if !errors.Is(err, context.DeadlineExceeded) ||
			!strings.Contains(err.Error(), "wait for detached command streams to drain") {
			t.Fatalf("ServeHTTP returned %v, want the detached-drain deadline exceeded", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not return after the shutdown timeout while the detached stream was still blocked")
	}
	if got := stream.closeCount(); got != 0 {
		t.Fatalf("Close called %d times while Wait was still blocked, want 0", got)
	}

	close(release)
	select {
	case <-stream.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the detached drain did not close the stream after Wait was released")
	}
	if got := stream.closeCount(); got != 1 {
		t.Fatalf("Close called %d times, want exactly once", got)
	}
}
