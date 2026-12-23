package sandbox

import (
	"aiboxd/internal/adapters/inbound/daemon/views"
	domainsandbox "aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"
)

// Deps is the sandbox lifecycle feature's slice of the root wiring. The root
// supplies it through a getter read on every request, so a setter installed
// after construction is observed by the next request.
type Deps struct {
	Create    *domainsandbox.CreateSandbox
	Repo      *domainsandbox.Repo
	Images    views.ImageMapSource
	Views     *views.Store
	Stop      *domainsandbox.StopSandbox
	Delete    *domainsandbox.DeleteSandbox
	Resume    *domainsandbox.ResumeSandbox
	Fork      *domainsandbox.ForkSandbox
	GIDPolicy kernel.UserGroupPolicy
	DNS       []string
	// Sessions is the ended-session history the session list renders beside the
	// current sessions.
	Sessions *session.Catalogue
	// Snapshots is the explicit-snapshot service, used by the delete route's
	// deleteOrphanSnapshots=true cleanup after the sandbox lock is released.
	Snapshots *snapshot.SnapshotService
	// Token is the daemon's shared bearer token, handed back by the
	// interactive route as the credential for its WebSocket endpoint.
	Token string
}
