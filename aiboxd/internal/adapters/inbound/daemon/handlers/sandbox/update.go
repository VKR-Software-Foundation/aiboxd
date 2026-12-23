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

// updateRequest is the PATCH /v2/sandboxes/{name} body (api-client.js:633-656).
//
// Every field the pinned SDK can send is MODELLED, even the ones that are
// refused: decodeJSON rejects unknown keys, so an omitted field would turn
// every update that carries it into a generic bad_request instead of the
// honest unsupported_parameter naming the parameter.
//
// The refused fields are json.RawMessage rather than typed values. This
// handler never reads their contents — presence alone is the decision — and a
// RawMessage keeps the refusal independent of the field's wire type, so a
// malformed nested shape still answers unsupported_parameter rather than
// failing decode with a type error about a parameter we do not support.
//
// Persistent is *bool because true and false mean different things: true asks
// for a durability guarantee this daemon cannot keep (refused, as on create),
// while false agrees with the always-false value the wire reports and is
// accepted as a no-op.
type updateRequest struct {
	Persistent                 *bool           `json:"persistent"`
	Resources                  json.RawMessage `json:"resources"`
	Timeout                    json.RawMessage `json:"timeout"`
	NetworkPolicy              json.RawMessage `json:"networkPolicy"`
	NetworkID                  json.RawMessage `json:"networkId"`
	Tags                       json.RawMessage `json:"tags"`
	Ports                      *[]int          `json:"ports"`
	SnapshotExpiration         json.RawMessage `json:"snapshotExpiration"`
	ExpiryNotificationLeadTime json.RawMessage `json:"expiryNotificationLeadTime"`
	KeepLastSnapshots          json.RawMessage `json:"keepLastSnapshots"`
	CurrentSnapshotID          json.RawMessage `json:"currentSnapshotId"`
	Region                     json.RawMessage `json:"region"`
	FailoverRegions            json.RawMessage `json:"failoverRegions"`
	Mounts                     json.RawMessage `json:"mounts"`
}

// handleUpdate serves PATCH /v2/sandboxes/{name} (Sandbox.update(),
// sandbox.js:1120-1159).
//
// PORTS IS THE ONE FIELD UPDATE CAN CHANGE: it replaces the sandbox's port
// declaration and answers the new routes. Everything else is fixed: the
// aggregate's sizing is fixed at create time with no setters (resources), this
// daemon has no session deadline (timeout), no tags, mounts, network
// selection/policy, per-sandbox snapshot policy or region choice, and persistent
// is always false. Rather than silently
// ignore a field the caller asked for, each one is refused by name with 400
// unsupported_parameter; the only accepted bodies are those that ask for
// nothing ({} or persistent:false), which answer the full current sandbox so
// the SDK's `this.sandbox = response.json.sandbox` keeps a complete handle.
//
// An accepted no-op does NOT move updatedAt: nothing was updated, and bumping
// the timestamp would claim a change that did not happen.
//
// The state decision comes from shared.RefuseSession, which forwards to the
// ONE table in sandbox.AssessRecord: a stopped preserved sandbox is 410
// sandbox_stopped, a failed or discarded one is 409 sandbox_not_resumable, and
// the transient states are the same 422/409 answers every other route gives.
// Unsupported fields are refused BEFORE the state check so a caller is not
// told to resume and retry a request that would still be unsupported.
func (d Deps) handleUpdate(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	var req updateRequest
	if err := httpx.DecodeJSON(r.Body, &req); err != nil {
		return err
	}

	name := p["name"]
	sb, err := d.Repo.Get(name)
	if err != nil {
		if errors.Is(err, domainsandbox.ErrSandboxNotFound) {
			return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", name)
		}
		return err
	}

	if req.Persistent != nil && *req.Persistent {
		return httpx.Errorf(httpx.CodeUnsupportedParameter,
			"update %q: persistent:true is not supported: sandboxes are in-memory and do not survive a restart; "+
				"omit the field or send false", name)
	}
	if err := refuseUnsupportedUpdateFields(name, req); err != nil {
		return err
	}

	ports, err := parsePorts(req.Ports)
	if err != nil {
		return err
	}

	if err := shared.RefuseSession(sb, sb.CurrentSessionID()); err != nil {
		return err
	}

	if req.Ports != nil {
		if err := sb.SetPorts(ports); err != nil {
			return httpx.Errorf(httpx.CodeBadRequest, "ports: %v", err)
		}
	}

	v, ok := d.Views.Get(name)
	if !ok {
		v = shared.DegradedView(views.NowMillis())
	}
	routes := routesFor(r, sb.ID(), sb.Ports())
	httpx.WriteJSON(w, http.StatusOK, dto.UpdateSandboxResponse{
		Sandbox: sandboxDTO(sb, v),
		Routes:  &routes,
	})
	return nil
}

// refuseUnsupportedUpdateFields refuses every update field this daemon cannot
// honour, one by one, naming the parameter and why. The order matches the
// SDK's own body (api-client.js:638-653); the first refused field is reported.
func refuseUnsupportedUpdateFields(name string, req updateRequest) error {
	refusals := []struct {
		field string
		raw   json.RawMessage
		why   string
	}{
		{"resources", req.Resources,
			"vcpus and memory are fixed at create time and cannot be changed"},
		{"timeout", req.Timeout,
			"this daemon has no session deadline to extend"},
		{"networkPolicy", req.NetworkPolicy,
			"sandboxes have no network policy this daemon can apply"},
		{"networkId", req.NetworkID,
			"sandboxes attach to no selectable network"},
		{"tags", req.Tags,
			"sandboxes carry no tags"},
		{"snapshotExpiration", req.SnapshotExpiration,
			"snapshots have no per-sandbox expiration policy"},
		{"expiryNotificationLeadTime", req.ExpiryNotificationLeadTime,
			"snapshots have no per-sandbox expiry notifications"},
		{"keepLastSnapshots", req.KeepLastSnapshots,
			"sandboxes keep no automatic snapshot history"},
		{"currentSnapshotId", req.CurrentSnapshotID,
			"a sandbox's current snapshot is set by the snapshot and resume routes, not by update"},
		{"region", req.Region,
			"a sandbox's region is fixed at create time"},
		{"failoverRegions", req.FailoverRegions,
			"sandboxes have no failover regions"},
		{"mounts", req.Mounts,
			"sandboxes have no mounted drives"},
	}
	for _, r := range refusals {
		if len(r.raw) == 0 {
			continue
		}
		return httpx.Errorf(httpx.CodeUnsupportedParameter,
			"update %q: %s is not supported: %s; omit the field", name, r.field, r.why)
	}
	return nil
}

// handleExtendTimeout serves POST .../sessions/{sessionID}/extend-timeout.
//
// The route exists because Sandbox.update({timeout}) fires it BEFORE the PATCH
// when the session is running (sandbox.js:1128-1135). This daemon has no
// session deadline, so there is nothing to extend: answering a typed 400
// unsupported_parameter says that, instead of a generic 404 that reads as "this
// session or route does not exist". The SDK rethrows both (only 410/422 are
// caught), so update({timeout}) still fails, now with the real reason.
func (d Deps) handleExtendTimeout(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	return httpx.Errorf(httpx.CodeUnsupportedParameter,
		"extend-timeout is not supported: this daemon has no session deadline to extend")
}

// handleSessionNetworkPolicy serves POST .../sessions/{sessionID}/network-policy.
//
// Sandbox.update({networkPolicy}) fires it BEFORE the PATCH when the session is
// live (sandbox.js:1136). Sandboxes here have no network policy, so the same
// typed unsupported_parameter refusal is the honest answer rather than a 404.
func (d Deps) handleSessionNetworkPolicy(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	return httpx.Errorf(httpx.CodeUnsupportedParameter,
		"network-policy is not supported: sandboxes have no network policy this daemon can apply")
}
