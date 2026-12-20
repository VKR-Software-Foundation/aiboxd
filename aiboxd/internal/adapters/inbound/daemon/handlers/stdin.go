package handlers

import (
	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"

	"net/http"
)

// handleCommandStdin serves POST .../cmd/{cmdID}/stdin.
//
// It is the only route that reaches INTO a command started by an earlier request
// whose stream has since been closed. The registry carries the guest's keys and
// the ledger, the writer does the RPC, and this function is the ordering between
// them.
//
// # The ordering, and why each step is where it is
//
//  1. WRITER WIRED? An unset writer is a typed 501, the same guard the fs routes
//     use (handlers_fs.go:85-87). It comes FIRST: in that configuration the route
//     is not served at all, and the fake backend must report exactly that.
//  2. SESSION RESOLVES, and is RUNNING. commandLookup is sessionForServing — the
//     strict parse, the epoch check and the state table — so a stopped sandbox is
//     410 sandbox_stopped (the resume signal), NOT 400
//     command_stdin_unavailable: the pipe's state is not the problem, the
//     sandbox's is, and the SDK branches on the two differently
//     (sandbox.js:35-49 vs pipe-stdin.js:93-97).
//  3. BODY DECODED with the shared decoder, so DisallowUnknownFields and the EOF
//     rule are the same as everywhere else (router.go:450).
//  4. RECORD FOUND. An unknown command is 404 command_not_found: the client's
//     command object is still meaningful, and the SDK must not read it as "the
//     pipe closed".
//  5. PLAN under stdinMu and no other lock. plan() is pure (cmd_stdin_ledger.go),
//     so a refusal here has changed nothing.
//  6. WRITE and/or CLOSE holding NO lock: the guest call is the slow part, and a
//     lock held across it is a lock the registry's eviction path waits on.
//  7. COMMIT what the guest actually took, under stdinMu; poison on a short
//     write or a channel failure.
//  8. RE-CHECK IDENTITY under g.mu ALONE, with no record lock held. That is why
//     the ledger has its own mutex: eviction is g.mu -> recMu
//     (command_registry.go:164-181), so holding recMu here and reaching for g.mu
//     would invert it.
//  9. ANSWER CommandStdinResponse{command, bytesWritten}, the latter being the
//     running total (command.js:317) and never optional (command.js:357).
//
// # No 504
//
// The pinned SDK understands a 504 with a partial bytesWritten as "progress,
// keep retrying" (api-client.js:497-505) and stops after STDIN_MAX_STALLED_
// TIMEOUTS. This server emits none: a write here is synchronous and has no
// partial-timeout state, so there is nothing truthful to put in a 504 body. A
// stalled guest is bounded by the request context instead. A 504 with a stale
// bytesWritten would make the SDK retry a write that already landed.
func (s *Deps) handleCommandStdin(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.Stdin == nil {
		return httpx.Errorf(httpx.CodeNotImplemented,
			"POST %s is registered but no stdin writer is wired", r.URL.Path)
	}

	sandboxID, sessionID, err := s.commandLookup(p)
	if err != nil {
		return err
	}

	var req dto.CommandStdinRequest
	if err := httpx.DecodeJSON(r.Body, &req); err != nil {
		return err
	}

	rec := s.Commands.Get(sandboxID, p["cmdID"])
	if rec == nil {
		return httpx.Errorf(httpx.CodeCommandNotFound, "session %q: command %q not found", sessionID, p["cmdID"])
	}

	// data is the decoded body, or nil when the key was absent. nil and an empty
	// slice mean the same thing here (nothing to write), which is what keeps a
	// {} probe from becoming a guest-side close.
	var data []byte
	if req.Data != nil {
		data = *req.Data
	}
	closeRequested := req.Close != nil && *req.Close

	plan := rec.PlanStdin(req.Offset, data, closeRequested)
	if plan.Err != nil {
		return stdinError(plan.Err)
	}

	// A plan with nothing to send and nothing to close is the probe, or a resend
	// that is entirely already accepted: answer the total, touch the guest not
	// at all.
	if plan.Send || plan.Close {
		// The handle comes from the sandbox's ref through the registry, exactly as
		// fs/write does (handlers_fs.go:140): the record carries the ref, the
		// registry resolves it, and no handler holds a second mapping.
		sb, err := s.Repo.Get(sandboxID)
		if err != nil {
			return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
		}
		machine, err := s.Machines.Get(sb.MachineRef())
		if err != nil {
			return httpx.Errorf(httpx.CodeCommandStdinUnavailable,
				"session %q: the machine for this command is no longer available", sessionID)
		}
		execID := rec.StdinExecID()
		var writeErr error
		if plan.Send {
			n, err := s.Stdin.WriteStdin(r.Context(), machine, execID, plan.Data)
			rec.CommitStdin(n)
			writeErr = err
			switch {
			case err != nil:
				// The channel failed. Some bytes may have landed and n is what
				// the guest reported, so those are committed; the pipe is
				// poisoned because the client's next offset cannot fill the hole.
				rec.PoisonStdin()
			case n < len(plan.Data):
				// A SHORT write: n is the truth and the tail is gone from this
				// server's memory, so the pipe is poisoned exactly as above. The
				// answer is still 200 — the data did arrive — and the client's
				// next request is the one that learns the pipe is done.
				rec.PoisonStdin()
			}
		}
		if plan.Close && writeErr == nil {
			if err := s.Stdin.CloseStdin(r.Context(), machine, execID); err != nil {
				// The guest refused the close, so the pipe is not closed. It is
				// also not writable (the route will not call CloseStdin twice on
				// a pipe that refused once), so the state is poisoned.
				rec.PoisonStdin()
			} else {
				rec.MarkStdinClosed()
			}
		}
	}

	// Identity, after the guest call and with no record lock held. A record
	// evicted mid-write gets no answer it can act on: the bytes reached the
	// guest, but there is no command this server can still describe.
	if !s.Commands.StdinHeld(rec) {
		return httpx.Errorf(httpx.CodeCommandStdinUnavailable,
			"session %q: command %q was evicted while its stdin was being written", sessionID, s.recordDTO(rec).ID)
	}

	accepted, _, _ := rec.StdinSnapshot()
	_, exitCode, _ := rec.Snapshot()
	httpx.WriteJSON(w, http.StatusOK, dto.CommandStdinResponse{
		Command:      dtoWithExitCode(s.recordDTO(rec), exitCode),
		BytesWritten: accepted,
	})
	return nil
}

// SetStdinWriter wires the stdin channel and the machine registry, for the same
// reason SetFileSystem exists: the adapter comes from the composition root, and
// until this is called the stdin route answers a typed 501 rather than panicking
// on a nil interface.
//
// A nil writer is refused because the alternative is a 500 on every request,
// which is a wiring bug reported as a client error. The machine registry is
// required for the same reason: a record's ref must resolve to a handle, and a
// server without it could not address the guest the exec lives in.
func (s *Deps) SetStdinWriter(stdin command.StdinWriter, machines *sandbox.Machines) {
	if stdin == nil {
		panic("daemon/handlers: SetStdinWriter needs a stdin writer")
	}
	if machines == nil {
		panic("daemon/handlers: SetStdinWriter needs the machine registry")
	}
	s.Stdin = stdin
	s.Machines = machines
}
