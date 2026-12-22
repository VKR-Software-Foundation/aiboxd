package shared

import (
	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/sandbox"
)

// SessionDTO renders the wire session for sb. memory and vcpus come from the
// aggregate because they are what actually runs; the rest is the recorded view.
//
// The four optional facts are filled from the AGGREGATE rather than the view for
// the same reason currentSnapshotId is: a resume clears them (model/sandbox_transition.go
// SettleResume, ForgetSnapshot), and only one of the two copies can be the truth.
// They are emitted only when they have a value, so a plain running session
// renders exactly the ten required keys.
func SessionDTO(sb *sandbox.Sandbox, v views.View) dto.SessionDTO {
	out := dto.SessionDTO{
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
		out.StopReason = reason
		// A session with a stop reason has ended; the timestamp of that end is
		// the view's last update, which every route that ends a session records.
		out.StoppedAt = MillisPtr(v.UpdatedAt)
	}
	if at := sb.SnapshottedAt(); !at.IsZero() {
		out.SnapshottedAt = MillisPtr(at.UnixMilli())
	}
	if v.SourceSnapshotID != "" {
		out.SourceSnapshotID = v.SourceSnapshotID
	}
	return out
}

// MillisPtr is pointer(UnixMilli) for the optional timestamp fields.
func MillisPtr(ms int64) *int64 { return &ms }
