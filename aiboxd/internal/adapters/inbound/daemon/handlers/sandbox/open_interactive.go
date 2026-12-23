package sandbox

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// handleOpenInteractive serves POST /v2/sandboxes/sessions/{sessionID}/interactive.
//
// The response is the SDK's InteractiveSessionResponse — {url, token} — and the
// url is a REAL, dialable WebSocket endpoint on this daemon. It is derived from
// the request's own host and transport (ws:// for plain, wss:// for TLS) so a
// daemon reached on another host or port advertises the address the client can
// actually dial. The token is the daemon's bearer token; the client presents it
// on the WebSocket handshake as Authorization: Bearer <token>, the same single
// auth surface every other route uses (no query-parameter credential is added).
//
// THE PROTOCOL IS REAL; THE TERMINAL IS NOT IMPLEMENTED YET. The WebSocket
// endpoint performs the full RFC 6455 handshake and then closes with a truthful
// not-implemented close frame. The seam for a PTY-backed terminal is
// interactiveBridge in interactive_ws.go: that is the one place a future PTY
// implementation plugs in, and replacing only it turns this route into a working
// terminal without touching auth, routing, resume/410 semantics or this DTO.
//
// State is the session table's, not a second one: SessionForServing applies the
// strict session-id parse (404 for an unknown or malformed id) and the one
// AssessRecord table, so a stopped sandbox with a preserved disk is the 410
// sandbox_stopped resume signal the SDK's withResume retries.
func (d Deps) handleOpenInteractive(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	_, sessionID, err := shared.SessionForServing(d.Repo, p)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, dto.InteractiveSessionResponse{
		URL:   interactiveURL(r, sessionID),
		Token: d.Token,
	})
	return nil
}

// interactiveURL builds the dialable WebSocket URL for a session from the
// request's host and transport. It is never a hardcoded address: the daemon may
// listen on any host/port, and a TLS listener must advertise wss.
func interactiveURL(r *http.Request, sessionID string) string {
	scheme := "ws"
	if r.TLS != nil {
		scheme = "wss"
	}
	return scheme + "://" + r.Host + "/v2/sandboxes/sessions/" + sessionID + "/interactive/ws"
}
