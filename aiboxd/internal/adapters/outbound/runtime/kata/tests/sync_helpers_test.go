package tests

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"testing"
)

// syncExec is the only command Sync is allowed to run or to wait on. Asserted as
// a value rather than as a prefix because a `sync` that ran something else (the
// old busybox `/bin/sync` on a guest without it, or a shell with an unbounded
// argument list) would still "look" like a sync in the call log.
func syncExec(t *testing.T, stub *testAgent, index int) *agentgrpc.ExecProcessRequest {
	t.Helper()
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if index >= len(stub.calls) {
		t.Fatalf("stub received %d calls, want one at index %d", len(stub.calls), index)
	}
	req, ok := stub.calls[index].req.(*agentgrpc.ExecProcessRequest)
	if !ok {
		t.Fatalf("call %d is %s (%T), want the sync's ExecProcess", index, stub.calls[index].method, stub.calls[index].req)
	}
	return req
}

// containsMethod reports whether method is among the stub's calls.
func containsMethod(calls []string, method string) bool {
	for _, c := range calls {
		if c == method {
			return true
		}
	}
	return false
}

// containsAlreadyExists reports whether err carries a gRPC AlreadyExists code
// anywhere in its chain. It is needed because the transport wraps the code with
// its own context, and errors.Is against a freshly built status error is
// status-specific in ways this assertion must not depend on.
func containsAlreadyExists(err error) bool {
	for err != nil {
		if s, ok := status.FromError(err); ok && s.Code() == codes.AlreadyExists {
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
