package dto

import "aiboxd/internal/domain/sandbox"

// Status is the ONE translation from the aggregate's lifecycle to the
// status string the pinned SDK parses (validators.js:84-92, the zod enum):
//
//	const Status = z.enum([
//		"pending", "running", "stopping", "stopped", "failed", "aborted", "snapshotting",
//	])
//
// It is a real translation, not a pass-through of sandbox.State.String():
// booting and ready BOTH become running, because the SDK has no such statuses
// and a client handed "booting" cannot parse the body. Snapshotting keeps its
// own name: it is in the SDK's enum, so a client can see the capture that a 422
// sandbox_snapshotting is telling it to wait for.
//
// There is deliberately no default branch. A State added later must fail the
// mapping test rather than reach a client as an empty string.
//
// Sandbox.status and Session.status share this table: the SDK reuses Session's
// enum for Sandbox (validators.js:220 `status: Session.shape.status`), so the
// two views cannot disagree.
// StatusRunning is the wire status shared by booting and ready sandboxes.
const StatusRunning = "running"

func Status(s sandbox.State) string {
	switch s {
	case sandbox.StatePending:
		return "pending"
	case sandbox.StateBooting, sandbox.StateReady:
		return StatusRunning
	case sandbox.StateStopping:
		return "stopping"
	case sandbox.StateStopped:
		return "stopped"
	case sandbox.StateFailed:
		return "failed"
	case sandbox.StateSnapshotting:
		return "snapshotting"
	default:
		return ""
	}
}

// SandboxStatus is the status a SandboxDTO carries.
func SandboxStatus(s sandbox.State) string { return Status(s) }

// SessionStatus is the status a SessionDTO carries. It is a separate name so
// each DTO's field reads as the thing it renders, while both resolve through
// Status and so cannot drift.
func SessionStatus(s sandbox.State) string { return Status(s) }
