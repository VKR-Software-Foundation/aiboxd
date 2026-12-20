package handlers

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// handleList serves GET /v2/sandboxes (capture.jsonl:25).
//
// `project` is the list's filter key (api-client.js:621); `projectId` is the
// get route's (api-client.js:609). Only `project` filters here, so the
// inconsistency stays visible to the client we are proving.
//
// pagination.next is explicitly null: the key is required and a missing one is
// rejected (validators.js:136-139), which CursorPagination's *string guarantees.
// There is no cursor: this backend returns everything, and inventing a cursor
// the client could never use would be a lie about a page it will not get.
func (s *Deps) handleList(w http.ResponseWriter, r *http.Request, _ httpx.Params) error {
	project := r.URL.Query().Get("project")

	views := s.Views.All()
	items := make([]dto.SandboxDTO, 0, len(views))
	for _, v := range views {
		if project != "" && v.ProjectID != project {
			continue
		}
		sb, err := s.Repo.Get(v.SandboxID)
		if err != nil {
			// A view with no sandbox is a bookkeeping bug, not a client one:
			// skip it rather than fail the whole list for every other client.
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
