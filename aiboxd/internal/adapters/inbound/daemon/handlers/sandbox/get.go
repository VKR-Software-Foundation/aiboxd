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

// handleGet serves GET /v2/sandboxes/{name} (capture.jsonl:23).
//
// The query key is `projectId` here and `project` on the list
// (capture.jsonl:23 vs :25, api-client.js:609 vs :621). That inconsistency is
// the real API's and is reproduced rather than tidied, because tidying it would
// make this listener accept a request the real service does not.
//
// STOPPED IS 200, and that is a trade, not an obvious choice:
//
//   - Sandbox.get is NOT wrapped in withResume (sandbox.js:490-518; compare
//     :649-660, where withResume is what runCommand and friends use). It parses
//     whatever body comes back and hands it to the caller. Answering 404 or 410
//     for a stopped sandbox would therefore break a PLAIN READ — a subsequent
//     get on a sandbox the client already has would throw, with nothing for the
//     client to do about it.
//   - The cost: Sandbox.getOrCreate (sandbox.js:550-591) catches only
//     not_found, so once a name has been used and its sandbox stopped,
//     getOrCreate returns the STOPPED sandbox instead of creating a fresh one.
//     The caller learns this on its next command, which gets a clear
//     409 sandbox_stopped from the command route — a specific, actionable error
//     instead of a hang or a silent replacement of their sandbox.
//   - Rejected: 410 for stopped. It is what the real API uses, but withResume
//     catches it and calls resume, so the stop-read would boot a VM as a
//     side effect of a plain GET; the resumed session is what withResume is for,
//     and it belongs on the verb that asked for it, not on every describe.
//
// resume=true is the request that DOES boot: it is the answer to the 410 the
// session routes emit, and the use case owns the state table (Ready is a 200
// no-op, a preserved Stopped sandbox boots a new epoch, and a refused one is a
// 4xx that is never 410 — see ResumeError).
//
// A plain GET never consults the resume use case, which is why an unwired
// server still serves every sandbox: only ?resume=true answers 501.
func (d Deps) handleGet(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	name := p["name"]
	now := views.NowMillis()

	sb, err := d.Repo.Get(name)
	if err != nil {
		if errors.Is(err, domainsandbox.ErrSandboxNotFound) {
			// 404 is the SDK's designed "create one" signal for getOrCreate
			// (sandbox.js:557-564), so an unknown NAME must be exactly this.
			return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", name)
		}
		return err
	}

	var resumed *bool
	if r.URL.Query().Get("resume") == "true" {
		if d.Resume == nil {
			return httpx.Errorf(httpx.CodeNotImplemented,
				"GET %s?resume=true is registered but no resume use case is wired", r.URL.Path)
		}
		res, err := d.Resume.ResumeSandbox(r.Context(), domainsandbox.ResumeCommand{
			ID: name,
			// The operator's resolvers, as every create gets: a resumed guest is
			// fresh and needs them for the same reason a new one does.
			DNS:       d.DNS,
			GIDPolicy: d.GIDPolicy,
		})
		if err != nil {
			return shared.ResumeError(err, name)
		}
		// The aggregate that ANSWERED, which for a real resume is the one with
		// the new epoch: rendering the pre-resume copy would hand the client the
		// session id it just left.
		sb = res.Sandbox
		did := res.Resumed
		resumed = &did
	}

	v, ok := d.Views.Get(name)
	if !ok {
		// A sandbox with no view can only come from a store reset or a
		// sandbox registered before this layer existed. Rather than invent a
		// region or timestamp, describe what is known.
		v = views.View{Region: shared.DefaultRegion, Timeout: shared.DefaultTimeoutMS, Cwd: shared.DefaultCwd,
			RequestedAt: now, CreatedAt: now, UpdatedAt: now}
	}
	if resumed != nil {
		// A boot is an update: the session's timestamps move with it.
		v.UpdatedAt = views.NowMillis()
		d.Views.Put(name, v)
	}
	httpx.WriteJSON(w, http.StatusOK, dto.SandboxAndSessionResponse{
		Sandbox: sandboxDTO(sb, v),
		Session: shared.SessionDTO(sb, v),
		Routes:  []dto.RouteDTO{},
		Resumed: resumed,
	})
	return nil
}
