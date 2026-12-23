package sandbox

// The facade: every name the slice exports, aliased or forwarded from the layer
// that owns it. There is NO logic here — an alias is a compile-time renaming and a
// forward is a one-line call — so the layers stay the only place a rule lives and
// a caller outside the slice never has to know which layer a name moved to.
//
// aliases go one way: a caller importing aiboxd/internal/domain/sandbox gets the SAME
// type the layers use (model.Sandbox, ports.Runtime, …), not a copy, which is what
// keeps a *sandbox.Sandbox assignable to a *model.Sandbox and back.

import (
	"context"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/domain/sandbox/store"
	"aiboxd/internal/domain/sandbox/usecase"
	"aiboxd/internal/shared/image"
)

// --- model: the aggregate and its value objects ---

type (
	// Sandbox is the aggregate root.
	Sandbox = model.Sandbox
	// SandboxRecord is the persistent projection of a Sandbox.
	SandboxRecord = model.SandboxRecord
	// Record is the short alias for SandboxRecord.
	Record = model.SandboxRecord
	// State is the lifecycle of a sandbox.
	State = model.State
	// TransitionError is returned for an illegal move.
	TransitionError = model.TransitionError
	// Attachment is the network side of a sandbox.
	Attachment = model.Attachment
	// AttachmentSpec is the construction input for an Attachment.
	AttachmentSpec = model.AttachmentSpec
	// MachineRef is the host-side identity of a booted microVM.
	MachineRef = model.MachineRef
	// MemoryMiB is guest memory in mebibytes.
	MemoryMiB = model.MemoryMiB
	// VCPUs is a guest vCPU count.
	VCPUs = model.VCPUs
	// Resources is the validated guest resource envelope.
	Resources = model.Resources
	// MaxSandboxes is the operator's admission limit.
	MaxSandboxes = model.MaxSandboxes
)

const (
	StatePending      = model.StatePending
	StateBooting      = model.StateBooting
	StateReady        = model.StateReady
	StateStopping     = model.StateStopping
	StateStopped      = model.StateStopped
	StateFailed       = model.StateFailed
	StateSnapshotting = model.StateSnapshotting

	MinMemoryMiB       = model.MinMemoryMiB
	SandboxIDCharset   = model.SandboxIDCharset
	MaxSandboxIDLen    = model.MaxSandboxIDLen
	StopReasonSnapshot = model.StopReasonSnapshot
)

var (
	ErrInvalidID         = model.ErrInvalidID
	ErrInvalidState      = model.ErrInvalidState
	ErrInvalidTransition = model.ErrInvalidTransition
	ErrNotReady          = model.ErrNotReady
	ErrInvalidMemory     = model.ErrInvalidMemory
	ErrInvalidVCPUs      = model.ErrInvalidVCPUs
	ErrInvalidResources  = model.ErrInvalidResources
	ErrInvalidAttachment = model.ErrInvalidAttachment
	ErrSandboxNotFound   = model.ErrSandboxNotFound
	ErrMachineNotFound   = model.ErrMachineNotFound
	ErrInvalidCapacity   = model.ErrInvalidCapacity
	ErrInvalidExpiration = model.ErrInvalidExpiration
	ErrInvalidPort       = model.ErrInvalidPort
	ErrInvalidEnv        = model.ErrInvalidEnv
)

// NewSandbox constructs the aggregate.
func NewSandbox(id string, ref image.ImageRef, memory MemoryMiB, vcpus VCPUs) (*Sandbox, error) {
	return model.NewSandbox(id, ref, memory, vcpus)
}

// NewSandboxFromRecord validates rec and restores the aggregate directly.
func NewSandboxFromRecord(rec SandboxRecord) (*Sandbox, error) {
	return model.NewSandboxFromRecord(rec)
}

// ParseState is the inverse of State.String for the declared states.
func ParseState(text string) (State, error) { return model.ParseState(text) }

// NewAttachment validates spec and returns the value object it describes.
func NewAttachment(spec AttachmentSpec) (Attachment, error) { return model.NewAttachment(spec) }

// NewMemoryMiB validates mib and returns the guest memory.
func NewMemoryMiB(mib int) (MemoryMiB, error) { return model.NewMemoryMiB(mib) }

// NewVCPUs validates n and returns the vCPU count.
func NewVCPUs(n int) (VCPUs, error) { return model.NewVCPUs(n) }

// NewResources validates a memory/vcpu pair and returns the resource envelope.
func NewResources(memoryMiB, vcpus int) (Resources, error) {
	return model.NewResources(memoryMiB, vcpus)
}

// NewMaxSandboxes validates n and returns the admission limit.
func NewMaxSandboxes(n int) (MaxSandboxes, error) { return model.NewMaxSandboxes(n) }

// CanTransition reports whether from → to is a legal move.
func CanTransition(from, to State) bool { return model.CanTransition(from, to) }

// ValidateSandboxID validates a sandbox id for callers outside the slice.
func ValidateSandboxID(id string) error { return model.ValidateSandboxID(id) }

// ValidatePorts validates a port declaration for callers outside the slice.
func ValidatePorts(ports []int) error { return model.ValidatePorts(ports) }

// ValidateEnv validates an env map's KEYS for callers outside the slice.
func ValidateEnv(env map[string]string) error { return model.ValidateEnv(env) }

// MergeEnv overlays overrides on base and returns sorted KEY=VALUE entries.
func MergeEnv(base map[string]string, overrides []string) []string {
	return model.MergeEnv(base, overrides)
}

// SessionID renders the wire session id for a sandbox's epoch.
func SessionID(sandboxID string, epoch int) string { return model.SessionID(sandboxID, epoch) }

// ParseSessionID is the strict inverse of SessionID.
func ParseSessionID(sessionID string) (sandboxID string, epoch int, ok bool) {
	return model.ParseSessionID(sessionID)
}

// --- ports: the driven interfaces and the wiring bundle ---

type (
	// Deps is everything the sandbox lifecycle use cases need.
	Deps = ports.Deps
	// Runtime boots and stops microVMs.
	Runtime = ports.Runtime
	// Machine is the handle to one booted VM.
	Machine = ports.Machine
	// Diagnoser is the optional diagnostics capability of a Runtime.
	Diagnoser = ports.Diagnoser
	// BootSpec is everything the runtime needs to start one microVM.
	BootSpec = ports.BootSpec
	// Network creates and destroys VM network plumbing.
	Network = ports.Network
	// Artifact is one materialised image artifact.
	Artifact = ports.Artifact
	// ArtifactStore turns an image reference into bootable host paths.
	ArtifactStore = ports.ArtifactStore
	// GuestSpec is what the guest is told about the sandbox it belongs to.
	GuestSpec = ports.GuestSpec
	// GuestAgent is the in-guest lifecycle control channel.
	GuestAgent = ports.GuestAgent
	// IDGenerator mints identifiers for sandboxes.
	IDGenerator = ports.IDGenerator
	// SnapshotSource is the create-from-snapshot seam.
	SnapshotSource = ports.SnapshotSource
	// SnapshotAttestation is what a successful boot records about its source.
	SnapshotAttestation = ports.SnapshotAttestation
	// SnapshotRef is the narrow view of a source snapshot.
	SnapshotRef = ports.SnapshotRef
	// SandboxCounter reports how many sandboxes are live right now.
	SandboxCounter = ports.SandboxCounter
	// SandboxRepository is the counter PLUS the catalogue.
	SandboxRepository = ports.SandboxRepository
	// MachineRegistry maps a recorded ref back to its runtime handle.
	MachineRegistry = ports.MachineRegistry
	// LockTable serializes operations on one sandbox.
	LockTable = ports.LockTable
	// UserIDs is the identity a sandbox's container was created as.
	UserIDs = ports.UserIDs
)

var ErrMisconfigured = ports.ErrMisconfigured

// SnapshotLockKey names the lock-table key a snapshot id is serialized under. It
// forwards to ports, which forwards to the kernel — the one owner both slices
// share.
func SnapshotLockKey(snapshotID string) string { return ports.SnapshotLockKey(snapshotID) }

// NewDeps returns a Deps with nothing wired, which Validate rejects. It exists so a
// caller can fill the bundle field by field without naming the type twice.
func NewDeps(deps Deps) Deps { return deps }

// --- store: the in-process adapters ---

type (
	// Repo is the in-process sandbox catalogue.
	Repo = store.Repo
	// Machines maps a MachineRef back to the runtime handle that owns it.
	Machines = store.Machines
	// Locks serializes the operations that must not interleave on one sandbox.
	Locks = store.Locks
)

// NewRepo returns an empty repository.
func NewRepo() *Repo { return store.NewRepo() }

// NewMachines returns an empty machine registry.
func NewMachines() *Machines { return store.NewMachines() }

// NewLocks returns an empty lock table.
func NewLocks() *Locks { return store.NewLocks() }

// --- usecase: the lifecycle verbs ---

type (
	// CreateSandbox turns an image into a Ready sandbox.
	CreateSandbox = usecase.CreateSandbox
	// CreateCommand is a request to start one sandbox.
	CreateCommand = usecase.CreateCommand
	// StopSandbox tears a sandbox down.
	StopSandbox = usecase.StopSandbox
	// DeleteSandbox removes a sandbox, its disk and its record.
	DeleteSandbox = usecase.DeleteSandbox
	// ResumeSandbox boots a stopped sandbox from its preserved writable rootfs.
	ResumeSandbox = usecase.ResumeSandbox
	// ResumeCommand is a request to bring one stopped sandbox back.
	ResumeCommand = usecase.ResumeCommand
	// ResumeResult is what a resume produced.
	ResumeResult = usecase.ResumeResult
	// ForkSandbox creates a new sandbox from an existing one's disk and config.
	ForkSandbox = usecase.ForkSandbox
	// ForkCommand is a request to create a sandbox from another.
	ForkCommand = usecase.ForkCommand
)

const SyncTimeout = usecase.SyncTimeout

var (
	ErrSandboxStopped      = usecase.ErrSandboxStopped
	ErrSandboxStopping     = usecase.ErrSandboxStopping
	ErrSandboxFailed       = usecase.ErrSandboxFailed
	ErrSandboxSnapshotting = usecase.ErrSandboxSnapshotting
	ErrSandboxNotResumable = usecase.ErrSandboxNotResumable
	ErrCompensated         = usecase.ErrCompensated
	ErrNoResolver          = usecase.ErrNoResolver
	ErrAtCapacity          = usecase.ErrAtCapacity
	ErrSandboxExists       = usecase.ErrSandboxExists
	ErrImageAndSource      = usecase.ErrImageAndSource
	ErrProcessSurvived     = usecase.ErrProcessSurvived
	ErrSnapshotNotFound    = usecase.ErrSnapshotNotFound
)

// NewCreateSandbox wires the create use case against deps.
func NewCreateSandbox(deps Deps) *CreateSandbox { return usecase.NewCreateSandbox(deps) }

// NewStopSandbox wires the stop use case against deps and repo.
func NewStopSandbox(deps Deps, repo *Repo) *StopSandbox { return usecase.NewStopSandbox(deps, repo) }

// NewDeleteSandbox wires the delete use case against deps and repo.
func NewDeleteSandbox(deps Deps, repo *Repo) *DeleteSandbox {
	return usecase.NewDeleteSandbox(deps, repo)
}

// NewResumeSandbox wires the resume use case against deps and repo.
func NewResumeSandbox(deps Deps, repo *Repo) *ResumeSandbox {
	return usecase.NewResumeSandbox(deps, repo)
}

// NewForkSandbox wires the fork use case against deps and repo.
func NewForkSandbox(deps Deps, repo *Repo) *ForkSandbox {
	return usecase.NewForkSandbox(deps, repo)
}

// Assess returns the state-typed refusal for a sandbox that cannot serve a verb
// needing a live guest right now, or nil when it is Ready.
func Assess(sb *Sandbox) error { return usecase.Assess(sb) }

// AssessRecord is Assess over a Record the caller already read under the
// aggregate's lock, so the decision and the read cannot tear.
func AssessRecord(rec Record) error { return usecase.AssessRecord(rec) }

// SettleFailed marks a sandbox Failed and joins every reason.
func SettleFailed(sb *Sandbox, errs []error) (*Sandbox, error) { return usecase.SettleFailed(sb, errs) }

// Teardown returns a context for work that must finish even when the request that
// started it has gone away.
func Teardown(ctx context.Context) (context.Context, context.CancelFunc) {
	return usecase.Teardown(ctx)
}
