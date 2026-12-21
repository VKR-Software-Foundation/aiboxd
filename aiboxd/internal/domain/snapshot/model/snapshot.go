package model

import (
	"time"

	"aiboxd/internal/domain/sandbox"
)

// SnapshotStatus is the wire lifecycle of an explicit snapshot. The two values
// are the SDK's own enum that this backend can produce: a snapshot is created, or
// deleted. There is no "creating" state a client can observe, because the record
// enters the registry only once the disk is complete — and no "failed" one,
// because a capture that failed never becomes a record at all (the sandbox is the
// Failed thing, not the snapshot).
type SnapshotStatus string

const (
	SnapshotStatusCreated SnapshotStatus = "created"
	SnapshotStatusDeleted SnapshotStatus = "deleted"
)

// Snapshot is one explicit snapshot: a sandbox's preserved disk copied out under
// its own id, restorable any number of times, deleted on request.
//
// It is a RECORD, not an aggregate: nothing here can transition, and the only
// mutation is MarkDeleted. That is deliberate — a snapshot is immutable data, and
// giving it a state machine would suggest operations the API does not have.
type Snapshot struct {
	ID string
	// SourceSessionID is the WIRE session id the snapshot was taken from, and
	// SourceSandboxID the sandbox underneath it. Both are kept because the SDK
	// reports the session and an operator debugs with the name.
	SourceSessionID string
	SourceSandboxID string
	// Region is the region the snapshot is reported in. It is a RECORDED value,
	// not a decision: this backend runs one deployment, so the row is whatever
	// the request carried.
	Region string
	// Image is the image reference the source sandbox booted, so a sandbox
	// created from this snapshot materialises the same image for its image
	// config and boot paths.
	Image string
	// SizeBytes is the captured rootfs's size, read from the store.
	SizeBytes int64
	CreatedAt time.Time
	UpdatedAt time.Time
	// ExpiresAt is the retention deadline, zero when the request set none. Once
	// it passes, the registry hides the snapshot from client-facing readers
	// (Get, List, Live) as if it were deleted; the record remains readable by
	// GetIncludingDeleted for cleanup.
	ExpiresAt time.Time
	// CreationMethod is how the snapshot came to be. This backend has exactly
	// one path ("snapshot"), and the field is carried because the SDK's schema
	// has it.
	CreationMethod string
	// ParentID is the snapshot a fork was taken from; empty when none.
	ParentID string
	Status   SnapshotStatus
}

// SnapshotMetadata is the manifest the service writes beside a snapshot's disk
// (meta.json). The SnapshotStore treats it as opaque bytes: the schema is this
// package's, and a store that decoded it would be a second reader of a document
// it does not own.
type SnapshotMetadata struct {
	ID              string         `json:"id"`
	SourceSessionID string         `json:"sourceSessionId"`
	SourceSandboxID string         `json:"sourceSandboxId"`
	Region          string         `json:"region,omitempty"`
	Image           string         `json:"image"`
	SizeBytes       int64          `json:"sizeBytes"`
	CreatedAt       time.Time      `json:"createdAt"`
	ExpiresAt       *time.Time     `json:"expiresAt,omitempty"`
	CreationMethod  string         `json:"creationMethod,omitempty"`
	ParentID        string         `json:"parentId,omitempty"`
	Status          SnapshotStatus `json:"status"`
}

// SnapshotCommand is a request to snapshot one running session.
type SnapshotCommand struct {
	// SessionID is the WIRE session id ("sess_<sandbox>[_<epoch>]"), because
	// the route is session-scoped. A stale epoch is ErrSandboxStopped, the
	// resume signal, not a snapshot of the boot that replaced it.
	SessionID string
	// Expiration is the retention in MILLISECONDS, zero when the request set
	// none. It becomes Snapshot.ExpiresAt, which hides the snapshot once passed.
	Expiration int64
	// Region is recorded on the snapshot. It is not a placement decision: this
	// backend runs one deployment.
	Region string
}

// SnapshotResult is what a snapshot session produced: the sandbox it stopped and
// the snapshot it captured.
type SnapshotResult struct {
	Sandbox  *sandbox.Sandbox
	Snapshot Snapshot
}
