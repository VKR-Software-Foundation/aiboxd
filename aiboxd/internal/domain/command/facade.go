package command

// The facade: every name the slice exports, aliased or forwarded from the layer
// that owns it. There is NO logic here — an alias is a compile-time renaming and a
// forward is a one-line call — so the layers stay the only place a rule lives and
// a caller outside the slice never has to know which layer a name moved to.
//
// aliases go one way: a caller importing aiboxd/internal/domain/command gets the SAME
// type the layers use (ports.Deps, store.CommandRecord, usecase.ExecProcess, …),
// not a copy, which is what keeps a *command.CommandRecord assignable to a
// *store.CommandRecord and back.

import (
	"aiboxd/internal/domain/command/ports"
	"aiboxd/internal/domain/command/store"
	"aiboxd/internal/domain/command/usecase"
	"aiboxd/internal/domain/sandbox"
)

// --- ports: the value types, driven interfaces and wiring bundle ---

type (
	// Command is one process to run in the guest.
	Command = ports.Command
	// ExecResult is the outcome of one in-guest process.
	ExecResult = ports.ExecResult
	// ExecAgent is the in-guest control channel's COMMAND half.
	ExecAgent = ports.ExecAgent
	// GuestAgent is the in-guest control channel, BOTH halves.
	GuestAgent = ports.GuestAgent
	// StdinWriter feeds bytes to a running guest process, and closes its stdin.
	StdinWriter = ports.StdinWriter
	// ProcessSignaller sends an EXPLICIT kill signal to a running guest process.
	ProcessSignaller = ports.ProcessSignaller
	// KillTarget is the record half the kill verb reads.
	KillTarget = ports.KillTarget
	// ExecStreamer starts a command whose output is delivered incrementally.
	ExecStreamer = ports.ExecStreamer
	// ExecStream is one running command's output and exit code.
	ExecStream = ports.ExecStream
	// Deps is everything the command verbs need, injected once at wiring time.
	Deps = ports.Deps
)

// --- store: the in-process record, registry and stdin ledger ---

type (
	// Failure is why a command has a terminal outcome that is not an exit code.
	Failure = store.Failure
	// LogLine is one replayable output record: the stream name and its data.
	LogLine = store.LogLine
	// Meta is the immutable metadata a command is recorded with.
	Meta = store.Meta
	// CommandRecord is one retained command: its replay, its exit code and its
	// terminal failure.
	CommandRecord = store.CommandRecord
	// CommandRegistry is the in-memory, concurrency-safe store of the commands
	// this server has started, per sandbox.
	CommandRegistry = store.CommandRegistry
	// StdinPlan is the exported form of what one stdin request should do to the
	// guest.
	StdinPlan = store.StdinPlan
)

const (
	// RegistryCap is the number of commands retained PER SANDBOX.
	RegistryCap = store.RegistryCap
	// LogCapBytes is the replayable output retained PER COMMAND.
	LogCapBytes = store.LogCapBytes
)

var (
	// ErrBadStdinOffset refuses an offset that cannot name a position.
	ErrBadStdinOffset = store.ErrBadStdinOffset
	// ErrStdinUnavailable refuses a write to a pipe that is closed or poisoned.
	ErrStdinUnavailable = store.ErrStdinUnavailable
)

// NewCommandRegistry returns an empty registry.
func NewCommandRegistry() *CommandRegistry { return store.NewCommandRegistry() }

// --- usecase: the command verbs ---

type (
	// ExecProcess runs one command inside an already-ready sandbox.
	ExecProcess = usecase.ExecProcess
	// RunCommand starts one command in an already-ready sandbox and returns its
	// live output stream.
	RunCommand = usecase.RunCommand
	// KillCommand sends an explicit signal to one already-started command.
	KillCommand = usecase.KillCommand
)

// NewExecProcess wires the use case against deps and repo.
func NewExecProcess(deps Deps, repo sandbox.SandboxRepository) *ExecProcess {
	return usecase.NewExecProcess(deps, repo)
}

// NewRunCommand wires the use case against deps and repo.
func NewRunCommand(deps Deps, repo sandbox.SandboxRepository) *RunCommand {
	return usecase.NewRunCommand(deps, repo)
}

// NewKillCommand wires the kill use case against deps and repo.
func NewKillCommand(deps Deps, repo sandbox.SandboxRepository) *KillCommand {
	return usecase.NewKillCommand(deps, repo)
}
