package handlers

import (
	"errors"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/image"
)

// handleCreate serves POST /v3/sandboxes (capture.jsonl:1).
func (s *Deps) handleCreate(w http.ResponseWriter, r *http.Request, _ httpx.Params) error {
	var req createRequest
	if err := httpx.DecodeJSON(r.Body, &req); err != nil {
		return err
	}

	// persistent:true is refused at the call that asks for it. Durability is a
	// promise this backend cannot keep — nothing here persists across a process
	// restart — and a name that re-creates a fresh sandbox after a restart is a
	// different thing from a sandbox that survived one. Failing here says so
	// once, at the moment the expectation is formed, instead of letting a later
	// read quietly return something new under the same name.
	if req.Persistent != nil && *req.Persistent {
		return httpx.Errorf(httpx.CodeUnsupportedParameter,
			"persistent:true is not supported: sandboxes are in-memory and do not survive a restart; "+
				"omit the field or send false")
	}

	if req.ProjectID == "" {
		return httpx.Errorf(httpx.CodeBadRequest, "projectId is required")
	}
	if req.Source != nil {
		return s.createFromSnapshot(w, r, req)
	}
	if req.Image == "" {
		return httpx.Errorf(httpx.CodeBadRequest, "image is required")
	}

	// Managed names become configured references, everything else passes
	// through, and a configured target is never trusted past ParseImageRef.
	image, err := s.Images.Resolve(req.Image)
	if err != nil {
		return err
	}

	name := req.Name
	// The id is left empty when the client named the sandbox, so the use case
	// does not need to know which came from where: CreateCommand.ID "" means
	// "mint one" (usecase/create_command.go:17-22), and a supplied name is the id.
	sb, err := s.Create.CreateSandbox(r.Context(), sandbox.CreateCommand{
		ID:    name,
		Image: image,
		// The operator's -gid-policy, installed by the composition root. Without
		// it the command carries the zero policy (GIDRoot), so a binary started
		// with -gid-policy=from-uid would create every SDK sandbox with a
		// root-group container and report nothing wrong.
		GIDPolicy: s.GIDPolicy,
		// The guest's resolvers, installed by the composition root with the same
		// rule: a create through the API must get what -dns resolved, not a
		// default. An empty list is refused by the use case before Boot.
		DNS: s.DNS,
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
		return CreateError(name, err)
	}

	now := views.NowMillis()
	// Re-apply: the use case may have minted the id when none was supplied.
	name = sb.ID()
	v := views.View{
		Region:      DefaultRegion,
		Timeout:     req.Timeout,
		Cwd:         DefaultCwd,
		RequestedAt: now,
		CreatedAt:   now,
		UpdatedAt:   now,
		TeamID:      r.URL.Query().Get("teamId"),
		ProjectID:   req.ProjectID,
		Env:         req.Env,
	}
	if v.Timeout == 0 {
		v.Timeout = DefaultTimeoutMS
	}
	s.Views.Put(name, v)
	s.Repo.Put(sb)

	httpx.WriteJSON(w, http.StatusOK, dto.CreateSandboxResponse{
		Sandbox: sandboxDTO(sb, v),
		Session: sessionDTO(sb, v),
		// Always an array, never null: routes is required and an omitted or
		// null value fails the SDK's validator (validators.js:254-259).
		Routes: []dto.RouteDTO{},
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
// same pair with sandbox.ErrImageAndSource for any caller that skips this check.
//
// # Why the image is not resolved here
//
// A source create names no image: the use case materialises the snapshot's own
// image (usecase/create_command.go:156). Resolving req.Image would be resolving a field the
// request must not have sent.
func (s *Deps) createFromSnapshot(w http.ResponseWriter, r *http.Request, req createRequest) error {
	if req.Image != "" {
		return httpx.Errorf(httpx.CodeBadRequest,
			"name an image or a source snapshot, not both: this request carries image %q and a source", req.Image)
	}
	if req.Source.Type != "snapshot" {
		return httpx.Errorf(httpx.CodeBadRequest,
			"source.type must be %q, got %q: a snapshot is the only source this backend serves", "snapshot", req.Source.Type)
	}
	if req.Source.SnapshotID == "" {
		return httpx.Errorf(httpx.CodeBadRequest, "source.snapshotId is required for a source of type %q", req.Source.Type)
	}

	name := req.Name
	sb, err := s.Create.CreateSandbox(r.Context(), sandbox.CreateCommand{
		ID:               name,
		SourceSnapshotID: req.Source.SnapshotID,
		// The same operator settings every other create carries: the restored
		// guest is fresh, so its container gid policy and resolvers are decided
		// here exactly as for an image create.
		GIDPolicy: s.GIDPolicy,
		DNS:       s.DNS,
	})
	if err != nil {
		if sb != nil {
			name = sb.ID()
		}
		return CreateError(name, err)
	}

	now := views.NowMillis()
	name = sb.ID()
	v := views.View{
		Region:      DefaultRegion,
		Timeout:     req.Timeout,
		Cwd:         DefaultCwd,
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
		v.Timeout = DefaultTimeoutMS
	}
	s.Views.Put(name, v)
	s.Repo.Put(sb)

	httpx.WriteJSON(w, http.StatusOK, dto.CreateSandboxResponse{
		Sandbox: sandboxDTO(sb, v),
		Session: sessionDTO(sb, v),
		Routes:  []dto.RouteDTO{},
	})
	return nil
}

// createError maps a use case error to the client-facing one.
//
// A validation error is the client's (400 with the domain's own reason, which
// names the offending field); anything else is ours. The split is by domain
// sentinel rather than by string, so a new validation error is a compile-time
// decision here.
func CreateError(name string, err error) error {
	switch {
	case errors.Is(err, sandbox.ErrAtCapacity):
		// Branch FIRST, and on the sentinel rather than the message: this is the
		// one create failure whose status is neither the client's fault (400) nor
		// ours (500) — the request is valid and the box is full. It is checked
		// ahead of the validation arm because the admission refusal comes from a
		// state, not from the command, and it must not be able to fall into the
		// "anything else is ours" default, which would answer 500 and invite a
		// retry of a condition only the operator can change.
		return httpx.Errorf(httpx.CodeSandboxCapacityExhausted, "cannot create sandbox: %v", err)
	case errors.Is(err, sandbox.ErrSandboxExists):
		// A duplicate name is a visible conflict, not the 404 getOrCreate creates
		// on: adopting an existing sandbox under a request that asked for a new
		// one would hand the caller someone else's sandbox.
		return httpx.Errorf(httpx.CodeSandboxExists, "create sandbox %q: %v", name, err)
	case errors.Is(err, snapshot.ErrSnapshotNotFound):
		// The source names no created snapshot. 410 snapshot_not_found is the
		// SDK's "the thing this sandbox was built from is gone" signal, and the
		// one sandbox-level route that emits it: getOrCreate deletes the record
		// and re-creates from the image, which is exactly the intent. It is 410
		// rather than 404 so it cannot be mistaken for the name-route's
		// "create one" 404.
		return httpx.Errorf(httpx.CodeSnapshotNotFound, "create sandbox %q: %v", name, err)
	case errors.Is(err, sandbox.ErrImageAndSource):
		// Reachable only through the use case: the handler refuses the pair
		// first, and this arm keeps a future caller that skips that check from
		// rendering a client mistake as a 500.
		return httpx.Errorf(httpx.CodeBadRequest, "create sandbox %q: %v", name, err)
	case errors.Is(err, sandbox.ErrNoResolver):
		// The daemon was started without -dns. That is the client's to fix (pass
		// a resolver, or stop asking for a sandbox the daemon cannot serve), and
		// 400 says so; a 500 would invite a retry of a configuration that will
		// stay broken.
		return httpx.Errorf(httpx.CodeBadRequest, "create sandbox %q: %v", name, err)
	case errors.Is(err, image.ErrInvalidImageRef),
		errors.Is(err, sandbox.ErrInvalidMemory),
		errors.Is(err, sandbox.ErrInvalidVCPUs),
		errors.Is(err, sandbox.ErrInvalidID):
		return httpx.Errorf(httpx.CodeBadRequest, "cannot create sandbox: %v", err)
	default:
		// The use case wraps the cause in ErrCompensated whatever the failure
		// was; the cause is what a client needs to see, and the compensation
		// detail stays in the message so a leak is visible rather than hidden.
		return httpx.Errorf(httpx.CodeInternal, "create sandbox %q: %v", name, err)
	}
}
