package snapshot

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"aiboxd/internal/adapters/outbound/client/transport"
	"aiboxd/internal/adapters/outbound/client/wire"
)

// The snapshot verbs, plus the wire types they share with the sandbox routes
// (sessionResponse / StopResult in sandbox carry a *Snapshot too).

// snapshotResponse is GET /v2/sandboxes/snapshots/{id}, POST
// /v2/sandboxes/sessions/{id}/snapshot and DELETE
// /v2/sandboxes/snapshots/{id}: the snapshot nested under "snapshot".
//
// The create route ALSO answers the session (CreateSnapshotResponse), which is
// why snapshotSessionResponse below has both keys: the session is what a caller
// reports the stop with, and a route that stopped a session and called it a
// success without saying which epoch ended would hide the stop from a script.
type snapshotResponse struct {
	Snapshot *wire.Snapshot `json:"snapshot"`
}

// snapshotSessionResponse is POST .../snapshot's body: the snapshot and the
// session the stop produced.
type snapshotSessionResponse struct {
	Snapshot wire.Snapshot `json:"snapshot"`
	Session  wire.Session  `json:"session"`
}

// snapshotsResponse is GET /v2/sandboxes/snapshots: the array plus a cursor.
// The pagination is decoded rather than skipped so a body that lost its array is
// still an empty list and not a parse error, but this backend answers one page
// and ListSnapshots does not follow the cursor.
type snapshotsResponse struct {
	Snapshots  []wire.Snapshot `json:"snapshots"`
	Pagination struct {
		Count int     `json:"count"`
		Next  *string `json:"next"`
	} `json:"pagination"`
}

// Snapshot captures the session's disk as an explicit snapshot and returns it
// with the session the stop left behind.
//
// expiration is the retention in MILLISECONDS, or nil for "no deadline". The
// body is `{expiration}` when one is given and EMPTY otherwise, which is the
// SDK's own choice: a nil expiration must not be sent as 0, because 0 is a
// deadline at the epoch rather than the absence of one.
//
// The route stops the session, so a stale id is the same 410 sandbox_stopped a
// command gets, and a caller decides about resuming from that pair.
func Snapshot(ctx context.Context, c *transport.Client, sessionID string, expiration *int64) (wire.Snapshot, wire.Session, error) {
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/snapshot"
	var body any
	if expiration != nil {
		body = struct {
			Expiration int64 `json:"expiration"`
		}{Expiration: *expiration}
	}
	var out snapshotSessionResponse
	if err := c.Do(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return wire.Snapshot{}, wire.Session{}, err
	}
	return out.Snapshot, out.Session, nil
}

// GetSnapshot returns one snapshot by id. A missing or deleted one is *Error with
// CodeSnapshotNotFound (see transport.ReadAPIError).
func GetSnapshot(ctx context.Context, c *transport.Client, snapshotID string) (wire.Snapshot, error) {
	var out snapshotResponse
	path := "/v2/sandboxes/snapshots/" + url.PathEscape(snapshotID)
	if err := c.Do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return wire.Snapshot{}, err
	}
	if out.Snapshot == nil {
		return wire.Snapshot{}, fmt.Errorf("GET %s answered without a snapshot", path)
	}
	return *out.Snapshot, nil
}

// ListSnapshots returns every snapshot the daemon holds.
//
// It does NOT follow pagination.next: this backend answers one page, and a loop
// that followed a cursor a server never advances would spin. A daemon that
// paginates will need a caller that loops on the cursor, which is why the struct
// decodes it.
func ListSnapshots(ctx context.Context, c *transport.Client) ([]wire.Snapshot, error) {
	var out snapshotsResponse
	if err := c.Do(ctx, http.MethodGet, "/v2/sandboxes/snapshots", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Snapshots, nil
}

// DeleteSnapshot deletes one snapshot and returns the record as the route
// reports it (status "deleted"). A second delete of the same id is the 410
// snapshot_not_found.
func DeleteSnapshot(ctx context.Context, c *transport.Client, snapshotID string) (wire.Snapshot, error) {
	var out snapshotResponse
	path := "/v2/sandboxes/snapshots/" + url.PathEscape(snapshotID)
	if err := c.Do(ctx, http.MethodDelete, path, nil, nil, &out); err != nil {
		return wire.Snapshot{}, err
	}
	if out.Snapshot == nil {
		return wire.Snapshot{}, fmt.Errorf("DELETE %s answered without a snapshot", path)
	}
	return *out.Snapshot, nil
}
