package ports_test

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/ports"
)

// bridgeStreamer is a compile-time probe of the port: it exists so that a
// signature change to ExecStreamer or ExecStream fails this package's build,
// rather than failing it in an adapter after somebody has already written to the
// old shape.
//
// It asserts the three properties the port exists for and nothing else: Start is
// bounded by a context, the two streams are receive-only channels, and the exit
// code is a separate call.
type bridgeStreamer struct{}

func (bridgeStreamer) Start(ctx context.Context, _ ports.Machine, _ ports.Command) (ports.ExecStream, error) {
	_ = ctx
	return nil, errors.New("not implemented")
}

var _ ports.ExecStreamer = bridgeStreamer{}

// bridgeStream is the ExecStream half of the same probe.
//
// Wait takes a context on purpose: a caller waiting for the exit code must be
// able to give up (an HTTP handler serving a cancelled request) WITHOUT the
// guest process being killed, which is why the context is here and not on Start
// only.
type bridgeStream struct{}

func (bridgeStream) Stdout() <-chan []byte { return nil }
func (bridgeStream) Stderr() <-chan []byte { return nil }
func (bridgeStream) Wait(context.Context) (ports.ExecResult, error) {
	return ports.ExecResult{}, nil
}
func (bridgeStream) Close() error { return nil }

// ContainerID and ExecID are HERE, on the compile-time probe, because they are
// part of the same contract: the stdin route names a running process by the
// guest's keys, and a stream that cannot report them forces the HTTP layer to
// keep the handle — which the command registry deliberately does not do
// (command_registry.go). Adding them removes the need for a second way to reach
// a command.
func (bridgeStream) ContainerID() string { return "" }
func (bridgeStream) ExecID() string      { return "" }

var _ ports.ExecStream = bridgeStream{}

// TestExecStreamPortShapeIsIncremental pins the single property that rules out
// the obvious wrong answer: a method returning []byte would only deliver output
// after the process exited, which is exactly what the streaming HTTP path cannot
// use. A channel that carries each chunk as it arrives is the shape; both
// streams must be channels, and both must be send-side closed by the adapter, so
// they are declared receive-only here.
func TestExecStreamPortShapeIsIncremental(t *testing.T) {
	var s ports.ExecStream = bridgeStream{}

	// Receive-only in the port means a caller cannot close them; the adapter
	// owns that, and receives the EOF signal from the channel itself.
	var out <-chan []byte = s.Stdout()
	var errc <-chan []byte = s.Stderr()
	if out != nil || errc != nil {
		t.Fatal("probe stream returned non-nil channels; the shape assertion is inert")
	}
}
