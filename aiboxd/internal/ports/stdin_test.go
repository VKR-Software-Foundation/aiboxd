package ports_test

import (
	"context"
	"testing"

	"aiboxd/internal/ports"
)

// bridgeStdin is a compile-time probe of the stdin port, for the same reason
// bridgeStream is one: a signature change must break this package's build rather
// than an adapter's.
//
// The shape it pins is the one the guest protocol forces. kata-agent's
// WriteStreamRequest carries NO offset (agent.pb.go:1611-1619: ContainerId,
// ExecId, Data), so "skip what you already have" cannot be a parameter: it has
// to be the caller's bookkeeping. The port therefore takes the bytes to send and
// returns how many the guest accepted, and closing is a SEPARATE verb because
// kata has a separate RPC for it (CloseStdinRequest, agent.pb.go:1831-1838).
type bridgeStdin struct{}

func (bridgeStdin) WriteStdin(_ context.Context, _ ports.Machine, _ string, data []byte) (int, error) {
	return len(data), nil
}

func (bridgeStdin) CloseStdin(_ context.Context, _ ports.Machine, _ string) error { return nil }

var _ ports.StdinWriter = bridgeStdin{}

// TestStdinWriterIsTwoVerbs: writing and closing are different RPCs with
// different failure modes, and a single verb with a "close" flag would make
// "close with an empty body" indistinguishable from "write nothing", which is a
// request the wire contract explicitly sends (close:true with no data,
// command.js:337-349).
func TestStdinWriterIsTwoVerbs(t *testing.T) {
	var w ports.StdinWriter = bridgeStdin{}

	// The return value is the count accepted BY THIS CALL, not a running total:
	// the total belongs to the caller's ledger, because only the caller knows
	// what it has already sent (the guest keeps no position).
	n, err := w.WriteStdin(context.Background(), nil, "exec-1", []byte("hello"))
	if err != nil {
		t.Fatalf("WriteStdin: %v", err)
	}
	if n != 5 {
		t.Fatalf("WriteStdin returned %d, want the 5 bytes accepted by this call", n)
	}
	if err := w.CloseStdin(context.Background(), nil, "exec-1"); err != nil {
		t.Fatalf("CloseStdin: %v", err)
	}
}
