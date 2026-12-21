package handlers

import (
	"encoding/json"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// The sandbox-level handlers: create, get and list. They are thin on purpose —
// decode, translate, delegate to the use case, render — and every failure leaves
// through the error the dispatcher renders, so there is one envelope and one
// status mapping (httpx/status.go:StatusForCode).
//
// What they own that the use case cannot: the mapping from wire names to domain
// ids, the session view (views.go), and the refusal of the
// parameters and states this backend cannot serve.

// Defaults for the wire fields a client may omit: the SDK's documented default
// where it has one, and this backend's own choice otherwise.
const (
	// DefaultRegion is the SDK's own documented default:
	// DEFAULT_SANDBOX_REGION = "iad1" (constants.js:5) and "The region to create
	// the sandbox in. Defaults to `iad1`" (sandbox.d.ts:97). It is chosen because
	// a client that omits region expects that value back.
	DefaultRegion = "iad1"
	// DefaultCwd is the directory a session serves as its cwd, and it is
	// kernel.DefaultWorkingDir rather than a literal here: internal/adapters/outbound/artifacts
	// materialises that same path inside every image it packs, and this package
	// must not import it (TestDaemonImportsOnlyItsAllowedSlices), so the one
	// value lives one layer below both. The path itself is THIS BACKEND'S
	// choice, not an observed Vercel response; kernel.DefaultWorkingDir records
	// where it comes from.
	DefaultCwd = kernel.DefaultWorkingDir
	// DefaultTimeoutMS is the timeout the driver requests (capture.jsonl:1), and
	// what this backend echoes when a create omits one.
	DefaultTimeoutMS = 60000
)

// The capture cannot corroborate any of the three: its responses were served by
// our own stub (FINDINGS.md:9, :27-28), so it pins SHAPES, not Vercel's VALUES.
// The cwd and region in capture.jsonl:2,24 are values we authored.

// createRequest is the POST /v3/sandboxes body.
//
// The fields are the ones the pinned SDK can send (api-client.js:169-197) that
// this backend either uses or must consciously accept. decodeJSON rejects
// unknown fields, so a field the SDK sends and this struct omits would turn
// every create into a 400 — that is the intended alarm, not an accident: it
// means a parameter exists that we have not decided about.
type createRequest struct {
	ProjectID string `json:"projectId"`
	Image     string `json:"image"`
	Name      string `json:"name"`
	// Ports is accepted and IGNORED: the driver sends it (capture.jsonl:1) and
	// this backend exposes no ports, so it answers routes: [] regardless. It is
	// modelled rather than dropped so the acceptance is explicit.
	Ports   []int `json:"ports"`
	Timeout int64 `json:"timeout"`
	// Env is the create-time environment. It is recorded on the session view
	// and nothing else acts on it.
	Env map[string]string `json:"env"`
	// Persistent is modelled only so it can be REFUSED. See handleCreate.
	Persistent *bool `json:"persistent"`
	// Source creates the sandbox FROM a captured disk instead of an image
	// (api-client.js:176, sandbox.d.ts:274-275):
	//
	//	source: { type: "snapshot", snapshotId: "..." }
	//
	// Only type "snapshot" is served; another type is a 400 naming the one that
	// is, because refusing loudly at the call that asks for it beats silently
	// ignoring a source and booting the image the request did not name. It is a
	// pointer so "a source was sent" is distinguishable from "none was", which
	// sandbox_create.go:handleCreate needs to apply the image/source rules.
	Source *createSource `json:"source"`
	// Resources is accepted and IGNORED. The SDK sends it whenever a caller
	// passed resources (api-client.js:178); this backend sizes every sandbox
	// from its image config, and honouring it is out of scope for this step.
	// It is modelled rather than dropped because decodeJSON rejects unknown
	// fields — an unmodelled key would turn every create that carries resources
	// into a 400, which is the alarm for a parameter we have not decided about.
	Resources json.RawMessage `json:"resources"`
}

// createSource is the source half of a create: the captured disk to boot from.
type createSource struct {
	Type       string `json:"type"`
	SnapshotID string `json:"snapshotId"`
}

// sandboxDTO renders the wire sandbox for sb. The session id comes from the
// aggregate's current epoch, not from a re-derivation of the sandbox id: a
// resumed sandbox serves `sess_<name>_<n>` and anything else here would tell the
// client to keep using the id it just left.
func sandboxDTO(sb *sandbox.Sandbox, v views.View) dto.SandboxDTO {
	dto := dto.SandboxDTO{
		Name:             sb.ID(),
		Persistent:       false,
		CreatedAt:        v.CreatedAt,
		UpdatedAt:        v.UpdatedAt,
		CurrentSessionID: sb.CurrentSessionID(),
		Status:           dto.SandboxStatus(sb.State()),
	}
	// The snapshot reference lives on the AGGREGATE, not the view: a delete
	// clears it on the sandbox (domain/snapshot/usecase/delete.go:clearReferences), and a view
	// copy would survive that and describe a disk a client can no longer fetch.
	if id := sb.CurrentSnapshotID(); id != "" {
		dto.CurrentSnapshotID = id
	}
	return dto
}

// sessionDTO renders the wire session for sb. memory and vcpus come from the
// aggregate because they are what actually runs; the rest is the recorded view.
//
// The four optional facts are filled from the AGGREGATE rather than the view for
// the same reason currentSnapshotId is: a resume clears them (model/sandbox_transition.go
// SettleResume, ForgetSnapshot), and only one of the two copies can be the truth.
// They are emitted only when they have a value, so a plain running session
// renders exactly the ten required keys.
func sessionDTO(sb *sandbox.Sandbox, v views.View) dto.SessionDTO {
	dto := dto.SessionDTO{
		ID:          sb.CurrentSessionID(),
		Memory:      int64(sb.MemoryMiB()),
		VCPUs:       int(sb.VCPUs()),
		Region:      v.Region,
		Timeout:     v.Timeout,
		Status:      dto.SessionStatus(sb.State()),
		RequestedAt: v.RequestedAt,
		CreatedAt:   v.CreatedAt,
		Cwd:         v.Cwd,
		UpdatedAt:   v.UpdatedAt,
	}
	if reason := sb.StopReason(); reason != "" {
		dto.StopReason = reason
		// A session with a stop reason has ended; the timestamp of that end is
		// the view's last update, which every route that ends a session records.
		dto.StoppedAt = millisPtr(v.UpdatedAt)
	}
	if at := sb.SnapshottedAt(); !at.IsZero() {
		dto.SnapshottedAt = millisPtr(at.UnixMilli())
	}
	if v.SourceSnapshotID != "" {
		dto.SourceSnapshotID = v.SourceSnapshotID
	}
	return dto
}

// --- session-scoped handlers -----------------------------------------------
//
// The stdin, fs and logs routes are bound to handlers that answer them; an
// unbound route (for example when its use case is not wired) answers with the
// one 501 path (router.go:ServeHTTP). Nothing here duplicates that envelope.
//
// The command route (command.go) and the stop route (handleStop below) ARE
// served. Nothing here guesses at the session resolution those routes need:
// sandboxIDFor + repo.Get is the same named-404 resolution both use, and
// TestNoHandlerEmitsGoneOrResumeCodes holds every route — served or not — to the
// no-410 / no-resume-code rule.

// handleStop serves POST /v2/sandboxes/sessions/{sessionID}/stop (capture.jsonl:21).
//
// The request is BODYLESS (content-length 0), so nothing is decoded: the route
// carries the session id in the path and nothing else. Reading a body here would
// turn a legitimate empty POST into a 400 on the empty-body path that decodeJSON
// deliberately accepts.
//
// The response is SessionResponse — {"session": {...}} — and ONLY that. The
// captured body (capture.jsonl:22) has no "sandbox" and no "routes", and
// validators.js:249-253 requires only session, so the narrower DTO is used
// rather than the create's three-field body. The session is rendered by the
// same sessionDTO the create and get handlers use, from the same recorded view:
// the stop body is not a hand-built map that could drift from them.
//
// STOPPED IS 200. This is not a second trade on top of the get route's: it is
// the same observation. A stop is a request that
// the client EXPECTS to succeed, and the sandbox it describes still exists and
// still describes itself. A 409 here would be wrong — 409 sandbox_stopped is
// what a COMMAND on the stopped sandbox gets — and a 410 would be retried by the
// SDK's withResume.
//
// IDEMPOTENT: stopping an already-stopped sandbox is 200 with the same body,
// because the use case returns nil for it and the SDK may call stop twice.
func (s *Deps) handleStop(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.Stop == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "POST %s is registered but no stop use case is wired", r.URL.Path)
	}

	sessionID := p["sessionID"]
	sandboxID, _, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q is not a session id", sessionID)
	}

	// The use case owns the epoch check for this route (StopSession), so a stale
	// id is its 410 and not a lookup done twice with two different answers.
	sb, err := s.Stop.StopSession(r.Context(), sessionID)
	if err != nil {
		return StopError(err, sessionID)
	}

	v, ok := s.Views.Get(sandboxID)
	if !ok {
		// Same fallback as the get route: describe what is known rather than
		// invent a region or a timestamp.
		now := views.NowMillis()
		v = views.View{Region: DefaultRegion, Timeout: DefaultTimeoutMS, Cwd: DefaultCwd,
			RequestedAt: now, CreatedAt: now, UpdatedAt: now}
	}
	v.UpdatedAt = views.NowMillis()
	s.Views.Put(sandboxID, v)

	httpx.WriteJSON(w, http.StatusOK, dto.SessionResponse{Session: sessionDTO(sb, v)})
	return nil
}
