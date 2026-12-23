package command

import (
	"errors"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	cmdp "aiboxd/internal/domain/command"
)

// handleCommandKill serves POST .../cmd/{cmdID}/kill.
//
// The contract is api-client.js:438-444 and command.js:269-277: body
// {"signal": <number>} (default SIGTERM when omitted or 0), response
// CommandResponse {command}.
//
// The ordering mirrors the stdin route: the unwired guard first (the fake
// backend leaves the kill use case unset and answers a typed 501), then the
// session state table through commandLookup (a stopped sandbox is the 410
// resume signal, not a command error), then the body, then the record (an
// unknown command is 404 command_not_found). The use case owns the finished
// idempotency, the empty-exec-id refusal and the explicit signal.
func (s Deps) handleCommandKill(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.Kill == nil {
		return httpx.Errorf(httpx.CodeNotImplemented,
			"POST %s is registered but no process signaller is wired", r.URL.Path)
	}

	sandboxID, sessionID, err := s.commandLookup(p)
	if err != nil {
		return err
	}

	var req dto.CommandKillRequest
	if err := httpx.DecodeJSON(r.Body, &req); err != nil {
		return err
	}

	rec := s.Commands.Get(sandboxID, p["cmdID"])
	if rec == nil {
		return httpx.Errorf(httpx.CodeCommandNotFound, "session %q: command %q not found", sessionID, p["cmdID"])
	}

	signal := 0
	if req.Signal != nil {
		signal = *req.Signal
	}
	if err := s.Kill.KillCommand(r.Context(), sandboxID, rec, signal); err != nil {
		if errors.Is(err, cmdp.ErrNoExecID) {
			// The record exists but has no guest key bound yet: refuse before any
			// signal rather than letting an empty exec id address every process
			// in the container (agent.pb.go:369-372).
			return httpx.Errorf(httpx.CodeCommandNotFinished,
				"session %q: command %q has no guest process bound yet", sessionID, p["cmdID"])
		}
		return commandError(err, sessionID)
	}

	_, exitCode, _ := rec.Snapshot()
	httpx.WriteJSON(w, http.StatusOK, dto.CommandResponse{Command: dtoWithExitCode(s.recordDTO(rec), exitCode)})
	return nil
}
