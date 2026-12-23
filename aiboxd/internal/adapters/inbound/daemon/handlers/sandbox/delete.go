package sandbox

import (
	"errors"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	domainsandbox "aiboxd/internal/domain/sandbox"
)

// handleDelete serves DELETE /v2/sandboxes/{name}.
//
// The response is HTTP 200 with the full sandbox object, never 204: the pinned
// SDK validates UpdateSandboxResponse = {sandbox, routes?} and discards the
// body only after validation, so an empty body throws in the client. The status
// is rendered as "stopped" (the SDK's enum has no "deleted") and the session id
// comes from the aggregate, which is non-empty for every sandbox.
//
// deleteOrphanSnapshots=true (the literal "true"; any other value is false)
// removes snapshots captured from this sandbox that no remaining sandbox still
// references. It runs AFTER the delete use case returns and releases the
// sandbox lock: the snapshot service takes the snapshot lock and then sandbox
// locks, so running it under the sandbox lock would deadlock.
func (d Deps) handleDelete(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if d.Delete == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "DELETE %s is registered but no delete use case is wired", r.URL.Path)
	}

	name := p["name"]
	sb, err := d.Delete.DeleteSandbox(r.Context(), name)
	if err != nil {
		if errors.Is(err, domainsandbox.ErrSandboxNotFound) {
			return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", name)
		}
		return err
	}

	if r.URL.Query().Get("deleteOrphanSnapshots") == "true" {
		if d.Snapshots == nil {
			return httpx.Errorf(httpx.CodeNotImplemented,
				"DELETE %s?deleteOrphanSnapshots=true is registered but no snapshot service is wired", r.URL.Path)
		}
		if _, err := d.Snapshots.DeleteOrphanSnapshots(r.Context(), name); err != nil {
			return err
		}
	}

	v, ok := d.Views.Get(name)
	if !ok {
		v = shared.DegradedView(views.NowMillis())
	}
	v.UpdatedAt = views.NowMillis()
	d.Views.Put(name, v)

	out := sandboxDTO(sb, v)
	out.Status = dto.Status(domainsandbox.StateStopped)
	httpx.WriteJSON(w, http.StatusOK, dto.UpdateSandboxResponse{Sandbox: out})
	return nil
}
