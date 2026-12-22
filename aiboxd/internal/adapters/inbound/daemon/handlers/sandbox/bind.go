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

// BindStop binds POST .../sessions/{sessionID}/stop.
func BindStop(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleStop(w, r, p)
	}
}
