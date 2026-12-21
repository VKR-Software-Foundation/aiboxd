package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/composition/wiring"
	"aiboxd/internal/domain/sandbox"
	"context"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/adapters/outbound/runtime/kata"
	cmdp "aiboxd/internal/domain/command"
)

// fileSystem is the fs-route wiring decision, tested without a server so the
// decision is asserted directly rather than through an HTTP round trip.
//
// THE DEFECT IT GUARDS (first half): serveHTTP set the command runner and the
// stop runner only, so the fs channel was never wired and the fs routes answered
// 501 in the binary while their handlers were bound.
//
// THE DEFECT IT GUARDS (second half): fs/write used to be wired SEPARATELY, to a
// cmdp.FileWriter backed by kata CopyFile. That port was selected by the same
// backend rule — and it was still wrong, because what it delivered was a copy
// into the GUEST's shared directory, which no container's mount namespace
// contains. The session's own fs/read then answered 404 for the path fs/write
// had just reported success for. There is no longer a second selection to keep
// in step: one channel, one mechanism, one namespace.
//
// It is wired for the real backend and deliberately left UNSET for the fake: the
// in-memory fake has no guest, and the handler's unset branch answers a TYPED 501
// (handlers_fs.go:85-87 -> errorf(CodeNotImplemented) -> statusForCode -> 501),
// not a nil-interface panic.

// stubAgent is a cmdp.GuestAgent that is not the kata agent, so the selection can be
// shown to be about the BACKEND and not about what happens to satisfy the
// interface.
type stubAgent struct{ calls int }

func (a *stubAgent) WaitReady(context.Context, sandbox.Machine) error { return nil }

func (a *stubAgent) Provision(context.Context, sandbox.Machine, sandbox.GuestSpec) error { return nil }

// Resume is Provision's sibling on the port; this double is only about wiring,
// so it behaves the same.
func (a *stubAgent) Resume(context.Context, sandbox.Machine, sandbox.GuestSpec) error { return nil }

// Sync is a no-op: nothing here owns a disk.
func (a *stubAgent) Sync(context.Context, sandbox.Machine) error { return nil }

func (a *stubAgent) Exec(context.Context, sandbox.Machine, cmdp.Command) (cmdp.ExecResult, error) {
	a.calls++
	return cmdp.ExecResult{}, nil
}

var _ cmdp.GuestAgent = (*stubAgent)(nil)

// TestFileSystemIsWiredForTheRealBackend: the real backend hands the agent to
// SetFileSystem, so fs/write, fs/read and fs/mkdir issue their commands through
// the same channel the command route uses.
func TestFileSystemIsWiredForTheRealBackend(t *testing.T) {
	a := kata.NewAgent(0)
	got := wiring.FileSystem(options.BackendReal, a)
	if got == nil {
		t.Fatal("wiring.FileSystem(real) = nil: the fs routes would answer 501 in the binary " +
			"while their handlers are bound")
	}
	if _, isKata := got.(*kata.Agent); !isKata {
		t.Fatalf("wiring.FileSystem(real) = %T, want the *kata.Agent the agent port also uses: a "+
			"second object would be a second dialler", got)
	}
}

// TestFileWriterIsUnsetForTheFakeBackend: the fake backend has no guest, so the
// fs routes answer a typed 501 and NOT a scripted success.
//
// This is the named gate the operator listed. It keeps its name and its meaning:
// an agent handed to fileSystem under fake must still yield nil even though it
// satisfies cmdp.GuestAgent, because a route that answered 200 with a scripted
// double's bytes would be a false success — the same class of lie the CopyFile
// path told when it reported a write no container could see.
//
// It also asserts that nothing reached the supplied agent: the decision is made
// at wiring time, before a request exists.
func TestFileWriterIsUnsetForTheFakeBackend(t *testing.T) {
	if got := wiring.FileSystem(options.BackendFake, fake.NewAgent(fake.NewRecorder())); got != nil {
		t.Fatalf("wiring.FileSystem(fake) = %T, want nil: the in-memory fake has no guest; the "+
			"routes answer a typed 501 for an unset channel", got)
	}

	stub := &stubAgent{}
	if got := wiring.FileSystem(options.BackendFake, stub); got != nil {
		t.Fatalf("wiring.FileSystem(fake) = %T even though the agent satisfies cmdp.GuestAgent; "+
			"the fake backend must not claim to serve files from a guest", got)
	}
	if stub.calls != 0 {
		t.Fatalf("the supplied agent was exercised %d times; nothing may reach it under fake",
			stub.calls)
	}
}
