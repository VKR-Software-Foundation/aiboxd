// Package handlers owns what the daemon's routes do: decode the request, apply
// the wire rules, call the use case, render the body.
//
// # What it is NOT
//
// It does not own the route table, the dispatcher, the shared-token gate or the
// composition seam. Those stay in the root daemon package, which builds
// http.Handler values from this package's constructors and puts them in the
// table. The direction is one-way: handlers imports httpx, dto and views, and
// nothing in this package imports aiboxd/internal/adapters/inbound/daemon.
//
// # Why a Deps struct
//
// Every route needs a subset of the same wiring — the create/get/list use cases,
// the command registry, the view store, the image map, the fs channel. They are
// handed over as one value, once, so a constructor states what it reads rather
// than taking a widening parameter list, and the root's Server stays the only
// place that owns the wiring's lifetime.
package handlers

import (
	"context"
	"sync"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/guestfs"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"

	"aiboxd/internal/adapters/inbound/daemon/views"
)

// Deps is everything the routes read. Most fields are set once by the
// composition root (or by the dispatcher's constructor); the ones that can be
// installed after construction are marked, because a route that needs one
// answers a typed 501 until it is.
type Deps struct {
	// Create is the lifecycle use case behind POST /v3/sandboxes. Required.
	Create *sandbox.CreateSandbox
	// Repo is the catalogue create writes into and get/list read. Required.
	Repo *sandbox.Repo
	// Images is the managed-image table. Required and non-empty.
	Images views.ImageMapSource
	// Views is the wire-side record store. Required.
	Views *views.Store

	// Run starts a command; installed by SetCommandRunner.
	Run *command.RunCommand
	// Commands retains what a command produced, for the two recovery routes.
	Commands *command.CommandRegistry
	// CommandIDs mints command ids for this server.
	CommandIDs *CommandIDs
	// Records is the wire metadata each command record was created from.
	Records *RecordView

	// Stop is the teardown use case; installed after construction.
	Stop *sandbox.StopSandbox
	// Resume is the use case behind GET ?resume=true; installed after
	// construction.
	Resume *sandbox.ResumeSandbox
	// Snapshots is the explicit-snapshot service; installed after construction.
	Snapshots *snapshot.SnapshotService

	// Fs is the guest control channel the fs routes issue their commands on.
	Fs command.ExecAgent
	// FsService is the guestfs use case behind the fs routes; installed by
	// SetFileSystem together with Fs and Machines.
	FsService *guestfs.Service
	// Machines resolves a sandbox's ref to the runtime handle that owns it. It
	// is held directly rather than reached through a use case: an fs route
	// addresses a machine.
	Machines *sandbox.Machines
	// Stdin is the guest channel the stdin route writes through. Nil until
	// SetStdinWriter, and the routes answer a typed 501 until then.
	Stdin command.StdinWriter

	// GIDPolicy is the operator's -gid-policy, read by every create.
	GIDPolicy kernel.UserGroupPolicy
	// DNS is the resolved guest resolver list, read by every create; the use
	// case refuses an empty one rather than defaulting.
	DNS []string
	// Token is the shared bearer token every request must present.
	Token string

	// detached tracks background stream work owned by the command routes:
	// detached commands and the drains of streams whose client is gone. Drain
	// waits on it so daemon shutdown can wait for Finish/Close to be recorded.
	detached sync.WaitGroup
}

// SetFileSystem wires the guest control channel the fs/write, fs/read and
// fs/mkdir routes run their commands on, plus the machine registry that resolves
// a sandbox's ref to it and the guestfs service those routes call.
//
// A nil agent is refused: the alternative is a 500 on every request, which is a
// wiring bug reported as a client error. Before this is called all three routes
// answer 501, not 500.
func (d *Deps) SetFileSystem(agent command.ExecAgent, machines *sandbox.Machines) {
	if agent == nil {
		panic("daemon/handlers: SetFileSystem needs an agent")
	}
	if machines == nil {
		panic("daemon/handlers: SetFileSystem needs the machine registry")
	}
	d.Fs = agent
	d.Machines = machines
	d.FsService = guestfs.NewService(guestfs.Deps{Staging: guestfs.NewStagingNames()})
}

// Drain waits for all tracked detached stream work to finish, or returns
// ctx.Err() if ctx is done first. It is bounded by the caller's context: a
// wedged guest stream cannot hang shutdown past that deadline.
func (d *Deps) Drain(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		d.detached.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
