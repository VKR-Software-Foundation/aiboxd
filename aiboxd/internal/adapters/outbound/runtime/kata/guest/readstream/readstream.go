package readstream

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
	"context"
	"fmt"
	"sync"
)

// readChunkBytes is the Len requested on every ReadStdout/ReadStderr call. The
// proven demo used 4096 (demo/agent-probe/main.go:441).
const readChunkBytes uint32 = 4096

// ReadStreamChunks reads one stream until the agent answers with an EMPTY
// response, handing each non-empty chunk to emit.
//
// It is the shared loop behind both output paths: ReadUntilEmpty accumulates the
// chunks into one buffer for Exec, and the streaming path forwards them as they
// arrive. The EOF rule therefore cannot drift between the two — an edit here
// changes both, which is the point of extracting it.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:817-895: the agent reads a
// nonblocking pipe inside a `select!` against an exit notifier, so a read with no
// data buffered BLOCKS rather than returning empty, and an empty response appears
// only at process exit, after a 500 ms drain. An empty response is EOF and
// nothing else.
//
// The reader MUST stop on the FIRST empty response. It must not poll, sleep and
// retry, and must not use WaitProcess as the terminator: a retrying reader would
// truncate or duplicate output and turn a clean EOF into an unbounded loop.
// TestAgentReadsUntilAnEmptyResponse and TestStreamReaderStopsOnTheFirstEmptyResponse
// pin the stop.
//
// emit receives the guest's slice as returned. Emitters that retain it past the
// call must copy; the protobuf response is not reused here, so this is a
// property of the caller, not of the loop.
func ReadStreamChunks(ctx context.Context, c *transport.Client, service, method, ctrID, execID string, emit func([]byte) error) error {
	for {
		var resp agentgrpc.ReadStreamResponse
		req := &agentgrpc.ReadStreamRequest{ContainerId: ctrID, ExecId: execID, Len: readChunkBytes}
		if err := c.Call(ctx, service, method, req, &resp); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		data := resp.GetData()
		if len(data) == 0 {
			// EOF. Stop here — see the doc comment above.
			return nil
		}
		if err := emit(data); err != nil {
			return err
		}
	}
}

// ReadUntilEmpty reads one stream to EOF and returns everything it produced.
func ReadUntilEmpty(ctx context.Context, c *transport.Client, service, method, ctrID, execID string) ([]byte, error) {
	var out []byte
	err := ReadStreamChunks(ctx, c, service, method, ctrID, execID, func(chunk []byte) error {
		out = append(out, chunk...)
		return nil
	})
	return out, err
}

// ReadBoth drains stdout and stderr to EOF concurrently and returns the bytes
// each stream produced.
//
// Concurrency is required, not an optimisation: ReadStdout and ReadStderr each
// BLOCK inside the agent until data is available or the process exits
// (rpc.rs:817-895). Run sequentially, a blocking stdout read would starve
// stderr, and a process writing enough stderr to fill that pipe would deadlock
// against a reader that is still waiting on stdout.
//
// A failure from either stream is returned, joined, so neither failure is lost;
// the peer goroutine's context is cancelled by the same ctx that bounds the
// call, so it cannot outlive the caller.
func ReadBoth(ctx context.Context, c *transport.Client, service, ctrID, execID string) (stdout, stderr []byte, err error) {
	var wg sync.WaitGroup
	var (
		outBytes, errBytes []byte
		outErr, errErr     error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		outBytes, outErr = ReadUntilEmpty(ctx, c, service, "ReadStdout", ctrID, execID)
	}()
	go func() {
		defer wg.Done()
		errBytes, errErr = ReadUntilEmpty(ctx, c, service, "ReadStderr", ctrID, execID)
	}()
	wg.Wait()

	if err := ErrorsJoin(outErr, errErr); err != nil {
		return nil, nil, err
	}
	return outBytes, errBytes, nil
}

// ErrorsJoin returns the first non-nil error, or nil when both are nil, and
// keeps both messages so neither stream's failure is hidden.
func ErrorsJoin(a, b error) error {
	switch {
	case a != nil && b != nil:
		return fmt.Errorf("%w; %w", a, b)
	case a != nil:
		return a
	default:
		return b
	}
}
