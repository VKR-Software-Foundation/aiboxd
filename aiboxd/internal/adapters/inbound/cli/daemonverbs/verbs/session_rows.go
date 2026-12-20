package verbs

import (
	"fmt"
	"strconv"
	"strings"

	wireclient "aiboxd/internal/adapters/outbound/client"
)

// This file renders a SESSION's snapshot fields the one way every verb shows them:
// the multi-line block `get` prints and the one-line suffix `stop`/`start` append.
//
// It is separate from the verbs because two different wire types carry the same
// four fields, and one spelling of them is what stops the two renderings from
// drifting.

// fixed order, with a row only for a field the wire carried.
//
// The millisecond timestamps are printed as milliseconds, like every other time
// on this wire (CREATED, UPDATED): a formatted date would be a second rendering
// of a value whose whole audience is a script comparing it to the daemon's.
func sessionSnapshotPairs(s wireclient.SandboxSession) [][2]string {
	return snapshotFieldPairs(s.StopReason, s.StoppedAt, s.SourceSnapshotID, s.SnapshottedAt)
}

// snapshotFieldPairs is the one spelling of those four rows: `get` renders them
// from two different wire types (a session, and the session half of a sandbox
// read), so the labels live here once.
func snapshotFieldPairs(stopReason string, stoppedAt *int64, sourceSnapshotID string, snapshottedAt *int64) [][2]string {
	var pairs [][2]string
	if stopReason != "" {
		pairs = append(pairs, [2]string{"STOP REASON", stopReason})
	}
	if stoppedAt != nil {
		pairs = append(pairs, [2]string{"STOPPED", strconv.FormatInt(*stoppedAt, 10)})
	}
	if sourceSnapshotID != "" {
		pairs = append(pairs, [2]string{"SOURCE SNAPSHOT", sourceSnapshotID})
	}
	if snapshottedAt != nil {
		pairs = append(pairs, [2]string{"SNAPSHOTTED", strconv.FormatInt(*snapshottedAt, 10)})
	}
	return pairs
}

// sessionSnapshotSuffix is the same fields as one line's worth of key=value
// pairs, for the one-line confirmations (stop, start) where a block would bury
// the sentence. Empty for a session that carries none.
func sessionSnapshotSuffix(s wireclient.Session) string {
	var b strings.Builder
	if s.StopReason != "" {
		fmt.Fprintf(&b, " stop-reason=%s", s.StopReason)
	}
	if s.StoppedAt != nil {
		fmt.Fprintf(&b, " stopped-at=%d", *s.StoppedAt)
	}
	if s.SnapshottedAt != nil {
		fmt.Fprintf(&b, " snapshotted-at=%d", *s.SnapshottedAt)
	}
	if s.SourceSnapshotID != "" {
		fmt.Fprintf(&b, " source-snapshot=%s", s.SourceSnapshotID)
	}
	return b.String()
}
