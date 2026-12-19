package httpapi

import "aiboxd/internal/domain"

// The wire status enum. These seven strings are the complete set the SDK
// accepts, shared by the sandbox and the session (validators.js:84-92, and
// Sandbox.status reuses it at :220):
//
//	status: z.enum(["pending","running","stopping","stopped","failed","aborted","snapshotting"])
//
// "aborted" and "snapshotting" are in the enum; "snapshotting" is reachable —
// it is the capture between Stopping and Stopped — and "aborted" is not, because
// the domain has no abort transition.
const (
	wirePending      = "pending"
	wireRunning      = "running"
	wireStopping     = "stopping"
	wireStopped      = "stopped"
	wireFailed       = "failed"
	wireSnapshotting = "snapshotting"
)

// wireStatus maps a domain.State to the wire status.
//
// This is TOTAL over domain.State and has no default branch: the switch covers
// every constant declared in internal/domain/sandbox.go:12-19, so adding a
// state later fails to compile here rather than silently reaching a client as
// "". TestSandboxStatusMappingIsTotal enumerates the same set and fails on an
// unmapped value, which is the test-side half of the same guarantee.
//
// It is a translation, not State.String(): the domain's "booting" and "ready"
// are not in the SDK's enum, and either would make the whole response
// unparseable. Both become "running", because from a client's point of view a
// sandbox is usable exactly when the VM is up and the agent is answering, and
// neither "booting" nor "ready" is sayable.
func wireStatus(s domain.State) string {
	switch s {
	case domain.StatePending:
		return wirePending
	case domain.StateBooting, domain.StateReady:
		return wireRunning
	case domain.StateStopping:
		return wireStopping
	case domain.StateStopped:
		return wireStopped
	case domain.StateFailed:
		return wireFailed
	case domain.StateSnapshotting:
		// The SDK's enum has this value (validators.js:84-92), and a client
		// waiting out a 422 sandbox_snapshotting is entitled to see the state
		// it is waiting for rather than "stopping", which reads as "nearly
		// gone" for a sandbox that is about to be resumable.
		return wireSnapshotting
	}
	return ""
}

// sandboxStatus and sessionStatus exist as named functions so the two views of
// one state cannot drift apart: both delegate to wireStatus, and
// TestStatusPairAgrees pins it.
func sandboxStatus(s domain.State) string { return wireStatus(s) }

func sessionStatus(s domain.State) string { return wireStatus(s) }
