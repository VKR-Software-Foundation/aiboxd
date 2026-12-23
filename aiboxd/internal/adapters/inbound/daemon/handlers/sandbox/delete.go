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
// force=true (the literal "true") opts in to deleting a sandbox whose wire
// status is "running": without it the server answers 409 sandbox_running, so
// an API or SDK caller cannot bypass the CLI's local refusal.
//
// deleteOrphanSnapshots=true (the literal "true"; any other value is false)
// removes snapshots captured from this sandbox that no remaining sandbox still
// references. It runs BEFORE the delete use case so a cleanup failure changes
// nothing: the sandbox is still there and the call can be retried. Neither
// call holds a lock across the other: DeleteOrphanSnapshots takes the snapshot
// lock and then sandbox locks, and DeleteSandbox takes the sandbox lock only
// after the cleanup has released everything, so the one lock order (snapshot
// then sandbox) is preserved and no deadlock is introduced.
func (d Deps) handleDelete(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if d.Delete == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "DELETE %s is registered but no delete use case is wired", r.URL.Path)
	}

	name := p["name"]
	if d.Repo != nil {
		sb, gerr := d.Repo.Get(name)
		if gerr != nil {
			if errors.Is(gerr, domainsandbox.ErrSandboxNotFound) {
				return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", name)
			}
			return gerr
		}
		if dto.SandboxStatus(sb.State()) == dto.StatusRunning && r.URL.Query().Get("force") != "true" {
			return httpx.Errorf(httpx.CodeSandboxRunning,
				"sandbox %q is running; stop it first or pass force=true", name)
		}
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

	sb, err := d.Delete.DeleteSandbox(r.Context(), name)
	if err != nil {
		if errors.Is(err, domainsandbox.ErrSandboxNotFound) {
			return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", name)
		}
		return err
	}

	v, ok := d.Views.Get(name)
	if !ok {
		v = shared.DegradedView(views.NowMillis())
	}
	v.UpdatedAt = views.NowMillis()
	d.Views.Delete(name)

	out := sandboxDTO(sb, v)
	out.Status = dto.Status(domainsandbox.StateStopped)
	httpx.WriteJSON(w, http.StatusOK, dto.UpdateSandboxResponse{Sandbox: out})
	return nil
}
