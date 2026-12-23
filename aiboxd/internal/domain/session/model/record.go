package model

import (
	"errors"
	"fmt"
)

// ErrInvalidRecord marks a record that fails validation. Every rejection wraps
// it so a caller can test with errors.Is.
var ErrInvalidRecord = errors.New("session: invalid record")

// Status is the SDK's session lifecycle enum (validators.js:84-92).
type Status string

// The wire status values. A catalogue record is StatusStopped; the rest are
// accepted so a persisted manifest written by another epoch of this code still
// validates against the same closed set.
const (
	StatusPending      Status = "pending"
	StatusRunning      Status = "running"
	StatusStopping     Status = "stopping"
	StatusStopped      Status = "stopped"
	StatusFailed       Status = "failed"
	StatusAborted      Status = "aborted"
	StatusSnapshotting Status = "snapshotting"
)

func validStatus(s Status) bool {
	switch s {
	case StatusPending, StatusRunning, StatusStopping, StatusStopped,
		StatusFailed, StatusAborted, StatusSnapshotting:
		return true
	default:
		return false
	}
}

// Record is one ended session, carrying every wire field the list route renders
// and the persistence manifest stores. The fields mirror dto.SessionDTO so a
// restart can serve history without the in-process view store.
type Record struct {
	ID               string `json:"id"`
	SandboxID        string `json:"sandboxId"`
	ProjectID        string `json:"projectId,omitempty"`
	Memory           int64  `json:"memory,omitempty"`
	VCPUs            int    `json:"vcpus,omitempty"`
	Region           string `json:"region,omitempty"`
	Timeout          int64  `json:"timeout,omitempty"`
	Cwd              string `json:"cwd,omitempty"`
	Status           Status `json:"status"`
	RequestedAt      int64  `json:"requestedAt,omitempty"`
	CreatedAt        int64  `json:"createdAt,omitempty"`
	UpdatedAt        int64  `json:"updatedAt,omitempty"`
	StoppedAt        int64  `json:"stoppedAt,omitempty"`
	StopReason       string `json:"stopReason,omitempty"`
	SourceSnapshotID string `json:"sourceSnapshotId,omitempty"`
	SnapshottedAt    int64  `json:"snapshottedAt,omitempty"`
}

// ViewData is the subset of the daemon's per-sandbox view the catalogue copies
// into an ended-session record when the epoch advances.
type ViewData struct {
	Region           string
	Timeout          int64
	Cwd              string
	RequestedAt      int64
	CreatedAt        int64
	UpdatedAt        int64
	ProjectID        string
	SourceSnapshotID string
}

// ValidateRecord refuses a record that cannot describe a session: no id, an
// unknown status, or no sandbox id. It is the single validation both the
// catalogue and the manifest decoder use, so a hand-edited manifest cannot
// smuggle a record the catalogue would reject.
func ValidateRecord(r Record) error {
	if r.ID == "" {
		return fmt.Errorf("%w: record has no id", ErrInvalidRecord)
	}
	if r.SandboxID == "" {
		return fmt.Errorf("%w: record %q has no sandbox id", ErrInvalidRecord, r.ID)
	}
	if !validStatus(r.Status) {
		return fmt.Errorf("%w: record %q has unknown status %q", ErrInvalidRecord, r.ID, r.Status)
	}
	return nil
}
