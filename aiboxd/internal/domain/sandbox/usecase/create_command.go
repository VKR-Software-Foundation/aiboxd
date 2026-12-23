package usecase

import (
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// CreateCommand is a request to start one sandbox.
//
// MemoryMiB and VCPUs of 0 mean "use the default" (the measured memory floor
// and 1 vCPU respectively); negative values are rejected. Any other value is
// validated as given.
type CreateCommand struct {
	// ID is optional; when empty one is minted by the IDGenerator. A supplied id
	// that is already held is refused with ErrSandboxExists, and either way the
	// id is LOCKED for the whole create, so a stop or resume of the same id
	// serializes behind it.
	ID        string
	Image     string
	MemoryMiB int
	VCPUs     int
	// SourceSnapshotID creates the sandbox FROM a captured disk instead of an
	// image. The snapshot is resolved and restored by the caller's
	// SnapshotSource, and the guest is re-provisioned with GuestAgent.Resume.
	//
	// It is MUTUALLY EXCLUSIVE with Image (ErrImageAndSource): one names what the
	// disk is built from, the other what it already is.
	SourceSnapshotID string
	// GIDPolicy decides the gid for an image whose User names only a uid. It is
	// carried on the command rather than baked into CreateSandbox because the
	// policy is an operator choice made once at startup, and a use case with a
	// policy field would make it part of the constructor's identity.
	//
	// The zero value is kernel.GIDRoot, the documented default
	// (kernel.DefaultUserGroupPolicy), so a caller that does not care gets the
	// same behaviour as before this field existed.
	GIDPolicy kernel.UserGroupPolicy
	// DNS is the resolver list the guest is given, in fallback order. It is an
	// operator decision made once at startup (-dns / AIBOXD_DNS / derived from
	// the host) and it rides the command for the same reason GIDPolicy does: it
	// is not part of a sandbox's identity.
	//
	// There is NO default. An empty list fails the command before anything is
	// booted: a sandbox whose guest has no resolver reaches Ready and then fails
	// every name lookup with "bad address", which is the failure this field
	// exists to make impossible.
	DNS []string
	// Ports is the declared exposed ports.
	Ports []int
	// Env is the create-time environment.
	Env map[string]string
}

// CreateSandbox is the use case that turns an image into a Ready sandbox.
//
// The step order is the proven boot order: materialise the artifact, mint the
// writable, attach the network, boot the VM, provision the sandbox inside it,
// mark Ready. Every completed step is a side effect, so a failure at step N
// compensates steps N-1..1 in reverse order and leaves the aggregate Failed.
type CreateSandbox struct {
	deps ports.Deps
	// source is the snapshot resolver for a command that names one. It is nil
	// for a backend that serves no snapshots, and a command that names a source
	// against one is refused rather than booted from nothing.
	source ports.SnapshotSource
	cap    capacityGuard
}

// NewCreateSandbox wires the use case against deps.
//
// It panics when deps.Validate() fails. An invalid Deps is a programmer error
// at composition-root wiring time, not a runtime condition a caller can act on,
// so it is reported at startup rather than on the first command.
func NewCreateSandbox(deps ports.Deps) *CreateSandbox {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &CreateSandbox{deps: deps}
}

// WithSnapshotSource returns a CreateSandbox that can create from a snapshot.
//
// It is a separate call rather than a constructor argument because a snapshot is
// an OPTIONAL capability of the backend, and the create path is the same either
// way: without a source, a command that names one is refused with
// ErrSnapshotNotFound rather than silently booting from an image.
func (c *CreateSandbox) WithSnapshotSource(src ports.SnapshotSource) *CreateSandbox {
	c.source = src
	return c
}

// checkSourcePair refuses a command that names both an image and a source
// snapshot. It is separate from resolveSourceSnapshot so the PAIR is validated
// before any lock is taken: a request error does not queue behind a delete.
func checkSourcePair(cmd CreateCommand) error {
	if cmd.SourceSnapshotID != "" && cmd.Image != "" {
		return fmt.Errorf("%w: name an image or a source snapshot, not both", ErrImageAndSource)
	}
	return nil
}

// resolveSourceSnapshot returns the snapshot a create names, or the zero
// SnapshotRef when it names none. The image/source PAIR is validated before any
// lock is taken (checkSourcePair); this is the registry read, and its
// ErrSnapshotNotFound is the clean refusal a create that lost the race with a
// delete must produce.
func (c *CreateSandbox) resolveSourceSnapshot(cmd CreateCommand) (ports.SnapshotRef, error) {
	if cmd.SourceSnapshotID == "" {
		return ports.SnapshotRef{}, nil
	}
	if c.source == nil {
		return ports.SnapshotRef{}, fmt.Errorf("%w: %q; this backend serves no snapshots",
			ErrSnapshotNotFound, cmd.SourceSnapshotID)
	}
	return c.source.Resolve(cmd.SourceSnapshotID)
}

// exists reports whether id is already held by the DEPENDENCY-INJECTED catalogue.
//
// It is asked of Deps.Sandboxes, not of a type assertion on the concrete store:
// the duplicate rule belongs to the use case, and a store that cannot answer it
// would silently lose the rule. A store whose Get fails for a reason other than
// "not found" answers false here; the Put that follows is the same store's, so the
// two agree.
func (c *CreateSandbox) exists(id string) bool {
	_, err := c.deps.Sandboxes.Get(id)
	return err == nil
}

// admit reports whether one more sandbox may be created, or ErrAtCapacity naming
// the limit.
//
// The rule itself is MaxSandboxes.Admits; this function only supplies the
// current count and the operator-facing sentence. Keeping the arithmetic in the
// aggregate's package is what lets the N-1/N boundary be tested without a create
// pipeline.
func (c *CreateSandbox) admit() error {
	capacity := c.capacity()
	if !capacity.Configured() {
		return nil
	}
	live := c.deps.Sandboxes.Live()
	if capacity.Admits(live) {
		return nil
	}
	return fmt.Errorf("%w: %d sandbox(es) are live and -max-sandboxes is %d; raise the "+
		"limit or stop a sandbox", ErrAtCapacity, live, int(capacity))
}

// build validates the command and constructs the aggregate. Nothing is
// touched before this succeeds, which is what makes validation failures
// side-effect free.
//
// The resolver requirement is checked HERE, with the other command validation
// and before the aggregate exists. A sandbox whose guest cannot resolve must
// fail at submission — with the fix named — rather than boot, reach Ready and
// fail at the client's first name lookup.
func (c *CreateSandbox) build(cmd CreateCommand, source ports.SnapshotRef) (*model.Sandbox, error) {
	memMiB := cmd.MemoryMiB
	if memMiB == 0 {
		memMiB = model.MinMemoryMiB
	}
	vcpus := cmd.VCPUs
	if vcpus == 0 {
		vcpus = 1
	}

	imageRef := cmd.Image
	if source.ID != "" {
		// The snapshot's image is what this sandbox materialises: its boot
		// paths and image config describe the same ref the source booted.
		imageRef = source.Image
	}

	ref, err := image.ParseImageRef(imageRef)
	if err != nil {
		return nil, err
	}
	mem, err := model.NewMemoryMiB(memMiB)
	if err != nil {
		return nil, err
	}
	cpu, err := model.NewVCPUs(vcpus)
	if err != nil {
		return nil, err
	}
	id := cmd.ID
	if id == "" {
		id = c.deps.IDs.NewID()
	}

	sb, err := model.NewSandbox(id, ref, mem, cpu)
	if err != nil {
		return nil, err
	}
	if err := sb.SetPorts(cmd.Ports); err != nil {
		return nil, err
	}
	if err := sb.SetEnv(cmd.Env); err != nil {
		return nil, err
	}
	return sb, nil
}
