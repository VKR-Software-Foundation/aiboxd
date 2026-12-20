package handlers

import (
	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"

	"errors"
	"net/http"
)

// The explicit-snapshot surface: capture a session, then list, read and delete
// the snapshot it produced, and create a sandbox from one.
//
// # Why every snapshot-scoped 410 is snapshot_not_found
//
// The SDK's withResume (sandbox.js:35-49,649-660) catches 410 and calls
// resume; the snapshot routes are NOT wrapped by it (api-client.js:586-605), so
// their 410 is an answer the client surfaces. The code on it is scoped by the
// route, not by the transport: a snapshot-scoped route that cannot find its
// snapshot says snapshot_not_found, and a SESSION route whose guest is gone says
// sandbox_stopped. Reporting sandbox_stopped for a deleted snapshot would tell a
// caller the sandbox went away, and reporting snapshot_not_found on a session
// route would claim a snapshot was lost when the truth is the session ended.
//
// # Why capture is a REGULAR handler and not refuseSession
//
// SnapshotSession owns the whole state table (domain/snapshot/usecase/session.go:49-81) under
// the sandbox lock, including the epoch check a stale id needs. The adapter
// therefore does not pre-check state: a second, differently-timed check here
// would decide against an aggregate the use case then re-reads and could act on
// a different answer. It does decode and validate the BODY (the request's own
// input), and it maps the use case's sentinels to the SDK's codes.

// snapshotRequest is the POST .../sessions/{sessionID}/snapshot body
// (api-client.js:586-594):
//
//	const body = params.expiration === void 0 ? void 0 : JSON.stringify({ expiration: params.expiration });
//
// So the body is ABSENT or exactly {"expiration": <ms>}. A *int64 keeps
// "absent" distinguishable from 0, which matters because the SDK sends no body
// at all when no expiration was asked for — and decodeJSON treats an empty body
// as valid, so the field simply stays nil.
type snapshotRequest struct {
	Expiration *int64 `json:"expiration"`
}

// handleSnapshotSession serves POST /v2/sandboxes/sessions/{sessionID}/snapshot.
//
// It captures the session's disk and STOPS the session: the response's session
// is the one the capture ended, which the SDK installs as the caller's session
// (session.js:569-582). A body that names a negative expiration is refused
// before any side effect: a deadline in the past would create a snapshot that
// expires before the client can use it.
func (s *Deps) handleSnapshotSession(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.Snapshots == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "POST %s is registered but no snapshot service is wired", r.URL.Path)
	}

	var req snapshotRequest
	if err := httpx.DecodeJSON(r.Body, &req); err != nil {
		return err
	}
	var expiration int64
	if req.Expiration != nil {
		if *req.Expiration < 0 {
			return httpx.Errorf(httpx.CodeBadRequest, "expiration must not be negative, got %d", *req.Expiration)
		}
		// The over-horizon value is also refused HERE, not only in the use case,
		// so the refusal comes before the session id is even looked at. The use
		// case repeats the check for any caller that skips this route.
		expiration = *req.Expiration
	}

	// The region is the RECORDED one, not a request field: this backend runs one
	// deployment and the snapshot records where the request said the sandbox
	// is. An unknown sandbox has no view, and DefaultRegion is what a create
	// that omitted one is given.
	region := DefaultRegion
	if sandboxID, _, ok := sandbox.ParseSessionID(p["sessionID"]); ok {
		if v, found := s.Views.Get(sandboxID); found && v.Region != "" {
			region = v.Region
		}
	}

	res, err := s.Snapshots.SnapshotSession(r.Context(), snapshot.SnapshotCommand{
		SessionID:  p["sessionID"],
		Expiration: expiration,
		Region:     region,
	})
	if err != nil {
		return snapshotSessionError(p["sessionID"], err)
	}

	// The capture is an update: the session's timestamps and the stop facts
	// move with it, and the view is what a later GET renders from. The view is
	// re-read under no lock here — it is this adapter's own bookkeeping, and the
	// aggregate in res.Sandbox is the authority for the state fields sessionDTO
	// reads from it.
	now := views.NowMillis()
	key := res.Sandbox.ID()
	v, ok := s.Views.Get(key)
	if !ok {
		v = views.View{Region: region, Timeout: DefaultTimeoutMS, Cwd: DefaultCwd, RequestedAt: now, CreatedAt: now}
	}
	v.UpdatedAt = now
	s.Views.Put(key, v)

	httpx.WriteJSON(w, http.StatusOK, dto.CreateSnapshotResponse{
		Snapshot: SnapshotDTOFor(res.Snapshot),
		Session:  sessionDTO(res.Sandbox, v),
	})
	return nil
}

// snapshotSessionError maps the snapshot use case's errors to the SDK's codes.
//
// The state table is the one the SESSION routes use for the same in-flight
// states, because it describes the sandbox and not the verb: Stopped is the
// resume signal (410 sandbox_stopped — the disk may still be preserved), the two
// transient states are the retried 422 codes, and Failed is a 409. A capture
// failure AFTER the VM died is the generic 500 branch and not a resume signal:
// the use case already decided what to leave behind, and withRetry (a bounded
// 5xx retry) is the honest retry for a disk operation that failed.
func snapshotSessionError(sessionID string, err error) error {
	switch {
	case errors.Is(err, sandbox.ErrSandboxStopped):
		return httpx.Errorf(httpx.CodeSandboxStopped, "snapshot session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrSandboxStopping):
		return httpx.Errorf(httpx.CodeSandboxStopping, "snapshot session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrSandboxSnapshotting):
		return httpx.Errorf(httpx.CodeSandboxSnapshotting, "snapshot session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrSandboxNotResumable):
		return httpx.Errorf(httpx.CodeSandboxNotResumable, "snapshot session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrSandboxNotFound):
		return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
	case errors.Is(err, sandbox.ErrNotReady):
		return httpx.Errorf(httpx.CodeSandboxNotReady, "snapshot session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrInvalidExpiration):
		// The request asked for a retention this backend cannot honour. Checked
		// before the 500 default so a request error never looks like a server
		// bug that withRetry would retry.
		return httpx.Errorf(httpx.CodeBadRequest, "snapshot session %q: %v", sessionID, err)
	default:
		return httpx.Errorf(httpx.CodeInternal, "snapshot session %q: %v", sessionID, err)
	}
}

// handleSnapshotList serves GET /v2/sandboxes/snapshots.
//
// The list carries the CREATED snapshots only; a deleted one is described by
// its own delete response and is gone from here. Snapshots is always a non-nil
// slice: a null fails the SDK's validator, and [] is the truthful answer for an
// empty registry.
func (s *Deps) handleSnapshotList(w http.ResponseWriter, r *http.Request, _ httpx.Params) error {
	if s.Snapshots == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "GET %s is registered but no snapshot service is wired", r.URL.Path)
	}
	snaps, err := s.Snapshots.ListSnapshots(r.Context())
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "list snapshots: %v", err)
	}
	items := make([]dto.SnapshotDTO, 0, len(snaps))
	for _, snap := range snaps {
		items = append(items, SnapshotDTOFor(snap))
	}
	httpx.WriteJSON(w, http.StatusOK, dto.SnapshotsResponse{
		Snapshots:  items,
		Pagination: dto.CursorPagination{Count: len(items), Next: nil},
	})
	return nil
}

// handleSnapshotGet serves GET /v2/sandboxes/snapshots/{snapshotID}.
func (s *Deps) handleSnapshotGet(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.Snapshots == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "GET %s is registered but no snapshot service is wired", r.URL.Path)
	}
	id := p["snapshotID"]
	snap, err := s.Snapshots.GetSnapshot(r.Context(), id)
	if err != nil {
		return snapshotLookupError(id, err)
	}
	httpx.WriteJSON(w, http.StatusOK, dto.SnapshotResponse{Snapshot: SnapshotDTOFor(snap)})
	return nil
}

// handleSnapshotDelete serves DELETE /v2/sandboxes/snapshots/{snapshotID}.
//
// The answer is the record as it now stands, with status "deleted", which is the
// only snapshot the SDK gets back for a delete. A second delete names a snapshot
// that is gone and is the same 410 a get of it is.
func (s *Deps) handleSnapshotDelete(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.Snapshots == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "DELETE %s is registered but no snapshot service is wired", r.URL.Path)
	}
	id := p["snapshotID"]
	snap, err := s.Snapshots.DeleteSnapshot(r.Context(), id)
	if err != nil {
		return snapshotLookupError(id, err)
	}
	httpx.WriteJSON(w, http.StatusOK, dto.SnapshotResponse{Snapshot: SnapshotDTOFor(snap)})
	return nil
}

// snapshotLookupError maps a snapshot-scoped lookup failure.
//
// ErrSnapshotNotFound is the ONLY 410 here and it says snapshot_not_found: the
// id names no snapshot the client may see (never created, or already deleted).
// A disk operation that failed while the RECORD survived is not a lookup miss —
// the client can retry it — so it is a 500 with the cause, never a 410 that would
// tell the client the snapshot is gone when it is not.
func snapshotLookupError(id string, err error) error {
	if errors.Is(err, snapshot.ErrSnapshotNotFound) {
		return httpx.Errorf(httpx.CodeSnapshotNotFound, "snapshot %q not found", id)
	}
	return httpx.Errorf(httpx.CodeInternal, "snapshot %q: %v", id, err)
}

// snapshotDTO renders the wire snapshot. Every timestamp is UnixMilli (the SDK's
// z.number()) and a zero time becomes an absent optional, never 0: a client
// reading 0 would see a deadline in 1970.
func SnapshotDTOFor(snap snapshot.Snapshot) dto.SnapshotDTO {
	dto := dto.SnapshotDTO{
		ID:              snap.ID,
		SourceSessionID: snap.SourceSessionID,
		Region:          snap.Region,
		Status:          string(snap.Status),
		SizeBytes:       snap.SizeBytes,
		CreatedAt:       snap.CreatedAt.UnixMilli(),
		UpdatedAt:       snap.UpdatedAt.UnixMilli(),
		CreationMethod:  snap.CreationMethod,
		ParentID:        snap.ParentID,
	}
	if !snap.ExpiresAt.IsZero() {
		dto.ExpiresAt = millisPtr(snap.ExpiresAt.UnixMilli())
	}
	return dto
}

// millisPtr is pointer(UnixMilli) for the optional timestamp fields.
func millisPtr(ms int64) *int64 { return &ms }
