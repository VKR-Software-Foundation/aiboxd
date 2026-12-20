package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// The snapshot verbs, plus the wire types they share with the sandbox routes
// (sessionResponse / StopResult in sandbox.go carry a *Snapshot too).

// Snapshot is one explicit snapshot as the wire describes it (the daemon's
// SnapshotDTO, which mirrors the SDK's validator: id, sourceSessionId, region,
// status, sizeBytes, createdAt and updatedAt are REQUIRED; the rest are not).
//
// Times are int64 MILLISECONDS, like every other time on this wire. ExpiresAt is
// a pointer for Session's reason: 0 is a real timestamp, so its absence needs
// its own spelling.
type Snapshot struct {
	ID              string   `json:"id"`
	SourceSessionID string   `json:"sourceSessionId"`
	Region          string   `json:"region"`
	Status          string   `json:"status"`
	SizeBytes       int64    `json:"sizeBytes"`
	CreatedAt       int64    `json:"createdAt"`
	UpdatedAt       int64    `json:"updatedAt"`
	Regions         []string `json:"regions,omitempty"`
	ExpiresAt       *int64   `json:"expiresAt,omitempty"`
	LastUsedAt      *int64   `json:"lastUsedAt,omitempty"`
	CreationMethod  string   `json:"creationMethod,omitempty"`
	ParentID        string   `json:"parentId,omitempty"`
}

// snapshotResponse is GET /v2/sandboxes/snapshots/{id}, POST
// /v2/sandboxes/sessions/{id}/snapshot and DELETE
// /v2/sandboxes/snapshots/{id}: the snapshot nested under "snapshot".
//
// The create route ALSO answers the session (CreateSnapshotResponse), which is
// why snapshotSessionResponse below has both keys: the session is what a caller
// reports the stop with, and a route that stopped a session and called it a
// success without saying which epoch ended would hide the stop from a script.
type snapshotResponse struct {
	Snapshot *Snapshot `json:"snapshot"`
}

// snapshotSessionResponse is POST .../snapshot's body: the snapshot and the
// session the stop produced.
type snapshotSessionResponse struct {
	Snapshot Snapshot `json:"snapshot"`
	Session  Session  `json:"session"`
}

// snapshotsResponse is GET /v2/sandboxes/snapshots: the array plus a cursor.
// The pagination is decoded rather than skipped so a body that lost its array is
// still an empty list and not a parse error, but this backend answers one page
// and ListSnapshots does not follow the cursor.
type snapshotsResponse struct {
	Snapshots  []Snapshot `json:"snapshots"`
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
func (c *Client) Snapshot(ctx context.Context, sessionID string, expiration *int64) (Snapshot, Session, error) {
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/snapshot"
	var body any
	if expiration != nil {
		body = struct {
			Expiration int64 `json:"expiration"`
		}{Expiration: *expiration}
	}
	var out snapshotSessionResponse
	if err := c.do(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return Snapshot{}, Session{}, err
	}
	return out.Snapshot, out.Session, nil
}

// GetSnapshot returns one snapshot by id. A missing or deleted one is *Error with
// CodeSnapshotNotFound (see readAPIError).
func (c *Client) GetSnapshot(ctx context.Context, snapshotID string) (Snapshot, error) {
	var out snapshotResponse
	path := "/v2/sandboxes/snapshots/" + url.PathEscape(snapshotID)
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return Snapshot{}, err
	}
	if out.Snapshot == nil {
		return Snapshot{}, fmt.Errorf("GET %s answered without a snapshot", path)
	}
	return *out.Snapshot, nil
}

// ListSnapshots returns every snapshot the daemon holds.
//
// It does NOT follow pagination.next: this backend answers one page, and a loop
// that followed a cursor a server never advances would spin. A daemon that
// paginates will need a caller that loops on the cursor, which is why the struct
// decodes it.
func (c *Client) ListSnapshots(ctx context.Context) ([]Snapshot, error) {
	var out snapshotsResponse
	if err := c.do(ctx, http.MethodGet, "/v2/sandboxes/snapshots", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Snapshots, nil
}

// DeleteSnapshot deletes one snapshot and returns the record as the route
// reports it (status "deleted"). A second delete of the same id is the 410
// snapshot_not_found.
func (c *Client) DeleteSnapshot(ctx context.Context, snapshotID string) (Snapshot, error) {
	var out snapshotResponse
	path := "/v2/sandboxes/snapshots/" + url.PathEscape(snapshotID)
	if err := c.do(ctx, http.MethodDelete, path, nil, nil, &out); err != nil {
		return Snapshot{}, err
	}
	if out.Snapshot == nil {
		return Snapshot{}, fmt.Errorf("DELETE %s answered without a snapshot", path)
	}
	return *out.Snapshot, nil
}
