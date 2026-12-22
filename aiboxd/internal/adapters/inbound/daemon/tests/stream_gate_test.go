package tests

import (
	"context"
	"sync"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// streamerFunc adapts a function to command.ExecStreamer for tests that want
// one specific gated stream instead of the shared fake's script.
type streamerFunc func(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error)

func (f streamerFunc) Start(ctx context.Context, m sandbox.Machine, c command.Command) (command.ExecStream, error) {
	return f(ctx, m, c)
}

// gatedStream is an ExecStream whose output channels and Wait the test drives.
// It is how the streaming tests keep a command running while they assert what
// the handler has already delivered.
type gatedStream struct {
	stdout      chan []byte
	stderr      chan []byte
	waitRelease chan struct{}
	waitStarted chan struct{}
	exitCode    kernel.ExitCode
	waitErr     error
	waitOnce    sync.Once
	closeOnce   sync.Once
	mu          sync.Mutex
	closes      int
}

func newGatedStream() *gatedStream {
	return &gatedStream{
		stdout:      make(chan []byte, 1),
		stderr:      make(chan []byte, 1),
		waitRelease: make(chan struct{}),
		waitStarted: make(chan struct{}),
	}
}

func (s *gatedStream) closeAll() {
	s.closeOnce.Do(func() {
		close(s.stdout)
		close(s.stderr)
		close(s.waitRelease)
	})
}

func (s *gatedStream) Stdout() <-chan []byte { return s.stdout }
func (s *gatedStream) Stderr() <-chan []byte { return s.stderr }
func (s *gatedStream) ContainerID() string   { return "ctr-gated" }
func (s *gatedStream) ExecID() string        { return "exec-gated" }

func (s *gatedStream) Wait(ctx context.Context) (command.ExecResult, error) {
	if s.waitStarted != nil {
		s.waitOnce.Do(func() { close(s.waitStarted) })
	}
	select {
	case <-s.waitRelease:
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
	if s.waitErr != nil {
		return command.ExecResult{}, s.waitErr
	}
	return command.ExecResult{ExitCode: s.exitCode}, nil
}

func (s *gatedStream) Close() error {
	s.mu.Lock()
	s.closes++
	s.mu.Unlock()
	return nil
}

func (s *gatedStream) closeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes
}

// wireStreamer replaces the harness's command streamer with streamer, keeping
// the rest of the wiring (repo, machines, locks, runtime) the same.
func (h *harness) wireStreamer(streamer command.ExecStreamer) {
	deps := command.Deps{
		Deps: sandbox.Deps{
			Runtime:    h.runtime,
			Network:    fake.NewNetwork(h.rec),
			GuestAgent: h.agent,
			Artifacts:  h.artifacts,
			IDs:        fake.NewIDs(),
			Machines:   h.machines,
			Locks:      h.locks,
			Sandboxes:  h.repo,
		},
		Control: h.agent,
		Stream:  streamer,
	}
	h.srv.SetCommandRunner(command.NewRunCommand(deps, h.repo))
}

// wireOneStream wires streamer so every command start returns the one stream.
func (h *harness) wireOneStream(stream command.ExecStream) {
	h.wireStreamer(streamerFunc(func(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error) {
		return stream, nil
	}))
}
