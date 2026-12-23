package command

import (
	"sync"

	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// Deps is the command feature's slice of the root wiring. The root supplies it
// through a getter read on every request, so a setter installed after
// construction is observed by the next request.
type Deps struct {
	Run        *cmdp.RunCommand
	Commands   *cmdp.CommandRegistry
	CommandIDs *CommandIDs
	Records    *RecordView
	Repo       *sandbox.Repo
	Machines   *sandbox.Machines
	Stdin      cmdp.StdinWriter
	Kill       *cmdp.KillCommand
	// Detached is the root's shared WaitGroup: detached commands and stream
	// drains are tracked here so Drain waits for them at shutdown.
	Detached *sync.WaitGroup
}
