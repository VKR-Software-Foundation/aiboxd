package guest

import (
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/runtime/kata/transport"
	"context"
	"fmt"
	"sync"
)

// readStreamChunks reads one stream until the agent answers with an EMPTY
// response, handing each non-empty chunk to emit.
//
// It is the shared loop behind both output paths: readUntilEmpty accumulates the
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
func readStreamChunks(ctx context.Context, c *transport.Client, method, ctrID, execID string, emit func([]byte) error) error {
	for {
		var resp agentgrpc.ReadStreamResponse
		req := &agentgrpc.ReadStreamRequest{ContainerId: ctrID, ExecId: execID, Len: readChunkBytes}
		if err := c.Call(ctx, agentService, method, req, &resp); err != nil {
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

// readUntilEmpty reads one stream to EOF and returns everything it produced.
func readUntilEmpty(ctx context.Context, c *transport.Client, method, ctrID, execID string) ([]byte, error) {
	var out []byte
	err := readStreamChunks(ctx, c, method, ctrID, execID, func(chunk []byte) error {
		out = append(out, chunk...)
		return nil
	})
	return out, err
}

// readBoth drains stdout and stderr to EOF concurrently and returns the bytes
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
func readBoth(ctx context.Context, c *transport.Client, ctrID, execID string) (stdout, stderr []byte, err error) {
	var wg sync.WaitGroup
	var (
		outBytes, errBytes []byte
		outErr, errErr     error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		outBytes, outErr = readUntilEmpty(ctx, c, "ReadStdout", ctrID, execID)
	}()
	go func() {
		defer wg.Done()
		errBytes, errErr = readUntilEmpty(ctx, c, "ReadStderr", ctrID, execID)
	}()
	wg.Wait()

	if err := errorsJoin(outErr, errErr); err != nil {
		return nil, nil, err
	}
	return outBytes, errBytes, nil
}

// errorsJoin returns the first non-nil error, or nil when both are nil, and
// keeps both messages so neither stream's failure is hidden.
func errorsJoin(a, b error) error {
	switch {
	case a != nil && b != nil:
		return fmt.Errorf("%w; %w", a, b)
	case a != nil:
		return a
	default:
		return b
	}
}
