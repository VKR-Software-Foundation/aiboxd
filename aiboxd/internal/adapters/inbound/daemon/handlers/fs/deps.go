package fs

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/guestfs"
	"aiboxd/internal/domain/sandbox"
)

// Deps is the filesystem feature's slice of the root wiring. The root supplies
// it through a getter read on every request, so a setter installed after
// construction is observed by the next request.
type Deps struct {
	Fs        command.ExecAgent
	FsService *guestfs.Service
	Machines  *sandbox.Machines
	Repo      *sandbox.Repo
}
