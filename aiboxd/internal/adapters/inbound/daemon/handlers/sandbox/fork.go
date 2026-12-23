package sandbox

import (
	"encoding/json"
	"errors"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	domainsandbox "aiboxd/internal/domain/sandbox"
)

// forkRequest is the POST /v2/sandboxes/{name}/fork body (api-client.js:199-225).
//
// The sourceSandbox is the path segment, projectId and teamId ride the query
// string, and the body is the create body minus source, architecture and
// credentials. Every field the SDK can send is MODELLED, even the ones this
// daemon refuses: decodeJSON rejects unknown keys, so an omitted field would turn
// a fork that carries it into a generic bad_request instead of the honest
// unsupported_parameter naming the parameter.
//
// The refused fields are json.RawMessage for the same reason update's are:
// presence alone is the decision, and a malformed nested shape still answers
// unsupported_parameter rather than failing decode with a type error about a
// parameter we do not support.
type forkRequest struct {
	Name                       string            `json:"name"`
	Timeout                    *int64            `json:"timeout"`
	Resources                  *createResources  `json:"resources"`
	Image                      string            `json:"image"`
	Env                        map[string]string `json:"env"`
	Persistent                 *bool             `json:"persistent"`
	Ports                      *[]int            `json:"ports"`
	NetworkPolicy              json.RawMessage   `json:"networkPolicy"`
	NetworkID                  json.RawMessage   `json:"networkId"`
	Mounts                     json.RawMessage   `json:"mounts"`
	Tags                       json.RawMessage   `json:"tags"`
	SnapshotExpiration         json.RawMessage   `json:"snapshotExpiration"`
	ExpiryNotificationLeadTime json.RawMessage   `json:"expiryNotificationLeadTime"`
	KeepLastSnapshots          json.RawMessage   `json:"keepLastSnapshots"`
	Region                     json.RawMessage   `json:"region"`
	FailoverRegions            json.RawMessage   `json:"failoverRegions"`
}

// handleFork serves POST /v2/sandboxes/{name}/fork (Sandbox.fork()).
//
// The fork copies the source's config and starts its disk from the source's
// preserved rootfs (or its base image when the source has none). name, timeout,
// resources, image and env are honoured; every other SDK fork field is refused
// by name with 400 unsupported_parameter rather than accepted and ignored.
// persistent:false is accepted as a no-op because it agrees with the always-false
// value the wire reports; persistent:true is refused, as on create.
//
// The answer is a SandboxAndSessionResponse with a REQUIRED routes array, so the
// SDK's parseOrThrow sees the same shape create and get return.
func (d Deps) handleFork(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	var req forkRequest
	if err := httpx.DecodeJSON(r.Body, &req); err != nil {
		return err
	}

	sourceName := p["name"]
	if _, err := d.Repo.Get(sourceName); err != nil {
		if errors.Is(err, domainsandbox.ErrSandboxNotFound) {
			return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", sourceName)
		}
		return err
	}
	ports, err := parsePorts(req.Ports)
	if err != nil {
		return err
	}

	if req.Persistent != nil && *req.Persistent {
		return httpx.Errorf(httpx.CodeUnsupportedParameter,
			"fork %q: persistent:true is not supported: sandboxes are in-memory and do not survive a restart; "+
				"omit the field or send false", sourceName)
	}
	if err := refuseUnsupportedForkFields(sourceName, req); err != nil {
		return err
	}

	projectID := r.URL.Query().Get("projectId")
	if projectID == "" {
		return httpx.Errorf(httpx.CodeBadRequest, "projectId is required")
	}

	imageRef := ""
	if req.Image != "" {
		resolved, ierr := d.Images.Resolve(req.Image)
		if ierr != nil {
			return imageResolveError(ierr)
		}
		imageRef = resolved
	}
	memoryMiB, vcpus, err := parseCreateResources(req.Resources)
	if err != nil {
		return err
	}

	if d.Fork == nil {
		return httpx.Errorf(httpx.CodeNotImplemented,
			"POST %s is registered but no fork use case is wired", r.URL.Path)
	}

	sb, err := d.Fork.ForkSandbox(r.Context(), domainsandbox.ForkCommand{
		SourceID:  sourceName,
		DestID:    req.Name,
		Image:     imageRef,
		MemoryMiB: memoryMiB,
		VCPUs:     vcpus,
		GIDPolicy: d.GIDPolicy,
		DNS:       d.DNS,
		Ports:     ports,
		Env:       req.Env,
	})
	if err != nil {
		if errors.Is(err, domainsandbox.ErrSandboxNotFound) {
			return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", sourceName)
		}
		return CreateError(req.Name, err)
	}

	now := views.NowMillis()
	name := sb.ID()
	v := d.forkView(req, sourceName, projectID, r.URL.Query().Get("teamId"), now)
	d.Views.Put(name, v)
	d.Repo.Put(sb)

	httpx.WriteJSON(w, http.StatusOK, dto.SandboxAndSessionResponse{
		Sandbox: sandboxDTO(sb, v),
		Session: shared.SessionDTO(sb, v),
		// Always an array, never null: routes is required and an omitted or
		// null value fails the SDK's validator.
		Routes: routesFor(r, sb.ID(), sb.Ports()),
	})
	return nil
}

// forkView builds the fork's wire view from the source's recorded view, applying
// the honoured overrides. The source view is read-only here: the fork gets its
// own record and the source's stays untouched.
func (d Deps) forkView(req forkRequest, sourceName, projectID, teamID string, now int64) views.View {
	base, ok := d.Views.Get(sourceName)
	if !ok {
		base = shared.DegradedView(now)
	}
	v := views.View{
		Region:      base.Region,
		Timeout:     base.Timeout,
		Cwd:         base.Cwd,
		RequestedAt: now,
		CreatedAt:   now,
		UpdatedAt:   now,
		TeamID:      teamID,
		ProjectID:   projectID,
		Env:         base.Env,
	}
	if v.TeamID == "" {
		v.TeamID = base.TeamID
	}
	if v.Region == "" {
		v.Region = shared.DefaultRegion
	}
	if v.Cwd == "" {
		v.Cwd = shared.DefaultCwd
	}
	if v.Timeout == 0 {
		v.Timeout = shared.DefaultTimeoutMS
	}
	if req.Timeout != nil {
		v.Timeout = *req.Timeout
		if v.Timeout == 0 {
			v.Timeout = shared.DefaultTimeoutMS
		}
	}
	if req.Env != nil {
		v.Env = req.Env
	}
	return v
}

// refuseUnsupportedForkFields refuses every fork field this daemon has no
// concept of, one by one, naming the parameter and why. The order matches the
// SDK's fork body (api-client.js:204-221); the first refused field is reported.
func refuseUnsupportedForkFields(source string, req forkRequest) error {
	refusals := []struct {
		field string
		raw   json.RawMessage
		why   string
	}{
		{"networkPolicy", req.NetworkPolicy,
			"sandboxes have no network policy this daemon can apply"},
		{"networkId", req.NetworkID,
			"sandboxes attach to no selectable network"},
		{"mounts", req.Mounts,
			"sandboxes have no mounted drives"},
		{"tags", req.Tags,
			"sandboxes carry no tags"},
		{"snapshotExpiration", req.SnapshotExpiration,
			"snapshots have no per-sandbox expiration policy"},
		{"expiryNotificationLeadTime", req.ExpiryNotificationLeadTime,
			"snapshots have no per-sandbox expiry notifications"},
		{"keepLastSnapshots", req.KeepLastSnapshots,
			"sandboxes keep no automatic snapshot history"},
		{"region", req.Region,
			"a sandbox's region is fixed at create time"},
		{"failoverRegions", req.FailoverRegions,
			"sandboxes have no failover regions"},
	}
	for _, r := range refusals {
		if len(r.raw) == 0 {
			continue
		}
		return httpx.Errorf(httpx.CodeUnsupportedParameter,
			"fork %q: %s is not supported: %s; omit the field", source, r.field, r.why)
	}
	return nil
}
