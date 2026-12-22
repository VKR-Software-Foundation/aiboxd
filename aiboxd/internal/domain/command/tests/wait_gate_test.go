package tests

import (
	"context"
	"sync"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// gatedWaitStreamer wraps an ExecStreamer so the stream's Wait signals that it
// has been entered and then blocks until the test releases it. It lets a test
// hold Wait outstanding deterministically instead of sleeping for a delay.
type gatedWaitStreamer struct {
	inner       command.ExecStreamer
	waitStarted chan struct{}
	waitRelease <-chan struct{}
}

func (s *gatedWaitStreamer) Start(ctx context.Context, m sandbox.Machine, c command.Command) (command.ExecStream, error) {
	inner, err := s.inner.Start(ctx, m, c)
	if err != nil {
		return nil, err
	}
	return &gatedWaitStream{
		ExecStream:  inner,
		waitStarted: s.waitStarted,
		waitRelease: s.waitRelease,
	}, nil
}

type gatedWaitStream struct {
	command.ExecStream
	waitStarted chan struct{}
	waitRelease <-chan struct{}
	waitOnce    sync.Once
}

func (s *gatedWaitStream) Wait(ctx context.Context) (command.ExecResult, error) {
	if s.waitStarted != nil {
		s.waitOnce.Do(func() { close(s.waitStarted) })
	}
	select {
	case <-s.waitRelease:
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
	return s.ExecStream.Wait(ctx)
}
