package tests

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/guestfs"
	"aiboxd/internal/domain/sandbox"

	"archive/tar"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// transportFailAgent fails the first exec with a transport error and records
// every later call. A lost response does not prove the guest did not run the
// request, so the handler must still attempt staging cleanup after it.
type transportFailAgent struct {
	calls []command.Command
}

func (a *transportFailAgent) WaitReady(context.Context, sandbox.Machine) error { return nil }

func (a *transportFailAgent) Provision(context.Context, sandbox.Machine, sandbox.GuestSpec) error {
	return nil
}

func (a *transportFailAgent) Resume(context.Context, sandbox.Machine, sandbox.GuestSpec) error {
	return nil
}

func (a *transportFailAgent) Sync(context.Context, sandbox.Machine) error { return nil }

func (a *transportFailAgent) Exec(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecResult, error) {
	a.calls = append(a.calls, cmd)
	if len(a.calls) == 1 {
		return command.ExecResult{}, errors.New("ttrpc: connection closed")
	}
	return command.ExecResult{ExitCode: 0}, nil
}

var _ command.GuestAgent = (*transportFailAgent)(nil)

// TestFsWriteTransportErrorOnOpenExecStillDiscardsStaging pins that a transport
// error on the open exec still triggers the best-effort staging removal: the
// guest may already have run `mkdir -p && : > tmp` before the response was lost,
// so skipping cleanup on i == 0 would leak the staging file in /tmp.
func TestFsWriteTransportErrorOnOpenExecStillDiscardsStaging(t *testing.T) {
	h := newHarness(t)
	agent := &transportFailAgent{}
	h.srv.SetFileSystem(agent, h.machines)
	sess := h.create(t, "fs-write-transport-open").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "x.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")},
	})
	if rec.Code == http.StatusOK {
		t.Fatalf("a transport error on the open exec was reported as success; body = %s", rec.Body.String())
	}
	if len(agent.calls) != 2 {
		t.Fatalf("the guest saw %d execs, want 2 (failed open then staging cleanup): %v",
			len(agent.calls), agent.calls)
	}
	// The staging path is per-call unique, so read it from the open exec rather
	// than recomputing ChunkTmp: cleanup must remove the path THIS call opened.
	open := agent.calls[0].Args[1]
	const marker = ": > '"
	i := strings.Index(open, marker)
	if i < 0 {
		t.Fatalf("open exec %q does not name a staging path", open)
	}
	tmp := open[i+len(marker):]
	if j := strings.Index(tmp, "'"); j >= 0 {
		tmp = tmp[:j]
	}
	want := guestfs.ShScript("rm -f -- " + guestfs.ShellQuote(tmp))
	got := agent.calls[1]
	if got.Path != want.Path || len(got.Args) != len(want.Args) {
		t.Fatalf("cleanup exec = %+v, want %+v", got, want)
	}
	for i := range want.Args {
		if got.Args[i] != want.Args[i] {
			t.Fatalf("cleanup exec args[%d] = %q, want %q", i, got.Args[i], want.Args[i])
		}
	}
}
