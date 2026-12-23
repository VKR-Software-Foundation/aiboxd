package command

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// BindCommand binds POST .../sessions/{sessionID}/cmd.
func BindCommand(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleCommand(w, r, p)
	}
}

// BindCommandGet binds GET .../cmd/{cmdID} (the finish marker).
func BindCommandGet(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleCommandGet(w, r, p)
	}
}

// BindCommandLogs binds GET .../cmd/{cmdID}/logs (the NDJSON replay).
func BindCommandLogs(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleCommandLogs(w, r, p)
	}
}

// BindCommandStdin binds POST .../cmd/{cmdID}/stdin.
func BindCommandStdin(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleCommandStdin(w, r, p)
	}
}

// BindCommandKill binds POST .../cmd/{cmdID}/kill.
func BindCommandKill(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleCommandKill(w, r, p)
	}
}
