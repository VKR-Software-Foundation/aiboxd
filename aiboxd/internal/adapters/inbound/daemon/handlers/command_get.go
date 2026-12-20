package handlers

import (
	"encoding/json"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// handleCommandGet serves GET .../cmd/{cmdID}?wait=true: the finish marker.
//
// The SDK reads it with CommandFinishedResponse when wait=true and
// CommandResponse otherwise (api-client.js:329), so both forms carry exitCode;
// with wait=true it must be a NUMBER, and a command that has not finished yet is
// a 409 rather than a null, because a null is exactly what the SDK's validator
// rejects at that path.
func (s *Deps) handleCommandGet(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	sandboxID, sessionID, err := s.commandLookup(p)
	if err != nil {
		return err
	}
	rec := s.Commands.Get(sandboxID, p["cmdID"])
	if rec == nil {
		return httpx.Errorf(httpx.CodeCommandNotFound, "command %q not found in session %q", p["cmdID"], sessionID)
	}

	_, exitCode, finished := rec.Snapshot()
	if r.URL.Query().Get("wait") == "true" && !finished {
		// The command is still running and the client asked for its outcome.
		// There is no "wait for it" here: this endpoint answers, it does not
		// block on a guest, and a 409 says so without pretending.
		return httpx.Errorf(httpx.CodeCommandNotFinished, "command %q has not finished", p["cmdID"])
	}
	if apiErr := apiErrorFor(rec.Failure()); apiErr != nil {
		// Finished, but with no exit code to give: Wait failed, so the command
		// FAILED in a way that is not a number. Both forms get the reason —
		// 409 is reserved for "not yet", and a client retries it until it gives
		// up, which is exactly the hang this answers instead.
		return apiErr
	}
	httpx.WriteJSON(w, http.StatusOK, dto.CommandResponse{Command: dtoWithExitCode(s.Records.DTOOf(rec), exitCode)})
	return nil
}

// handleCommandLogs serves GET .../cmd/{cmdID}/logs: the NDJSON replay a
// truncated client reads.
//
// Content-Type must be exactly application/x-ndjson or the SDK throws "Expected a
// stream of logs" (api-client.js:532). The body is pure {stream,data} records —
// no command record, because getLogsStream runs every chunk through LogLine.parse
// and a command record would fail the discriminated union.
func (s *Deps) handleCommandLogs(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	sandboxID, sessionID, err := s.commandLookup(p)
	if err != nil {
		return err
	}
	rec := s.Commands.Get(sandboxID, p["cmdID"])
	if rec == nil {
		return httpx.Errorf(httpx.CodeCommandNotFound, "command %q not found in session %q", p["cmdID"], sessionID)
	}

	lines, _, _ := rec.Snapshot()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			// The client stopped reading. The record is already in memory, so
			// this is the end of this response and nothing else.
			return nil
		}
	}
	return nil
}
