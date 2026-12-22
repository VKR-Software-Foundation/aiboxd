package guestfs

// The facade: every name the slice exports, aliased or forwarded from the layer
// that owns it. There is NO logic here — an alias is a compile-time renaming and a
// forward is a one-line call — so the layers stay the only place a rule lives and
// a caller outside the slice never has to know which layer a name moved to.
//
// aliases go one way: a caller importing aiboxd/internal/domain/guestfs gets the
// SAME type the layers use (model.Command, ports.Exec, store.StagingNames,
// usecase.Service, …), not a copy.

import (
	"io"

	"aiboxd/internal/domain/guestfs/model"
	"aiboxd/internal/domain/guestfs/ports"
	"aiboxd/internal/domain/guestfs/store"
	"aiboxd/internal/domain/guestfs/usecase"
)

// --- model: the value types and limits ---

type (
	// Command is one process to run in the guest.
	Command = model.Command
	// GuestFile is one file or directory to CREATE in the guest.
	GuestFile = model.GuestFile
	// ExecResult is the outcome of one in-guest process.
	ExecResult = model.ExecResult
)

const (
	// MaxBody is a sanity cap on the compressed body.
	MaxBody = model.MaxBody
	// MaxTotal is the most decompressed tar bytes one request may produce.
	MaxTotal = model.MaxTotal
	// MaxEntry is the most contiguous data one tar entry may carry.
	MaxEntry = model.MaxEntry
	// TmpDir is the guest directory a file's bytes are staged in.
	TmpDir = model.TmpDir
	// PayloadMax is the most content one exec may carry.
	PayloadMax = model.PayloadMax
)

// --- ports: the per-request exec seam and wiring bundle ---

type (
	// Exec runs one command in the session's guest.
	Exec = ports.Exec
	// ExecFunc runs one command in the session's guest.
	ExecFunc = ports.ExecFunc
	// StagingNameSource mints a fresh staging path for one entry.
	StagingNameSource = ports.StagingNameSource
	// Deps is everything the slice needs, injected once at wiring time.
	Deps = ports.Deps
)

// --- store: the atomic staging-name sequence ---

type (
	// StagingNames makes every staging name unique to the call that requested it.
	StagingNames = store.StagingNames
)

// NewStagingNames returns a fresh staging-name sequence.
func NewStagingNames() *StagingNames { return store.NewStagingNames() }

// --- usecase: the guest filesystem verbs ---

type (
	// Service owns the guest filesystem verbs.
	Service = usecase.Service
)

// NewService wires the service against deps.
func NewService(deps Deps) *Service { return usecase.NewService(deps) }

// --- model: pure helpers ---

// ResolveUnderBase joins name onto base and refuses the result if it leaves base.
func ResolveUnderBase(base, name string) (string, error) {
	return model.ResolveUnderBase(base, name)
}

// ResolveGuestPath resolves {path, cwd} to one absolute guest path.
func ResolveGuestPath(p, cwd string) (string, error) {
	return model.ResolveGuestPath(p, cwd)
}

// EscapesRoot reports whether a "/"-separated path walks above the root.
func EscapesRoot(p string) bool { return model.EscapesRoot(p) }

// MkdirCommands returns the command that creates dir.
func MkdirCommands(dir string) []Command { return model.MkdirCommands(dir) }

// ReadTarGz decodes the archive and resolves every entry under base.
func ReadTarGz(r io.Reader, base string) ([]GuestFile, error) {
	return model.ReadTarGz(r, base)
}

// ChunkCount is how many chunks of PayloadMax a file of size bytes needs.
func ChunkCount(size int) int { return model.ChunkCount(size) }

// ShScript wraps one statement in the `sh -c … --` argv the agent runs.
func ShScript(script string) Command { return model.ShScript(script) }

// ShellQuote renders s as one single-quoted shell word.
func ShellQuote(s string) string { return model.ShellQuote(s) }

// --- package-level wrappers over a default staging store ---

var defaultService = usecase.NewService(ports.Deps{Staging: store.NewStagingNames()})

// ReadFile returns the bytes of one guest file.
func ReadFile(exec ExecFunc, file string) ([]byte, error) {
	return defaultService.ReadFile(exec, file)
}

// Mkdir creates dir in the guest and reports the guest's refusal.
func Mkdir(exec ExecFunc, dir string) error { return defaultService.Mkdir(exec, dir) }

// FileWriteCommands builds the execs that install f inside the container.
func FileWriteCommands(f GuestFile) ([]Command, string, error) {
	return defaultService.FileWriteCommands(f)
}

// ChunkTmp is the staging path for one entry.
func ChunkTmp(entry string) string { return defaultService.ChunkTmp(entry) }
