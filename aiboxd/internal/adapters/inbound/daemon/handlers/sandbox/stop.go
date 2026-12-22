package sandbox

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	domainsandbox "aiboxd/internal/domain/sandbox"
)

// handleStop serves POST /v2/sandboxes/sessions/{sessionID}/stop (capture.jsonl:21).
//
// The request is BODYLESS (content-length 0), so nothing is decoded: the route
// carries the session id in the path and nothing else. Reading a body here would
// turn a legitimate empty POST into a 400 on the empty-body path that decodeJSON
// deliberately accepts.
//
// The response is SessionResponse — {"session": {...}} — and ONLY that. The
// captured body (capture.jsonl:22) has no "sandbox" and no "routes", and
// validators.js:249-253 requires only session, so the narrower DTO is used
// rather than the create's three-field body. The session is rendered by the
// same shared.SessionDTO the create and get handlers use, from the same recorded
// view: the stop body is not a hand-built map that could drift from them.
//
// STOPPED IS 200. This is not a second trade on top of the get route's: it is
// the same observation. A stop is a request that
// the client EXPECTS to succeed, and the sandbox it describes still exists and
// still describes itself. A 409 here would be wrong — 409 sandbox_stopped is
// what a COMMAND on the stopped sandbox gets — and a 410 would be retried by the
// SDK's withResume.
//
// IDEMPOTENT: stopping an already-stopped sandbox is 200 with the same body,
// because the use case returns nil for it and the SDK may call stop twice.
func (d Deps) handleStop(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if d.Stop == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "POST %s is registered but no stop use case is wired", r.URL.Path)
	}

	sessionID := p["sessionID"]
	sandboxID, _, ok := domainsandbox.ParseSessionID(sessionID)
	if !ok {
		return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q is not a session id", sessionID)
	}

	// The use case owns the epoch check for this route (StopSession), so a stale
	// id is its 410 and not a lookup done twice with two different answers.
	sb, err := d.Stop.StopSession(r.Context(), sessionID)
	if err != nil {
		return shared.StopError(err, sessionID)
	}

	v, ok := d.Views.Get(sandboxID)
	if !ok {
		// Same fallback as the get route: describe what is known rather than
		// invent a region or a timestamp.
		now := views.NowMillis()
		v = views.View{Region: shared.DefaultRegion, Timeout: shared.DefaultTimeoutMS, Cwd: shared.DefaultCwd,
			RequestedAt: now, CreatedAt: now, UpdatedAt: now}
	}
	v.UpdatedAt = views.NowMillis()
	d.Views.Put(sandboxID, v)

	httpx.WriteJSON(w, http.StatusOK, dto.SessionResponse{Session: shared.SessionDTO(sb, v)})
	return nil
}
