package snapshot

import (
	"aiboxd/internal/adapters/inbound/daemon/views"
	domainsnapshot "aiboxd/internal/domain/snapshot"
)

// Deps is the snapshot feature's slice of the root wiring. The root supplies it
// through a getter read on every request, so a setter installed after
// construction is observed by the next request.
type Deps struct {
	Snapshots *domainsnapshot.SnapshotService
	Views     *views.Store
}
