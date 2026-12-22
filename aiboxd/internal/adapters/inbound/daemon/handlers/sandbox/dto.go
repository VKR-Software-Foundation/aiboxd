package sandbox

import (
	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/views"
	domainsandbox "aiboxd/internal/domain/sandbox"
)

// sandboxDTO renders the wire sandbox for sb. The session id comes from the
// aggregate's current epoch, not from a re-derivation of the sandbox id: a
// resumed sandbox serves `sess_<name>_<n>` and anything else here would tell the
// client to keep using the id it just left.
func sandboxDTO(sb *domainsandbox.Sandbox, v views.View) dto.SandboxDTO {
	out := dto.SandboxDTO{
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
		out.CurrentSnapshotID = id
	}
	return out
}
