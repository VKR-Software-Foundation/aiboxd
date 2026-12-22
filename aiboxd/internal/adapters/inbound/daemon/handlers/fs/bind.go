package fs

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// BindFsWrite binds POST .../sessions/{sessionID}/fs/write.
func BindFsWrite(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleFsWrite(w, r, p)
	}
}

// BindFsRead binds POST .../sessions/{sessionID}/fs/read.
func BindFsRead(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleFsRead(w, r, p)
	}
}

// BindFsMkdir binds POST .../sessions/{sessionID}/fs/mkdir.
func BindFsMkdir(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleFsMkdir(w, r, p)
	}
}
