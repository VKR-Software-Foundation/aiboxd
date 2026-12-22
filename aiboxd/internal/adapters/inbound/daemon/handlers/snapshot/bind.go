package snapshot

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// BindSnapshotSession binds POST .../sessions/{sessionID}/snapshot.
func BindSnapshotSession(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleSnapshotSession(w, r, p)
	}
}

// BindSnapshotList binds GET /v2/sandboxes/snapshots.
func BindSnapshotList(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleSnapshotList(w, r, p)
	}
}

// BindSnapshotGet binds GET /v2/sandboxes/snapshots/{snapshotID}.
func BindSnapshotGet(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleSnapshotGet(w, r, p)
	}
}

// BindSnapshotDelete binds DELETE /v2/sandboxes/snapshots/{snapshotID}.
func BindSnapshotDelete(get func() Deps) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		return get().handleSnapshotDelete(w, r, p)
	}
}
