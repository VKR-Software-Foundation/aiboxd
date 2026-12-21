package usecase

// The create use case's ROLLOUT: the ordered, side-effecting steps that turn a
// validated command into a Ready sandbox, plus the orchestration that runs them
// under the two locks (snapshot, then sandbox).
//
// The command's own validation and the aggregate's construction are in
// create_command.go: everything there is side-effect free, which is what lets a
// refused command return before a lock is taken.

import (
	"context"
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/shared/kernel"
)

// CreateSandbox runs the create and returns the Ready aggregate.
//
// The step order is the proven boot order: materialise the artifact, mint the
// writable (or restore it from a source snapshot), attach the network, boot the
// VM, provision the sandbox inside it, mark Ready. Every completed step is a
// side effect, so a failure at step N compensates steps N-1..1 in reverse order
// and leaves the aggregate Failed.
func (c *CreateSandbox) CreateSandbox(ctx context.Context, cmd CreateCommand) (*model.Sandbox, error) {
	// The source snapshot is validated FIRST — the image/source pair before
	// anything else, because a command carrying both is a request error no lock
	// can fix.
	if err := checkSourcePair(cmd); err != nil {
		return nil, err
	}
	// A SUPPLIED NAME IS VALIDATED FIRST TOO, and before the snapshot lock: it is
	// a request error, and a name the aggregate refuses can never become an
	// aggregate, a directory or a jail. Validating it here rather than at build()
	// means a refused name takes no lock and queues behind nothing.
	if cmd.ID != "" {
		if err := model.ValidateSandboxID(cmd.ID); err != nil {
			return nil, err
		}
	}

	// THE SNAPSHOT LOCK IS TAKEN BEFORE THE SANDBOX LOCK and before the record is
	// resolved. A delete takes this same key and then the sandbox locks to clear
	// references, so this is the same order and the two cannot invert.
	//
	// The hold covers EVERYTHING a delete can invalidate: the record, the disk
	// COPY (Restore) and the sandbox's recorded reference to it. It is held until
	// after the sandbox is stored below, so a delete waiting on this lock runs
	// after the Put and clearReferences sees the new sandbox. Releasing it any
	// earlier would let a delete scan and miss a sandbox whose reference is
	// recorded and stored afterwards, leaving a dangling currentSnapshotId.
	releaseSnapshot, err := c.lockSourceSnapshot(ctx, cmd)
	if err != nil {
		return nil, err
	}
	if releaseSnapshot != nil {
		// A release is idempotent, so this defer covers every return path —
		// success after the Put and every failure — exactly once.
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
	if err := c.admit(); err != nil {
		return nil, err
	}

	sb, err := c.build(cmd, source)
	if err != nil {
		return nil, err
	}

	// THE SANDBOX LOCK IS TAKEN AFTER THE ID EXISTS and before anything is stored.
	// An unnamed create mints its id here; a named one uses the operator's. Either
	// way the id is locked before the Put below, so a stop or resume that named
	// the same id while this create was provisioning serializes behind it
	// instead of tearing down a half-built sandbox.
	//
	// The order is snapshot-then-sandbox, which is a delete's: the snapshot lock
	// is already held above when there is a source, so this acquire cannot close
	// a cycle.
	release, err := c.deps.Locks.Acquire(ctx, sb.ID())
	if err != nil {
		return nil, err
	}
	defer release()

	// A supplied id that is already held is a CONFLICT, not an adoption: silently
	// returning the existing aggregate would hand back a sandbox (and possibly a
	// preserved disk) the caller never asked for, and two clients would share it.
	// Checked under the lock, so the check and the Put cannot race.
	if c.exists(sb.ID()) {
		return nil, fmt.Errorf("%w: sandbox %q already exists; pick another name or delete it first",
			ErrSandboxExists, sb.ID())
	}

	var s seed
	var provErr error
	if source.ID != "" {
		provErr = c.createFrom(ctx, sb, source, cmd, &s)
	} else {
		provErr = c.provision(ctx, sb, cmd.GIDPolicy, cmd.DNS, &s)
	}
	if provErr != nil {
		return c.fail(ctx, sb, s, provErr)
	}
	if capErr := c.admit(); capErr != nil {
		return c.fail(ctx, sb, s, capErr)
	}

	if err := sb.Advance(model.StateReady); err != nil {
		return c.fail(ctx, sb, s, err)
	}
	if aerr := c.attestSource(sb, source); aerr != nil {
		return c.fail(ctx, sb, s, aerr)
	}

	// The sandbox is STORED here, like an ordinary create: a create from a
	// snapshot is a create, and a sandbox a client cannot find by id would be
	// unusable and uncountable.
	c.deps.Sandboxes.Put(sb)
	return sb, nil
}

// lockSourceSnapshot takes the snapshot lock a command with a source needs, and
// returns its release (nil when the command names no source).
func (c *CreateSandbox) lockSourceSnapshot(ctx context.Context, cmd CreateCommand) (func(), error) {
	if cmd.SourceSnapshotID == "" {
		return nil, nil
	}
	if c.source == nil {
		return nil, fmt.Errorf("%w: %q; this backend serves no snapshots",
			ErrSnapshotNotFound, cmd.SourceSnapshotID)
	}
	return c.deps.Locks.Acquire(ctx, ports.SnapshotLockKey(cmd.SourceSnapshotID))
}

// attestSource records the source snapshot on a sandbox created FROM one, under
// the sandbox lock and after the boot.
//
// ATTEST THE SOURCE HERE, under the sandbox lock and after the boot: the
// registry's CURRENT answer decides, so a source deleted while this create was
// booting is not reported as this sandbox's current one.
//
// Two steps, and both are required: Attest asks the source's owner whether the
// snapshot is still addressable, and the aggregate records it only when it is.
// Returning early on the happy path without the SetCurrentSnapshot call would
// leave a sandbox that WAS created from a disk reporting no source at all,
// which is indistinguishable from an ordinary image create.
//
// A failure here is returned as the create's error so the caller compensates: it
// is called with the aggregate in its pre-storage state.
func (c *CreateSandbox) attestSource(sb *model.Sandbox, source ports.SnapshotRef) error {
	if source.ID == "" {
		return nil
	}
	live, aerr := c.source.Attest(sb.ID(), source.ID)
	if aerr != nil {
		return aerr
	}
	// An EMPTY ref means the snapshot was deleted while this sandbox booted:
	// the boot succeeded and the sandbox is Ready, it simply has no current
	// source to name any more.
	if live.ID == "" {
		return nil
	}
	if err := sb.SetCurrentSnapshot(live.ID); err != nil {
		return err
	}
	// The capture time rides with the source and is set from the SAME
	// observation, so a sandbox never names a snapshot whose time did not
	// come from that record. Its error is not returned: the time is metadata
	// beside an id that has already been recorded, and the create has succeeded.
	sb.SetSnapshottedAt(live.SnapshottedAt)
	return nil
}

// provision performs the side-effecting steps in order, recording each one in
// s so a later failure can undo exactly what happened.
//
// The command's gidPolicy and dns are passed IN rather than read from the
// aggregate: the aggregate models the sandbox, not the operator's container-uid
// policy or its resolvers, and either stored on the aggregate would become part
// of the sandbox's identity.
//
// The resolver requirement is applied BEFORE any side effect: a sandbox with no
// resolver must fail here, named, instead of booting Ready and failing the
// client's first name lookup.
func (c *CreateSandbox) provision(ctx context.Context, sb *model.Sandbox, gidPolicy kernel.UserGroupPolicy, dns []string, s *seed) error {
	if err := requireResolver(dns); err != nil {
		return err
	}
	if err := sb.Advance(model.StateBooting); err != nil {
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
		provision: c.deps.GuestAgent.Provision,
		diagnose:  runtimeDiagnose(c.deps),
	}
	att, machine, err := p.runBooted(ctx, sb, att)
	if att.NetworkID() != "" {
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
