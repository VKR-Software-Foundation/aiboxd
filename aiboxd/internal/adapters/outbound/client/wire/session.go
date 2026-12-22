// Package wire holds the client slice's independent copy of the daemon's wire
// shapes. It imports only the standard library so a wire change shows up as the
// client and the server disagreeing rather than one package agreeing with itself.
package wire

// sessionSnapshot is the optional snapshot half of a session: the fields the
// daemon omits until they apply.
//
// The timestamps are POINTERS because 0 is a legal millisecond value — a plain
// int64 would read "never stopped" and "stopped at the epoch" as the same
// thing.
//
//	StopReason       "snapshot" when the stop preserved the disk, "" otherwise
//	StoppedAt        when the session ended, ms since the epoch
//	SourceSnapshotID the snapshot this session was booted FROM
//	SnapshottedAt    when an explicit snapshot was taken of this session
type sessionSnapshot struct {
	StopReason       string `json:"stopReason,omitempty"`
	StoppedAt        *int64 `json:"stoppedAt,omitempty"`
	SourceSnapshotID string `json:"sourceSnapshotId,omitempty"`
	SnapshottedAt    *int64 `json:"snapshottedAt,omitempty"`
}

// Session is one session as the wire describes it (the daemon's SessionDTO).
type Session struct {
	ID          string `json:"id"`
	Memory      int64  `json:"memory"`
	VCPUs       int    `json:"vcpus"`
	Region      string `json:"region"`
	Timeout     int64  `json:"timeout"`
	Status      string `json:"status"`
	RequestedAt int64  `json:"requestedAt"`
	CreatedAt   int64  `json:"createdAt"`
	Cwd         string `json:"cwd"`
	UpdatedAt   int64  `json:"updatedAt"`

	// The explicit-snapshot fields; see sessionSnapshot.
	sessionSnapshot
}
