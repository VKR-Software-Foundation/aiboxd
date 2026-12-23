package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/command"
	commandusecase "aiboxd/internal/domain/command/usecase"
	"aiboxd/internal/domain/sandbox"

	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The RACING half of the session state contract.
//
// shared.RefuseSession answers a request that ARRIVES at a sandbox which cannot
// serve it. These are the runs where the sandbox was Ready when the handler read
// it and moved DURING the use case: the refusal is produced there
// (sandbox.Assess) and returned joined with the transport failure —
// errors.Join(stateErr, err) in domain/command/usecase/run_command.go:58, and the
// same join in exec.go for the fs commands.
//
// The join is what makes the route's own mapper the only place the code can come
// from. httpx.ErrorStatus's sentinel table DOES reach a joined error (errors.Is
// traverses it), but it never runs: once a mapper has wrapped the error in
// *httpx.APIError, ErrorStatus matches errors.As FIRST and answers
// StatusForCode(CodeInternal) — 500. So a mapper missing an arm cannot be rescued
// downstream, and the client retries a condition only the sandbox can clear.
//
// Status and code are both asserted: withResume retries 410 and the two 422s, and
// never retries a 409.

// stateRefusals is the table every session route owes a raced request, minus
// ErrSandboxStopped, which the routes already map.
var stateRefusals = []struct {
	name   string
	err    error
	status int
	code   string
}{
	{"stopping", sandbox.ErrSandboxStopping, http.StatusUnprocessableEntity, httpx.CodeSandboxStopping},
	{"snapshotting", sandbox.ErrSandboxSnapshotting, http.StatusUnprocessableEntity, httpx.CodeSandboxSnapshotting},
	{"not resumable", sandbox.ErrSandboxNotResumable, http.StatusConflict, httpx.CodeSandboxNotResumable},
}

// racingStreamer is the ExecStreamer that loses the race on purpose: Start
// moves the sandbox to the target state and then refuses, which is the window
// between the handler's Ready check (shared.SessionForServing) and the use
// case's post-failure re-read (usecase.StateAfterFailure).
//
// It is not the fake: the fake's Start cannot move an aggregate, so a test built
// on it can only produce a bare sentinel — rescued by httpx.ErrorStatus and
// therefore proof of nothing.
type racingStreamer struct {
	sb   *sandbox.Sandbox
	drop func()

	// move is the state Advance jumps to when settle is nil.
	move sandbox.State
	// settle runs instead of a bare transition when the target takes more than
	// one step (a discarded disk is reached through a stop, not an Advance).
	settle func(*sandbox.Sandbox) error
}

func (r *racingStreamer) Start(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error) {
	// The handle goes with the state, as a real stop takes both: leaving it
	// behind would let resolveMachine succeed and serve the command.
	r.drop()
	if r.settle != nil {
		if err := r.settle(r.sb); err != nil {
			return nil, err
		}
	} else if err := r.sb.Advance(r.move); err != nil {
		return nil, err
	}
	return nil, errors.New("vsock closed")
}

var _ command.ExecStreamer = (*racingStreamer)(nil)

// racingAgent is the fs channel that loses the same race: its first Exec moves
// the sandbox and refuses, so the fs adapter's own state re-read produces the
// joined refusal. It embeds wireAgent, which already satisfies the rest of the
// port without touching a guest.
type racingAgent struct {
	wireAgent
	execErr error
	before  func() error
}

func (r *racingAgent) Exec(context.Context, sandbox.Machine, command.Command) (command.ExecResult, error) {
	if r.before != nil {
		before := r.before
		r.before = nil
		if err := before(); err != nil {
			return command.ExecResult{}, err
		}
	}
	return command.ExecResult{}, r.execErr
}

var _ command.GuestAgent = (*racingAgent)(nil)

// TestCommandRacedByAVerbAnswersItsStateNotA500 drives the command route through
// the real joined path: Start moves the sandbox and refuses, so RunCommand
// returns errors.Join(stateErr, transport) and commandError sees a composite
// carrying a sentinel it must map.
func TestCommandRacedByAVerbAnswersItsStateNotA500(t *testing.T) {
	for _, tc := range stateRefusals {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sessionID := h.raceCommand(t, "raced", tc.err)

			rec := h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/cmd", []byte(waitingCommandBody))

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d for %v; a 5xx is retried by the SDK's withRetry, "+
					"so it retries a condition only the sandbox can clear; body = %s",
					rec.Code, tc.status, tc.err, rec.Body.String())
			}
			if code := errorCode(t, rec); code != tc.code {
				t.Errorf("error.code = %q, want %q for %v", code, tc.code, tc.err)
			}
			// The route's own wording survives: the message is the command
			// route's ("run command in session"), not the sentinel's.
			if msg := errorMessage(t, rec); !strings.Contains(msg, "run command in session") {
				t.Errorf("message = %q, want the command route's own wording", msg)
			}
		})
	}
}

// TestFsRoutesRacedByAVerbAnswerTheirStateNotA500 is the fs half of the same
// contract, for the one state refusal fs can actually surface.
//
// fs/mkdir's channel (guestExec) maps a guest-call failure WITHOUT re-reading the
// sandbox, unlike the command path (usecase.StateAfterFailure). So a sandbox that
// moves under an fs exec arrives as the transport error and never as a state
// sentinel — a separate gap, reported rather than fixed here. What fs CAN deliver
// is a mapped sentinel propagating out of guestfs and being mapped a second time,
// which is what this drives: the double mapping used to turn a correct code into
// a CodeInternal 500.
func TestFsRoutesRacedByAVerbAnswerTheirStateNotA500(t *testing.T) {
	for _, tc := range stateRefusals {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sess := h.create(t, "fsraced").Session.ID

			// The refusal is produced where a race would be noticed and handed
			// back through guestfs, exactly as fsWriteError's output is.
			h.srv.SetFileSystem(&racingAgent{execErr: racedSentinel(tc.err, sess)}, h.machines)

			rec := h.fsMkdir(t, sess, "/vercel/sandbox/newdir", "")

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d for %v; body = %s",
					rec.Code, tc.status, tc.err, rec.Body.String())
			}
			if code := errorCode(t, rec); code != tc.code {
				t.Errorf("error.code = %q, want %q for %v", code, tc.code, tc.err)
			}
		})
	}
}

// TestFsRoutesWithoutAMachineHandleAre409 drives the fs routes to Machines.Get's
// own failure: the aggregate is Ready while the handle that booted it is gone.
//
// Its siblings answer that sentinel with 409 sandbox_not_ready — commandError,
// shared.StopError, and httpx.ErrorStatus itself — so a 500 here is one route
// disagreeing with every other about the same condition. This one arrives BARE
// (Machines.Get's error goes straight to the mapper), so the sentinel table would
// rescue it if the route did not.
func TestFsRoutesWithoutAMachineHandleAre409(t *testing.T) {
	for _, route := range []string{"fs/read", "fs/mkdir"} {
		t.Run(route, func(t *testing.T) {
			h := newHarness(t)
			h.wireExec(&wireAgent{})
			sess := h.create(t, "fsnohandle").Session.ID
			sb, err := h.repo.Get("fsnohandle")
			if err != nil {
				t.Fatalf("repo get: %v", err)
			}
			h.machines.Drop(sb.MachineRef()) // the aggregate still says Ready

			rec := h.post(t, "/v2/sandboxes/sessions/"+sess+"/"+route,
				fsPathBody(t, "/vercel/sandbox/x", ""))

			if rec.Code == http.StatusInternalServerError {
				t.Fatalf("status = 500 for a missing machine handle; body = %s", rec.Body.String())
			}
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != httpx.CodeSandboxNotReady {
				t.Errorf("error.code = %q, want %q", code, httpx.CodeSandboxNotReady)
			}
		})
	}
}

// raceCommand rebuilds the command use case over a streamer that moves the
// sandbox to err's state during Start, and returns the session id to post to.
func (h *harness) raceCommand(t *testing.T, name string, err error) string {
	t.Helper()
	sessionID := h.create(t, name).Session.ID
	sb, getErr := h.repo.Get(name)
	if getErr != nil {
		t.Fatalf("repo get %q: %v", name, getErr)
	}
	r := &racingStreamer{sb: sb, drop: func() { h.machines.Drop(sb.MachineRef()) }}
	switch {
	case errors.Is(err, sandbox.ErrSandboxStopping):
		r.move = sandbox.StateStopping
	case errors.Is(err, sandbox.ErrSandboxSnapshotting):
		r.move = sandbox.StateSnapshotting
	case errors.Is(err, sandbox.ErrSandboxNotResumable):
		r.settle = func(s *sandbox.Sandbox) error {
			if aerr := s.Advance(sandbox.StateStopping); aerr != nil {
				return aerr
			}
			return s.SettleStop("", time.Now(), "", false)
		}
	default:
		t.Fatalf("raceCommand: %v is not a racing refusal", err)
	}
	deps := command.Deps{
		Deps: sandbox.Deps{
			Runtime:    h.runtime,
			Network:    h.net,
			GuestAgent: h.agent,
			Artifacts:  h.artifacts,
			IDs:        fake.NewIDs(),
			Machines:   h.machines,
			Locks:      h.locks,
			Sandboxes:  h.repo,
		},
		Control: h.agent,
		Stream:  r,
	}
	h.srv.SetCommandRunner(commandusecase.NewRunCommand(deps, h.repo))
	return sessionID
}

// raceMove returns the closure that moves sb to the state Assess answers err
// with, dropping its handle first as a real stop does.
func raceMove(t *testing.T, h *harness, sb *sandbox.Sandbox, err error) func() error {
	t.Helper()
	return func() error {
		h.machines.Drop(sb.MachineRef())
		switch {
		case errors.Is(err, sandbox.ErrSandboxStopping):
			return sb.Advance(sandbox.StateStopping)
		case errors.Is(err, sandbox.ErrSandboxSnapshotting):
			return sb.Advance(sandbox.StateSnapshotting)
		case errors.Is(err, sandbox.ErrSandboxNotResumable):
			if aerr := sb.Advance(sandbox.StateStopping); aerr != nil {
				return aerr
			}
			return sb.SettleStop("", time.Now(), "", false)
		default:
			t.Fatalf("raceMove: %v is not a racing refusal", err)
			return nil
		}
	}
}

// racedSentinel is the value fsWriteError produces for sentinel err, which is what
// guestfs hands back out of Mkdir/ReadFile and what the handler maps again.
func racedSentinel(err error, sessionID string) error {
	apiErr := httpx.Errorf(httpx.CodeInternal, "unmapped")
	switch {
	case errors.Is(err, sandbox.ErrSandboxStopping):
		apiErr = httpx.Errorf(httpx.CodeSandboxStopping, "%v", err)
	case errors.Is(err, sandbox.ErrSandboxSnapshotting):
		apiErr = httpx.Errorf(httpx.CodeSandboxSnapshotting, "%v", err)
	case errors.Is(err, sandbox.ErrSandboxNotResumable):
		apiErr = httpx.Errorf(httpx.CodeSandboxNotResumable, "%v", err)
	}
	return apiErr
}
