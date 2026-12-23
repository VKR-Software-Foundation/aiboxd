package sandbox

import (
	"net/http"
	"sort"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/session"
)

// handleListSessions serves GET /v2/sandboxes/sessions.
//
// The list is the catalogue's ended sessions PLUS the current session of every
// sandbox in the repo, rendered live from the aggregate and its view. The
// catalogue holds only epochs that ended (appended when a resume advanced the
// epoch); the running or parked epoch is never stored there, so a sandbox that
// has never resumed appears once.
//
// Query filters: `name` matches the sandbox id (the wire sandbox name) and
// `project` matches the recorded project, on history and live sessions alike.
// `sortOrder` is asc or desc on createdAt with the session id as tie-break;
// the default is desc.
//
// Pagination: this backend returns the whole matching set in one page. `limit`
// and `cursor` are accepted and ignored rather than inventing a cursor the
// client could never use; pagination.next is the literal null (the SDK requires
// the key) and pagination.count is the number of sessions returned.
func (d Deps) handleListSessions(w http.ResponseWriter, r *http.Request, _ httpx.Params) error {
	if d.Sessions == nil {
		return httpx.Errorf(httpx.CodeNotImplemented,
			"GET %s is registered but no session catalogue is wired", r.URL.Path)
	}

	q := r.URL.Query()
	name := q.Get("name")
	project := q.Get("project")
	now := views.NowMillis()

	type entry struct {
		id        string
		createdAt int64
		session   dto.SessionDTO
	}
	entries := make([]entry, 0)

	// A session id names one boot epoch. It can appear in both halves only when
	// the sandbox manifest lagged the history append across a crash: the repo
	// still calls that epoch current while the catalogue already recorded it
	// ended. The catalogue record is authoritative for that id — it is the
	// observation written when the epoch actually ended — so a live entry whose
	// session id is already recorded is dropped rather than emitted twice.
	history := d.Sessions.Records()
	recorded := make(map[string]struct{}, len(history))
	for _, h := range history {
		recorded[h.ID] = struct{}{}
	}

	for _, rec := range d.Repo.Records() {
		if name != "" && rec.ID != name {
			continue
		}
		sb, err := d.Repo.Get(rec.ID)
		if err != nil {
			continue
		}
		if _, ok := recorded[sb.CurrentSessionID()]; ok {
			continue
		}
		v, ok := d.Views.Get(rec.ID)
		if !ok {
			v = shared.DegradedView(now)
		}
		if project != "" && v.ProjectID != project {
			continue
		}
		out := shared.SessionDTO(sb, v)
		entries = append(entries, entry{id: out.ID, createdAt: out.CreatedAt, session: out})
	}

	for _, h := range history {
		if name != "" && h.SandboxID != name {
			continue
		}
		if project != "" && h.ProjectID != project {
			continue
		}
		out := sessionRecordDTO(h)
		entries = append(entries, entry{id: out.ID, createdAt: out.CreatedAt, session: out})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].createdAt != entries[j].createdAt {
			return entries[i].createdAt < entries[j].createdAt
		}
		return entries[i].id < entries[j].id
	})
	if q.Get("sortOrder") != "asc" {
		for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
			entries[i], entries[j] = entries[j], entries[i]
		}
	}

	items := make([]dto.SessionDTO, 0, len(entries))
	for _, e := range entries {
		items = append(items, e.session)
	}
	httpx.WriteJSON(w, http.StatusOK, dto.SessionsResponse{
		Sessions:   items,
		Pagination: dto.CursorPagination{Count: len(items), Next: nil},
	})
	return nil
}

// sessionRecordDTO renders a stored ended session onto the wire shape. Optional
// fields are emitted only when they have a value, matching shared.SessionDTO.
func sessionRecordDTO(rec session.Record) dto.SessionDTO {
	out := dto.SessionDTO{
		ID:          rec.ID,
		Memory:      rec.Memory,
		VCPUs:       rec.VCPUs,
		Region:      rec.Region,
		Timeout:     rec.Timeout,
		Status:      string(rec.Status),
		RequestedAt: rec.RequestedAt,
		CreatedAt:   rec.CreatedAt,
		Cwd:         rec.Cwd,
		UpdatedAt:   rec.UpdatedAt,
	}
	if rec.StoppedAt != 0 {
		out.StoppedAt = shared.MillisPtr(rec.StoppedAt)
	}
	if rec.StopReason != "" {
		out.StopReason = rec.StopReason
	}
	if rec.SourceSnapshotID != "" {
		out.SourceSnapshotID = rec.SourceSnapshotID
	}
	if rec.SnapshottedAt != 0 {
		out.SnapshottedAt = shared.MillisPtr(rec.SnapshottedAt)
	}
	return out
}
