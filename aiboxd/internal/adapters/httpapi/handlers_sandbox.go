package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"aiboxd/internal/app"
	"aiboxd/internal/domain"
)

// The sandbox-level handlers: create, get and list. They are thin on purpose —
// decode, translate, delegate to the use case, render — and every failure leaves
// through the error the dispatcher renders, so there is one envelope and one
// status mapping (errors.go:statusForCode).
//
// What they own that the use case cannot: the mapping from wire names to domain
// ids, the session view (views.go), and the refusal of the
// parameters and states this backend cannot serve.

// Defaults for the wire fields a client may omit: the SDK's documented default
// where it has one, and this backend's own choice otherwise.
const (
	// defaultRegion is the SDK's own documented default:
	// DEFAULT_SANDBOX_REGION = "iad1" (constants.js:5) and "The region to create
	// the sandbox in. Defaults to `iad1`" (sandbox.d.ts:97). It is chosen because
	// a client that omits region expects that value back.
	defaultRegion = "iad1"
	// defaultCwd is the directory a session serves as its cwd, and it is
	// domain.DefaultWorkingDir rather than a literal here: internal/adapters/
	// artifacts materialises that same path inside every image it packs, and
	// this package must not import an adapter (TestHTTPAPIImportsNoAdapter), so
	// the one value lives one layer below both. The path itself is THIS
	// BACKEND'S choice, not an observed Vercel response; domain.DefaultWorkingDir
	// records where it comes from.
	defaultCwd = domain.DefaultWorkingDir
	// defaultTimeoutMS is the timeout the driver requests (capture.jsonl:1), and
	// what this backend echoes when a create omits one.
	defaultTimeoutMS = 60000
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
	// handlers_sandbox.go:handleCreate needs to apply the image/source rules.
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

// handleCreate serves POST /v3/sandboxes (capture.jsonl:1).
func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request, _ Params) error {
	var req createRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		return err
	}

	// persistent:true is refused at the call that asks for it. Durability is a
	// promise this backend cannot keep — nothing here persists across a process
	// restart — and a name that re-creates a fresh sandbox after a restart is a
	// different thing from a sandbox that survived one. Failing here says so
	// once, at the moment the expectation is formed, instead of letting a later
	// read quietly return something new under the same name.
	if req.Persistent != nil && *req.Persistent {
		return errorf(CodeUnsupportedParameter,
			"persistent:true is not supported: sandboxes are in-memory and do not survive a restart; "+
				"omit the field or send false")
	}

	if req.ProjectID == "" {
		return errorf(CodeBadRequest, "projectId is required")
	}
	if req.Source != nil {
		return s.createFromSnapshot(w, r, req)
	}
	if req.Image == "" {
		return errorf(CodeBadRequest, "image is required")
	}

	// S4: managed names become configured references, everything else passes
	// through, and a configured target is never trusted past ParseImageRef.
	image, err := s.images.resolve(req.Image)
	if err != nil {
		return err
	}

	name := req.Name
	// The id is left empty when the client named the sandbox, so the use case
	// does not need to know which came from where: CreateCommand.ID "" means
	// "mint one" (create.go:98-101), and a supplied name is the id.
	sb, err := s.create.CreateSandbox(r.Context(), app.CreateCommand{
		ID:    name,
		Image: image,
		// The operator's -gid-policy, installed by the composition root. Without
		// it the command carries the zero policy (GIDRoot), so a binary started
		// with -gid-policy=from-uid would create every SDK sandbox with a
		// root-group container and report nothing wrong.
		GIDPolicy: s.gidPolicy,
		// The guest's resolvers, installed by the composition root with the same
		// rule: a create through the API must get what -dns resolved, not a
		// default. An empty list is refused by the use case before Boot.
		DNS: s.dns,
	})
	if err != nil {
		// The FAILED aggregate is returned alongside the error and still carries
		// the id, and for an unnamed create it is the ONLY place the minted id
		// exists: `name` above is "" by construction, so passing it on rendered
		// `create sandbox ""` and told the operator nothing about the sandbox that
		// actually failed. A validation error never reaches build() and returns a
		// nil aggregate, and there the request's own name is all there is — empty
		// for an unnamed create, which is correct: no sandbox was constructed.
		if sb != nil {
			name = sb.ID()
		}
		return createError(name, err)
	}

	now := nowMillis()
	// Re-apply: the use case may have minted the id when none was supplied.
	name = sb.ID()
	v := view{
		Region:      defaultRegion,
		Timeout:     req.Timeout,
		Cwd:         defaultCwd,
		RequestedAt: now,
		CreatedAt:   now,
		UpdatedAt:   now,
		TeamID:      r.URL.Query().Get("teamId"),
		ProjectID:   req.ProjectID,
		Env:         req.Env,
	}
	if v.Timeout == 0 {
		v.Timeout = defaultTimeoutMS
	}
	s.views.put(name, v)
	s.repo.Put(sb)

	writeJSON(w, http.StatusOK, CreateSandboxResponse{
		Sandbox: sandboxDTO(sb, v),
		Session: sessionDTO(sb, v),
		// Always an array, never null: routes is required and an omitted or
		// null value fails the SDK's validator (validators.js:254-259).
		Routes: []RouteDTO{},
	})
	return nil
}

// createFromSnapshot serves the create whose body named a source snapshot: the
// snapshot's disk becomes the new sandbox's writable and the guest is
// re-provisioned with Resume.
//
// # Why image + source is a 400 and not a priority rule
//
// The two name what the disk is built from and what it already is, so one of
// them wins only by silently ignoring the other. api-client.js:173-195 sends
// both keys when a caller passed both, so the collision is reachable; a client
// that gets an error learns which field to drop, and the use case refuses the
// same pair with app.ErrImageAndSource for any caller that skips this check.
//
// # Why the image is not resolved here
//
// A source create names no image: the use case materialises the snapshot's own
// image (create.go:build). Resolving req.Image would be resolving a field the
// request must not have sent.
func (s *Server) createFromSnapshot(w http.ResponseWriter, r *http.Request, req createRequest) error {
	if req.Image != "" {
		return errorf(CodeBadRequest,
			"name an image or a source snapshot, not both: this request carries image %q and a source", req.Image)
	}
	if req.Source.Type != "snapshot" {
		return errorf(CodeBadRequest,
			"source.type must be %q, got %q: a snapshot is the only source this backend serves", "snapshot", req.Source.Type)
	}
	if req.Source.SnapshotID == "" {
		return errorf(CodeBadRequest, "source.snapshotId is required for a source of type %q", req.Source.Type)
	}

	name := req.Name
	sb, err := s.create.CreateSandbox(r.Context(), app.CreateCommand{
		ID:               name,
		SourceSnapshotID: req.Source.SnapshotID,
		// The same operator settings every other create carries: the restored
		// guest is fresh, so its container gid policy and resolvers are decided
		// here exactly as for an image create.
		GIDPolicy: s.gidPolicy,
		DNS:       s.dns,
	})
	if err != nil {
		if sb != nil {
			name = sb.ID()
		}
		return createError(name, err)
	}

	now := nowMillis()
	name = sb.ID()
	v := view{
		Region:      defaultRegion,
		Timeout:     req.Timeout,
		Cwd:         defaultCwd,
		RequestedAt: now,
		CreatedAt:   now,
		UpdatedAt:   now,
		TeamID:      r.URL.Query().Get("teamId"),
		ProjectID:   req.ProjectID,
		Env:         req.Env,
		// Recorded so the session DTO reports the disk this sandbox booted
		// from; the aggregate carries the same id on currentSnapshotId.
		SourceSnapshotID: req.Source.SnapshotID,
	}
	if v.Timeout == 0 {
		v.Timeout = defaultTimeoutMS
	}
	s.views.put(name, v)
	s.repo.Put(sb)

	writeJSON(w, http.StatusOK, CreateSandboxResponse{
		Sandbox: sandboxDTO(sb, v),
		Session: sessionDTO(sb, v),
		Routes:  []RouteDTO{},
	})
	return nil
}

// createError maps a use case error to the client-facing one.
//
// A validation error is the client's (400 with the domain's own reason, which
// names the offending field); anything else is ours. The split is by domain
// sentinel rather than by string, so a new validation error is a compile-time
// decision here.
func createError(name string, err error) error {
	switch {
	case errors.Is(err, app.ErrAtCapacity):
		// Branch FIRST, and on the sentinel rather than the message: this is the
		// one create failure whose status is neither the client's fault (400) nor
		// ours (500) — the request is valid and the box is full. It is checked
		// ahead of the validation arm because the admission refusal comes from a
		// state, not from the command, and it must not be able to fall into the
		// "anything else is ours" default, which would answer 500 and invite a
		// retry of a condition only the operator can change.
		return errorf(CodeSandboxCapacityExhausted, "cannot create sandbox: %v", err)
	case errors.Is(err, app.ErrSandboxExists):
		// A duplicate name is a visible conflict, not the 404 getOrCreate creates
		// on: adopting an existing sandbox under a request that asked for a new
		// one would hand the caller someone else's sandbox.
		return errorf(CodeSandboxExists, "create sandbox %q: %v", name, err)
	case errors.Is(err, app.ErrSnapshotNotFound):
		// The source names no created snapshot. 410 snapshot_not_found is the
		// SDK's "the thing this sandbox was built from is gone" signal, and the
		// one sandbox-level route that emits it: getOrCreate deletes the record
		// and re-creates from the image, which is exactly the intent. It is 410
		// rather than 404 so it cannot be mistaken for the name-route's
		// "create one" 404.
		return errorf(CodeSnapshotNotFound, "create sandbox %q: %v", name, err)
	case errors.Is(err, app.ErrImageAndSource):
		// Reachable only through the use case: the handler refuses the pair
		// first, and this arm keeps a future caller that skips that check from
		// rendering a client mistake as a 500.
		return errorf(CodeBadRequest, "create sandbox %q: %v", name, err)
	case errors.Is(err, app.ErrNoResolver):
		// The daemon was started without -dns. That is the client's to fix (pass
		// a resolver, or stop asking for a sandbox the daemon cannot serve), and
		// 400 says so; a 500 would invite a retry of a configuration that will
		// stay broken.
		return errorf(CodeBadRequest, "create sandbox %q: %v", name, err)
	case errors.Is(err, domain.ErrInvalidImageRef),
		errors.Is(err, domain.ErrInvalidMemory),
		errors.Is(err, domain.ErrInvalidVCPUs),
		errors.Is(err, domain.ErrInvalidID):
		return errorf(CodeBadRequest, "cannot create sandbox: %v", err)
	default:
		// The use case wraps the cause in ErrCompensated whatever the failure
		// was; the cause is what a client needs to see, and the compensation
		// detail stays in the message so a leak is visible rather than hidden.
		return errorf(CodeInternal, "create sandbox %q: %v", name, err)
	}
}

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
// 4xx that is never 410 — see resumeError).
//
// A plain GET never consults the resume use case, which is why an unwired
// server still serves every sandbox: only ?resume=true answers 501.
func (s *Server) handleGet(w http.ResponseWriter, r *http.Request, p Params) error {
	name := p["name"]
	now := nowMillis()

	sb, err := s.repo.Get(name)
	if err != nil {
		if errors.Is(err, domain.ErrSandboxNotFound) {
			// 404 is the SDK's designed "create one" signal for getOrCreate
			// (sandbox.js:557-564), so an unknown NAME must be exactly this.
			return errorf(CodeSandboxNotFound, "sandbox %q not found", name)
		}
		return err
	}

	var resumed *bool
	if r.URL.Query().Get("resume") == "true" {
		if s.resume == nil {
			return errorf(CodeNotImplemented,
				"GET %s?resume=true is registered but no resume use case is wired", r.URL.Path)
		}
		res, err := s.resume.ResumeSandbox(r.Context(), app.ResumeCommand{
			ID: name,
			// The operator's resolvers, as every create gets: a resumed guest is
			// fresh and needs them for the same reason a new one does.
			DNS:       s.dns,
			GIDPolicy: s.gidPolicy,
		})
		if err != nil {
			return resumeError(err, name)
		}
		// The aggregate that ANSWERED, which for a real resume is the one with
		// the new epoch: rendering the pre-resume copy would hand the client the
		// session id it just left.
		sb = res.Sandbox
		did := res.Resumed
		resumed = &did
	}

	v, ok := s.views.get(name)
	if !ok {
		// A sandbox with no view can only come from a store reset or a
		// sandbox registered before this layer existed. Rather than invent a
		// region or timestamp, describe what is known.
		v = view{Region: defaultRegion, Timeout: defaultTimeoutMS, Cwd: defaultCwd,
			RequestedAt: now, CreatedAt: now, UpdatedAt: now}
	}
	if resumed != nil {
		// A boot is an update: the session's timestamps move with it.
		v.UpdatedAt = nowMillis()
		s.views.put(name, v)
	}
	writeJSON(w, http.StatusOK, SandboxAndSessionResponse{
		Sandbox: sandboxDTO(sb, v),
		Session: sessionDTO(sb, v),
		Routes:  []RouteDTO{},
		Resumed: resumed,
	})
	return nil
}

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
func (s *Server) handleList(w http.ResponseWriter, r *http.Request, _ Params) error {
	project := r.URL.Query().Get("project")

	views := s.views.all()
	items := make([]SandboxDTO, 0, len(views))
	for _, v := range views {
		if project != "" && v.ProjectID != project {
			continue
		}
		sb, err := s.repo.Get(v.SandboxID)
		if err != nil {
			// A view with no sandbox is a bookkeeping bug, not a client one:
			// skip it rather than fail the whole list for every other client.
			continue
		}
		items = append(items, sandboxDTO(sb, v))
	}

	writeJSON(w, http.StatusOK, SandboxListResponse{
		Sandboxes:  items,
		Pagination: CursorPagination{Count: len(items), Next: nil},
	})
	return nil
}

// sandboxDTO renders the wire sandbox for sb. The session id comes from the
// aggregate's current epoch, not from a re-derivation of the sandbox id: a
// resumed sandbox serves `sess_<name>_<n>` and anything else here would tell the
// client to keep using the id it just left.
func sandboxDTO(sb *domain.Sandbox, v view) SandboxDTO {
	dto := SandboxDTO{
		Name:             sb.ID(),
		Persistent:       false,
		CreatedAt:        v.CreatedAt,
		UpdatedAt:        v.UpdatedAt,
		CurrentSessionID: sb.CurrentSessionID(),
		Status:           sandboxStatus(sb.State()),
	}
	// The snapshot reference lives on the AGGREGATE, not the view: a delete
	// clears it on the sandbox (app/snapshots.go:clearReferences), and a view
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
// the same reason currentSnapshotId is: a resume clears them (domain/sandbox.go
// SetStopReason, ClearSnapshot), and only one of the two copies can be the truth.
// They are emitted only when they have a value, so a plain running session
// renders exactly the ten required keys.
func sessionDTO(sb *domain.Sandbox, v view) SessionDTO {
	dto := SessionDTO{
		ID:          sb.CurrentSessionID(),
		Memory:      int64(sb.MemoryMiB()),
		VCPUs:       int(sb.VCPUs()),
		Region:      v.Region,
		Timeout:     v.Timeout,
		Status:      sessionStatus(sb.State()),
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
// The stdin, fs and logs routes are registered but unbound: they belong to a
// later increment and the dispatcher answers them with the one 501 path
// (router.go:ServeHTTP). Nothing here duplicates that envelope.
//
// The command route (handlers_command.go) and the stop route (handleStop below)
// ARE served. Nothing here guesses at the session resolution those routes need:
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
func (s *Server) handleStop(w http.ResponseWriter, r *http.Request, p Params) error {
	if s.stop == nil {
		return errorf(CodeNotImplemented, "POST %s is registered but no stop use case is wired", r.URL.Path)
	}

	sessionID := p["sessionID"]
	sandboxID, _, ok := domain.ParseSessionID(sessionID)
	if !ok {
		return errorf(CodeSandboxNotFound, "session %q is not a session id", sessionID)
	}

	// The use case owns the epoch check for this route (StopSession), so a stale
	// id is its 410 and not a lookup done twice with two different answers.
	sb, err := s.stop.StopSession(r.Context(), sessionID)
	if err != nil {
		return stopError(err, sessionID)
	}

	v, ok := s.views.get(sandboxID)
	if !ok {
		// Same fallback as the get route: describe what is known rather than
		// invent a region or a timestamp.
		now := nowMillis()
		v = view{Region: defaultRegion, Timeout: defaultTimeoutMS, Cwd: defaultCwd,
			RequestedAt: now, CreatedAt: now, UpdatedAt: now}
	}
	v.UpdatedAt = nowMillis()
	s.views.put(sandboxID, v)

	writeJSON(w, http.StatusOK, SessionResponse{Session: sessionDTO(sb, v)})
	return nil
}
