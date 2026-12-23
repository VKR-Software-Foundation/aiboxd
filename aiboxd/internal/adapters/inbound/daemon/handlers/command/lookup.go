package command

import (
	"errors"

	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"
)

// commandLookup resolves the path parameters to a sandbox id, or returns the
// error the client should receive.
//
// It is shared.SessionForServing: the strict parse, the epoch check and the
// state table, in one place, so the cmd-get, logs and stdin routes refuse
// exactly as the command route does. It used to be a prefix strip plus a bare
// existence check, which after resume would have resolved "sess_a_2" to the
// sandbox "a_2" — a different sandbox sharing a prefix — and served a command
// on a stopped one.
func (s Deps) commandLookup(p httpx.Params) (sandboxID, sessionID string, err error) {
	sb, sessionID, err := shared.SessionForServing(s.Repo, p)
	if err != nil {
		return "", sessionID, err
	}
	return sb.ID(), sessionID, nil
}

// commandError maps a use case error to the client-facing one.
//
// The state table's refusals are returned by the handler BEFORE the use case is
// reached (shared.SessionForServing), so what lands here is a failure from the
// command itself or a race the use case caught. The stopped sentinel stays 410
// — the resume signal — for the race: the sandbox went Stopped between the
// state check and Start.
//
// A race is delivered JOINED with the transport failure
// (usecase.RunCommand: errors.Join(stateErr, err)), so the arm has to read the
// sentinel through errors.Is out of a composite. All four racing sentinels that
// reach this route are answered by shared.RaceError; leaving any of them to the
// default would wrap it in an *httpx.APIError and lock in a 500, because
// httpx.ErrorStatus matches that wrapper before it ever consults its own
// sentinel table.
func commandError(err error, sessionID string) error {
	switch {
	case errors.Is(err, sandbox.ErrSandboxStopped):
		// 410: the resume signal. withResume answers it by sending
		// GET ?resume=true, which now boots a new epoch.
		return httpx.Errorf(httpx.CodeSandboxStopped,
			"session %q: the sandbox is stopped; resume it (GET ?resume=true) or create a new one", sessionID)
	case errors.Is(err, sandbox.ErrSandboxNotFound):
		return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
	case errors.Is(err, sandbox.ErrNotReady):
		return httpx.Errorf(httpx.CodeSandboxNotReady, "session %q: %v", sessionID, err)
	}
	// A Ready aggregate whose handle is gone is 409 here, the same answer the
	// stop route gives; the three transient states are 422/409 through the
	// shared table. A command that raced a stop is re-read by state in the use
	// case and arrives JOINED, so both are matched through errors.Is.
	if raced := shared.RaceError(err, "run command in session", sessionID); raced != nil {
		return raced
	}
	return httpx.Errorf(httpx.CodeInternal, "run command in session %q: %v", sessionID, err)
}
