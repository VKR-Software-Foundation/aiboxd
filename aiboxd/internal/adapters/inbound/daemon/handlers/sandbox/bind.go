package sandbox

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// BindCreate binds POST /v3/sandboxes (create).
func BindCreate(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleCreate(w, r, p)
	}
}

// BindGet binds GET /v2/sandboxes/{name} (get, and ?resume=true).
func BindGet(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleGet(w, r, p)
	}
}

// BindList binds GET /v2/sandboxes (list).
func BindList(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleList(w, r, p)
	}
}

// BindListSessions binds GET /v2/sandboxes/sessions.
func BindListSessions(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleListSessions(w, r, p)
	}
}

// BindDelete binds DELETE /v2/sandboxes/{name} (delete).
func BindDelete(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleDelete(w, r, p)
	}
}

// BindUpdate binds PATCH /v2/sandboxes/{name} (update).
func BindUpdate(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleUpdate(w, r, p)
	}
}

// BindFork binds POST /v2/sandboxes/{name}/fork (fork).
func BindFork(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleFork(w, r, p)
	}
}

// BindExtendTimeout binds POST .../sessions/{sessionID}/extend-timeout.
func BindExtendTimeout(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleExtendTimeout(w, r, p)
	}
}

// BindSessionNetworkPolicy binds POST .../sessions/{sessionID}/network-policy.
func BindSessionNetworkPolicy(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleSessionNetworkPolicy(w, r, p)
	}
}

// BindStop binds POST .../sessions/{sessionID}/stop.
func BindStop(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleStop(w, r, p)
	}
}

// BindOpenInteractive binds POST .../sessions/{sessionID}/interactive.
func BindOpenInteractive(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleOpenInteractive(w, r, p)
	}
}

// BindInteractiveWS binds GET .../sessions/{sessionID}/interactive/ws.
func BindInteractiveWS(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleInteractiveWS(w, r, p)
	}
}
