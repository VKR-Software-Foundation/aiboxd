package sandbox

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
)

// handleList serves GET /v2/sandboxes (capture.jsonl:25).
//
// `project` is the list's filter key (api-client.js:621); `projectId` is the
// get route's (api-client.js:609). Only `project` filters here, so the
// inconsistency stays visible to the client we are proving.
//
// The list is REPO-DRIVEN, not view-driven. The repo is the collection the
// state manifest is restored into when the daemon starts; the views store is
// per-process bookkeeping that a restart empties. Iterating the views therefore
// dropped every sandbox that had outlived the process — the same sandbox `get`
// still answered for — so this route and get contradicted each other. The repo
// is the set of sandboxes that exist; the view only decorates one.
//
// A view that is missing is not an error: it degrades to the documented
// defaults, exactly as get and stop already do, rather than hiding a sandbox the
// client can still address. Order is by sandbox id (the repo's stable order),
// not the views store's creation sequence, so it survives a restart unchanged
// instead of depending on an order the process no longer remembers.
//
// pagination.next is explicitly null: the key is required and a missing one is
// rejected (validators.js:136-139), which CursorPagination's *string guarantees.
// There is no cursor: this backend returns everything, and inventing a cursor
// the client could never use would be a lie about a page it will not get.
func (d Deps) handleList(w http.ResponseWriter, r *http.Request, _ httpx.Params) error {
	project := r.URL.Query().Get("project")
	now := views.NowMillis()

	records := d.Repo.Records()
	items := make([]dto.SandboxDTO, 0, len(records))
	for _, rec := range records {
		v, ok := d.Views.Get(rec.ID)
		if !ok {
			// Unknown project and unknown timestamps: describe what is known
			// rather than invent them. ProjectID stays empty, so a `project`
			// filter correctly excludes this record instead of guessing.
			v = views.View{Region: shared.DefaultRegion, Timeout: shared.DefaultTimeoutMS, Cwd: shared.DefaultCwd,
				RequestedAt: now, CreatedAt: now, UpdatedAt: now}
		}
		if project != "" && v.ProjectID != project {
			continue
		}
		sb, err := d.Repo.Get(rec.ID)
		if err != nil {
			// A record with no aggregate is a bookkeeping bug, not a client
			// one: skip it rather than fail the whole list for every other
			// client.
			continue
		}
		items = append(items, sandboxDTO(sb, v))
	}

	httpx.WriteJSON(w, http.StatusOK, dto.SandboxListResponse{
		Sandboxes:  items,
		Pagination: dto.CursorPagination{Count: len(items), Next: nil},
	})
	return nil
}
