package app

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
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
	// image: the snapshot's rootfs is restored as this sandbox's writable and the
	// guest is re-provisioned with Resume.
	//
	// It is MUTUALLY EXCLUSIVE with Image (ErrImageAndSource): one names what the
	// disk is built from, the other what it already is. The image is not lost —
	// the snapshot records the one its sandbox booted, and the created sandbox
	// materialises THAT ref for its image config and boot paths.
	//
	// An id that names no created snapshot is ErrSnapshotNotFound, before any
	// side effect.
	SourceSnapshotID string
	// GIDPolicy decides the gid for an image whose User names only a uid. It is
	// carried on the command rather than baked into CreateSandbox because the
	// policy is an operator choice made once at startup, and a use case with a
	// policy field would make it part of the constructor's identity.
	//
	// The zero value is domain.GIDRoot, the documented default
	// (domain.DefaultUserGroupPolicy), so a caller that does not care gets the
	// same behaviour as before this field existed.
	GIDPolicy domain.UserGroupPolicy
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
}

// CreateSandbox is the use case that turns an image into a Ready sandbox.
//
// The step order is the proven boot order: materialise the artifact, mint the
// writable, attach the network, boot the VM, provision the sandbox inside it,
// mark Ready. Every completed step is a side effect, so a failure at step N
// compensates steps N-1..1 in reverse order and leaves the aggregate Failed.
type CreateSandbox struct {
	deps Deps
}

// UserGroupPolicy is the gid policy this package accepts on
// CreateCommand.GIDPolicy.
//
// It is an ALIAS, not a new type. A caller that must hold the policy between
// requests (the HTTP adapter, whose handler signature carries no per-request
// configuration) needs to name it without taking a direct dependency on
// internal/domain, and an alias means there is one type with no conversion at
// any hop. A defined type here would make app.CreateCommand.GIDPolicy and
// ports.GuestSpec.GIDPolicy different types for what is one operator decision.
type UserGroupPolicy = domain.UserGroupPolicy

// NewCreateSandbox wires the use case against deps.
//
// It panics when deps.validate() fails. An invalid Deps is a programmer error
// at composition-root wiring time, not a runtime condition a caller can act on,
// so it is reported at startup rather than on the first command.
// Deps.validate() rejects any Deps with a nil port, a nil Machines registry or a
// nil Locks table: Runtime, Network, Agent, Artifacts, IDs, Stream, Machines,
// Sandboxes and Locks must all be non-nil.
func NewCreateSandbox(deps Deps) *CreateSandbox {
	if err := deps.validate(); err != nil {
		panic(err)
	}
	return &CreateSandbox{deps: deps}
}

// seed is what the compensation has to undo, in reverse.
type seed struct {
	machine   ports.Machine
	attached  *domain.Attachment
	artifacts bool
	// writable is set once ArtifactStore.Writable has minted the sandbox's own
	// disk. A failed create must remove it: it is per sandbox, so Release (per
	// ref) will not, and the artifact cache is deliberately kept.
	writable bool
	// restored is set once SnapshotStore.Restore has created the sandbox's
	// writable from a snapshot. It rides the same Discard as writable — the
	// directory is NEW, so removing it never reaches the snapshot, which lives
	// under its own tree.
	restored bool
}

// createFrom restores a snapshot's disk as the new sandbox's writable and runs
// the shared provision sequence with Agent.Resume.
//
// The steps and their order are the resume path's, with Restore where Reopen is:
// materialise the snapshot's image (for the boot paths and the image config),
// restore the disk, attach, boot, re-provision the guest (a fresh VM has none of
// the snapshot's runtime state), record the source.
//
// A failure compensates in reverse, in exactly one place — the create's fail —
// because the sandbox directory is NEW: Discard on it cannot reach
// snapshots/<snapshotID>, and the snapshot stays restorable for a retry.
//
// The snapshot lock is NOT released here: the reference record a create-from
// writes (SetCurrentSnapshot in CreateSandbox) is the other thing a delete can
// invalidate, and it happens after the boot. CreateSandbox releases it there.
func (c *CreateSandbox) createFrom(ctx context.Context, sb *domain.Sandbox, snap Snapshot, cmd CreateCommand, s *seed, releaseSnapshot func()) error {
	if err := requireResolver(cmd.DNS); err != nil {
		return err
	}
	image, err := domain.ParseImageRef(snap.Image)
	if err != nil {
		return fmt.Errorf("snapshot %q: %w", snap.ID, err)
	}
	if err := sb.Advance(domain.StateBooting); err != nil {
		return err
	}

	art, err := c.deps.Artifacts.Materialize(ctx, image)
	if err != nil {
		return fmt.Errorf("materialize %v: %w", image, err)
	}
	s.artifacts = true

	path, err := c.deps.Snapshots.Restore(ctx, snap.ID, sb.ID())
	// The restored flag is set BEFORE the error is examined: the store creates the
	// destination directory before the reflink, so a failed Restore can leave one
	// behind, and the compensation is the only thing that will remove it.
	s.restored = true
	if err != nil {
		return fmt.Errorf("restore snapshot %q for %q: %w", snap.ID, sb.ID(), err)
	}
	art.WritablePath = path

	// THE SNAPSHOT LOCK ENDS HERE. The disk was copied by Restore; Attach, Boot
	// and Provision run WITHOUT the lock, so a delete of the source is never parked
	// behind a boot. The REFERENCE is recorded at the Put below, under the sandbox
	// lock: that is the same lock clearReferences takes, so "record it if the
	// snapshot still exists" and "clear it because the snapshot is gone" cannot
	// interleave.
	if releaseSnapshot != nil {
		releaseSnapshot()
	}

	att, err := c.deps.Network.Attach(ctx, sb.ID())
	if err != nil {
		return fmt.Errorf("attach network for %q: %w", sb.ID(), err)
	}
	a := att
	s.attached = &a
	if err := sb.Attach(att); err != nil {
		return err
	}

	p := &guestProvisioner{
		deps:      c.deps,
		sandboxID: sb.ID(),
		image:     image,
		art:       art,
		gid:       cmd.GIDPolicy,
		dns:       cmd.DNS,
		// Resume, not Provision: the restored rootfs already carries the
		// guest-side state a create would have built, and the fresh VM must run
		// the same re-provisioning sequence a resume does.
		provision: c.deps.Agent.Resume,
		diagnose:  runtimeDiagnose(c.deps),
	}
	att, machine, err := p.runBooted(ctx, sb, att)
	if att.NetworkID != "" {
		s.attached = &att
	}
	s.machine = machine
	if err != nil {
		return err
	}
	return nil
}

func (c *CreateSandbox) CreateSandbox(ctx context.Context, cmd CreateCommand) (*domain.Sandbox, error) {
	// The source snapshot is validated FIRST — the image/source pair before
	// anything else, because a command carrying both is a request error no lock
	// can fix.
	if err := checkSourcePair(cmd); err != nil {
		return nil, err
	}
	// A SUPPLIED NAME IS VALIDATED FIRST TOO, and before the snapshot lock: it is
	// a request error, and a name the domain refuses can never become an
	// aggregate, a directory or a jail. Validating it here rather than at build()
	// means a refused name takes no lock and queues behind nothing.
	if cmd.ID != "" {
		if err := domain.ValidateSandboxID(cmd.ID); err != nil {
			return nil, err
		}
	}

	// THE SNAPSHOT LOCK IS TAKEN BEFORE THE SANDBOX LOCK and before the record is
	// resolved. DeleteSnapshot takes "snapshot:<id>" and then the sandbox locks to
	// clear references, so this is the same order and the two cannot invert. It
	// is what serializes the pair: without it the delete could RemoveAll the tree
	// between this resolve and the Restore (a 500 after side effects), or finish
	// after clearReferences scanned and leave the reference this create writes
	// dangling.
	//
	// The hold covers ONLY what a delete can invalidate: the record and the disk
	// COPY (Restore). It is RELEASED inside createFrom, immediately after the
	// copy, before Attach and the boot — after Restore the copy is independent,
	// and holding the lock through a multi-second boot would park every DELETE of
	// the source snapshot for no protection. The reference is attested later,
	// under the SANDBOX lock (see the Put), which is the lock clearReferences
	// takes — so that half of the race is closed without the snapshot lock.
	var releaseSnapshot func()
	if cmd.SourceSnapshotID != "" {
		release, err := c.deps.Locks.Acquire(ctx, snapshotLockKey(cmd.SourceSnapshotID))
		if err != nil {
			return nil, err
		}
		releaseSnapshot = release
	}
	if releaseSnapshot != nil {
		// A release is idempotent, so this covers every early return (a resolve,
		// advisory refusal, a Restore failure) without needing a second one.
		// createFrom releases it as soon as the copy exists.
		defer releaseSnapshot()
	}

	source, err := c.resolveSourceSnapshot(cmd)
	if err != nil {
		return nil, err
	}

	// ADMISSION IS NEXT, before validation and before any side effect. A refusal
	// here costs one integer read, so it cannot leak an artifact, a netns, a VM or
	// a NAT rule, and there is nothing to compensate — which is what makes the
	// refusal side-effect free rather than merely compensated.
	//
	// It is ahead of build() as well as provision(): a create that is going to be
	// refused should not mint an id or construct an aggregate that goes straight to
	// Failed. The order costs an operator a validation message when BOTH the
	// command is invalid and the box is full; being told the box is full is the
	// more useful of the two, because it is the one they cannot fix on the client.
	if err := c.admit(); err != nil {
		return nil, err
	}

	sb, err := c.build(ctx, cmd, source)
	if err != nil {
		return nil, err
	}

	// THE SANDBOX LOCK IS TAKEN AFTER THE ID EXISTS and before anything is stored.
	// An unnamed create mints its id here; a named one uses the operator's. Either
	// way the id is locked before the Put below, so a stop or resume that named
	// the same id while this create was provisioning serializes behind it
	// instead of tearing down a half-built sandbox.
	//
	// The order is snapshot-then-sandbox, which is DeleteSnapshot's: the snapshot
	// lock is already held above when there is a source, so this acquire cannot
	// close a cycle.
	release, err := c.deps.Locks.Acquire(ctx, sb.ID())
	if err != nil {
		return nil, err
	}
	defer release()

	// A supplied id that is already held is a CONFLICT, not an adoption: silently
	// returning the existing aggregate would hand back a sandbox (and possibly a
	// preserved disk) the caller never asked for, and two clients would share it.
	// Checked under the lock, so the check and the Put cannot race.
	if c.repoOf() != nil && c.exists(sb.ID()) {
		return nil, fmt.Errorf("%w: sandbox %q already exists; pick another name or delete it first",
			ErrSandboxExists, sb.ID())
	}

	var s seed
	var provErr error
	if source.ID != "" {
		provErr = c.createFrom(ctx, sb, source, cmd, &s, releaseSnapshot)
	} else {
		provErr = c.provision(ctx, sb, cmd.GIDPolicy, cmd.DNS, &s)
	}
	if provErr != nil {
		return c.fail(ctx, sb, s, provErr)
	}
	if capErr := c.admit(); capErr != nil {
		return c.fail(ctx, sb, s, capErr)
	}

	if err := sb.Advance(domain.StateReady); err != nil {
		return c.fail(ctx, sb, s, err)
	}
	// ATTEST THE SOURCE HERE, under the sandbox lock and after the boot: the
	// registry's CURRENT answer decides, so a source deleted while this create was
	// booting is not reported as this sandbox's current one (a reference to a disk
	// no client can fetch). clearReferences takes this same lock, so "record it if
	// the snapshot still exists" and "clear it because the snapshot is gone"
	// cannot interleave — whichever runs second sees the other's write.
	if source.ID != "" {
		if live, gerr := c.deps.Registry.Get(source.ID); gerr == nil {
			if err := sb.SetCurrentSnapshot(live.ID); err != nil {
				return c.fail(ctx, sb, s, err)
			}
			sb.SetSnapshottedAt(live.CreatedAt)
		}
	}
	// The sandbox is STORED here, like an ordinary create: a create from a
	// snapshot is a create, and a sandbox a client cannot find by id would be
	// unusable and uncountable. Only the caller can do it (the repo is the
	// Deps.Sandboxes counter when the binary is wired), and a create that
	// succeeded must be visible to the next request.
	//
	// It is the LAST step, and it runs after the snapshot lock was released: the
	// disk was copied under that lock, and the reference was attested from the
	// registry's current answer under the sandbox lock just above.
	if r := c.repoOf(); r != nil {
		r.Put(sb)
	}
	return sb, nil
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

// resolveSourceSnapshot returns the snapshot a create names, or the zero Snapshot
// when it names none. The image/source PAIR is validated before any lock is taken
// (checkSourcePair); this is the registry read, and its ErrSnapshotNotFound is the
// clean refusal a create that lost the race with a delete must produce.
func (c *CreateSandbox) resolveSourceSnapshot(cmd CreateCommand) (Snapshot, error) {
	if cmd.SourceSnapshotID == "" {
		return Snapshot{}, nil
	}
	return c.deps.Registry.Get(cmd.SourceSnapshotID)
}

// repoOf is the catalogue this create checks for a duplicate. The counter and the
// catalogue are the same object in the binary (Deps.Sandboxes is the Repo), so a
// Repo counter answers directly; a counter that is not a Repo (a test double, a
// future store) simply has no catalogue to check and returns nil, which means the
// duplicate rule degrades to the store's own Put semantics.
func (c *CreateSandbox) repoOf() *Repo {
	r, _ := c.deps.Sandboxes.(*Repo)
	return r
}

// exists reports whether id is already held. A nil catalogue (a counter that is
// not a Repo) answers false: there is no collection to ask.
func (c *CreateSandbox) exists(id string) bool {
	r := c.repoOf()
	if r == nil {
		return false
	}
	_, err := r.Get(id)
	return err == nil
}

// admit reports whether one more sandbox may be created, or ErrAtCapacity naming
// the limit.
//
// The rule itself is domain.MaxSandboxes.Admits; this function only supplies the
// current count and the operator-facing sentence. Keeping the arithmetic in the
// domain is what lets the N-1/N boundary be tested without a create pipeline.
func (c *CreateSandbox) admit() error {
	if !c.deps.Capacity.Configured() {
		return nil
	}
	live := c.deps.Sandboxes.Live()
	if c.deps.Capacity.Admits(live) {
		return nil
	}
	return fmt.Errorf("%w: %d sandbox(es) are live and -max-sandboxes is %d; raise the "+
		"limit or stop a sandbox", ErrAtCapacity, live, int(c.deps.Capacity))
}

// build validates the command and constructs the aggregate. Nothing is
// touched before this succeeds, which is what makes validation failures
// side-effect free.
//
// The resolver requirement is checked HERE, with the other command validation
// and before the aggregate exists. A sandbox whose guest cannot resolve must
// fail at submission — with the fix named — rather than boot, reach Ready and
// fail at the client's first name lookup. The payload builder refuses an empty
// list as well; this check exists so the create never gets that far, and the two
// cannot disagree about whether a resolver is required.
//
// A create that names a SOURCE SNAPSHOT is validated before this is called: image
// and source are mutually exclusive, and an unknown snapshot is
// ErrSnapshotNotFound. The resolved record is passed in, so the aggregate is
// built from the same snapshot the restore will use.
func (c *CreateSandbox) build(_ context.Context, cmd CreateCommand, source Snapshot) (*domain.Sandbox, error) {
	memMiB := cmd.MemoryMiB
	if memMiB == 0 {
		memMiB = domain.MinMemoryMiB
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

	image, err := domain.ParseImageRef(imageRef)
	if err != nil {
		return nil, err
	}
	mem, err := domain.NewMemoryMiB(memMiB)
	if err != nil {
		return nil, err
	}
	cpu, err := domain.NewVCPUs(vcpus)
	if err != nil {
		return nil, err
	}
	id := cmd.ID
	if id == "" {
		id = c.deps.IDs.NewID()
	}

	sb, err := domain.NewSandbox(id, image, mem, cpu)
	if err != nil {
		return nil, err
	}
	return sb, nil
}

// provision performs the side-effecting steps in order, recording each one in
// s so a later failure can undo exactly what happened.
//
// The command's gidPolicy and dns are passed IN rather than read from the
// aggregate: the domain models the sandbox, not the operator's container-uid
// policy or its resolvers, and either stored on the aggregate would become part
// of the sandbox's identity.
//
// The resolver requirement is applied BEFORE any side effect: a sandbox with no
// resolver must fail here, named, instead of booting Ready and failing the
// client's first name lookup.
func (c *CreateSandbox) provision(ctx context.Context, sb *domain.Sandbox, gidPolicy domain.UserGroupPolicy, dns []string, s *seed) error {
	if err := requireResolver(dns); err != nil {
		return err
	}
	if err := sb.Advance(domain.StateBooting); err != nil {
		return err
	}

	art, err := c.deps.Artifacts.Materialize(ctx, sb.Image())
	if err != nil {
		return fmt.Errorf("materialize %v: %w", sb.Image(), err)
	}
	s.artifacts = true

	// The writable is minted HERE, not in Materialize: Materialize is cached per
	// ref, so a path minted there would be one disk shared by every sandbox from
	// the image. It is also the step that stops the container's own filesystem
	// being booted as the guest's: BootSpec.RootFSPath is the guest image (vda)
	// and the image's ext4 becomes the per-sandbox vdb.
	//
	// A failure is a creation failure and rides the same compensation a failed
	// Materialize does; s.writable makes the clone removed.
	art, err = c.deps.Artifacts.Writable(ctx, art, sb.ID())
	if err != nil {
		return fmt.Errorf("writable for %q: %w", sb.ID(), err)
	}
	s.writable = true

	att, err := c.deps.Network.Attach(ctx, sb.ID())
	if err != nil {
		return fmt.Errorf("attach network for %q: %w", sb.ID(), err)
	}
	a := att
	s.attached = &a
	if err := sb.Attach(att); err != nil {
		return err
	}

	p := &guestProvisioner{
		deps:      c.deps,
		sandboxID: sb.ID(),
		image:     sb.Image(),
		art:       art,
		gid:       gidPolicy,
		dns:       dns,
		provision: c.deps.Agent.Provision,
		diagnose:  runtimeDiagnose(c.deps),
	}
	att, machine, err := p.runBooted(ctx, sb, att)
	if att.NetworkID != "" {
		// The attachment Egress returned is what Detach must receive, whether or
		// not the step after it failed, so the compensation unwinds the veth.
		s.attached = &att
	}
	s.machine = machine
	if err != nil {
		return err
	}
	return nil
}

// fail compensates in reverse order and returns the Failed aggregate with the
// original cause preserved.
//
// Compensation is best effort but never aborted: a failing Stop must not
// prevent the netns from being detached, or a failed create leaks a
// namespace. Each compensation error is joined into the returned error.
//
// It runs on teardown(ctx): a client that hung up still leaves a live VMM, a
// netns and a disk on the host, and inheriting the cancelled request made every
// one of those steps fail instead of run.
//
// The machine handle is dropped ONLY when Stop succeeded. A failed Stop means the
// VMM may still be running and writing its disk: dropping the handle would lose
// the only thing that can stop it, and discarding the disk would unlink a file a
// live process still holds. That case keeps the handle and the disk and reports
// ErrProcessSurvived, so the startup sweep — not this path — collects them.
func (c *CreateSandbox) fail(ctx context.Context, sb *domain.Sandbox, s seed, cause error) (*domain.Sandbox, error) {
	var errs []error
	errs = append(errs, cause)
	tctx, cancel := teardown(ctx)
	defer cancel()

	machineAlive := false
	if s.machine != nil {
		if err := c.deps.Runtime.Stop(tctx, s.machine); err != nil {
			machineAlive = true
			errs = append(errs, fmt.Errorf("compensate stop: %w: %w", err, ErrProcessSurvived))
		} else {
			c.deps.Machines.Drop(s.machine.Ref())
		}
	}
	if s.attached != nil {
		if err := c.deps.Network.Detach(tctx, *s.attached); err != nil {
			errs = append(errs, fmt.Errorf("compensate detach: %w", err))
		}
	}
	if s.artifacts {
		if err := c.deps.Artifacts.Release(tctx, sb.Image()); err != nil {
			errs = append(errs, fmt.Errorf("compensate release: %w", err))
		}
	}
	// The writable is per sandbox, so Release cannot remove it and a Failed
	// sandbox's clone would leak for the life of the process. It is removed
	// unless the VMM would not stop: that process may still be writing the file,
	// and removing it under a live writer is worse than leaving it for the sweep.
	//
	// A RESTORED disk rides the same Discard: the directory it lives in is the
	// NEW sandbox's, so removing it cannot reach snapshots/<snapshotID> and the
	// snapshot stays restorable for a retry.
	//
	// It is done whether or not the store has marked the path, because a failure
	// INSIDE Restore may have created part of the directory before returning: an
	// unmaterialised image is no reason to keep a half-restored disk, and a
	// Discard for a sandbox id that never had a disk is a no-op.
	if !machineAlive && s.writable {
		if err := c.deps.Artifacts.Discard(tctx, sb.ID()); err != nil {
			errs = append(errs, fmt.Errorf("compensate discard: %w", err))
		}
	}
	// A RESTORED disk is removed whether or not the restore reported success, for
	// the same reason, and by the same rule as the writable.
	if !machineAlive && s.restored {
		if err := c.deps.Artifacts.DiscardWritable(tctx, sb.ID()); err != nil {
			errs = append(errs, fmt.Errorf("compensate discard restored writable: %w", err))
		}
	}

	// The sandbox may already be Booting, so Failed is the only move that is
	// legal from every non-terminal state.
	if sb.State() != domain.StateFailed {
		if err := sb.Advance(domain.StateFailed); err != nil {
			errs = append(errs, fmt.Errorf("mark failed: %w", err))
		}
	}
	// A SURVIVING VMM IS RECORDED. Dropping the handle would leave the process
	// reachable only by the restart sweep, and freeing the id would let a retry
	// create reuse the same jail directory — truncating the serial log and the
	// disks of a process still writing them. Storing the Failed aggregate takes
	// the id (so a duplicate create is 409) and gives stop a way to name the
	// survivor (stopFailed). The disk is kept for the same reason: it is live.
	if machineAlive {
		if r := c.repoOf(); r != nil && !c.exists(sb.ID()) {
			r.Put(sb)
		}
	}
	err := errors.Join(errs...)
	return sb, fmt.Errorf("%w: %w", ErrCompensated, err)
}

// requireResolver refuses a guest with no nameserver before anything is booted.
//
// The rule is stated once and shared with resume, because both paths provision a
// fresh guest from an empty network configuration: a resume whose fresh netns has
// no resolver would boot Ready and fail every name lookup, exactly as a create
// would.
func requireResolver(dns []string) error {
	if len(dns) == 0 {
		return fmt.Errorf("%w: pass -dns with the nameserver(s) the guest should use "+
			"(the systemd-resolved stub on 127.0.0.53 cannot be reached from a sandbox "+
			"network namespace), or set AIBOXD_DNS", ErrNoResolver)
	}
	return nil
}
