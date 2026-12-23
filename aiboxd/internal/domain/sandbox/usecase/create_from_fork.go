package usecase

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/domain/sandbox/store"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// ForkCommand is a request to create a new sandbox from an existing one.
//
// The fork copies the source's config — image, resources, timeout, environment
// and the rest are carried by the handler's view copy — and starts its disk from
// the source's preserved rootfs when the source has one, or from the source's
// base image when it does not. Image, MemoryMiB and VCPUs are optional overrides:
// zero (or empty Image) copies the source's value, negative resources are
// refused.
type ForkCommand struct {
	// SourceID names the sandbox to fork from.
	SourceID string
	// DestID names the new sandbox. It must not already exist.
	DestID string
	// Image overrides the source's image; empty copies the source's.
	Image string
	// MemoryMiB overrides the source's memory; 0 copies the source's.
	MemoryMiB int
	// VCPUs overrides the source's vCPUs; 0 copies the source's.
	VCPUs int
	// GIDPolicy decides the gid for an image whose User names only a uid, like
	// create's.
	GIDPolicy kernel.UserGroupPolicy
	// DNS is the resolver list the fresh guest is given; empty is refused with
	// ErrNoResolver before any side effect.
	DNS   []string
	Ports []int
	Env   map[string]string
}

// ForkSandbox creates a new sandbox from an existing one's disk and config.
//
// The source lock is held for the whole fork, so a stop, delete or second fork of
// the source cannot move its preserved disk while this clone runs. NO destination
// lock is taken: the destination does not exist yet, and the repository's atomic
// PutIfAbsent reservation is what refuses two concurrent forks naming the same
// destination — the loser is rejected before any disk work, so it cannot replace
// or purge the winner's disk.
//
// The disk decision is made from what is ON DISK, not from the state alone:
//
//   - A source with a preserved disk is cloned with ClonePreserved. The source's
//     preserved disk is never consumed, mutated or deleted, so it stays resumable
//     and forkable.
//   - A source with NO preserved disk is minted from its base image with
//     Writable. A Ready source is the ordinary case; its live disk is not
//     copied (that would need a copy-on-write of live memory) and its state is
//     left alone.
//   - A Stopped source with no preserved disk is an inconsistency, refused with
//     an error rather than silently booted from the base image.
//
// Compensation mirrors delete's ordering rule: a failed fork PURGES the
// destination disk before removing the reservation, and if the purge fails the
// Failed aggregate stays in the repository naming the leftover disk. A failed
// fork that compensated cleanly leaves neither destination record nor disk, and
// never touches the source.
type ForkSandbox struct {
	deps ports.Deps
	repo *store.Repo
	cap  capacityGuard
}

// NewForkSandbox wires the use case against deps and repo.
//
// It panics when deps.Validate() fails, like every other use case constructor:
// an invalid Deps is a wiring error, reported once at composition time rather
// than on the first fork.
func NewForkSandbox(deps ports.Deps, repo *store.Repo) *ForkSandbox {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &ForkSandbox{deps: deps, repo: repo}
}

func (u *ForkSandbox) ForkSandbox(ctx context.Context, cmd ForkCommand) (*model.Sandbox, error) {
	if cmd.SourceID == "" {
		return nil, fmt.Errorf("%w: a fork names its source sandbox", model.ErrSandboxNotFound)
	}
	if err := model.ValidateSandboxID(cmd.SourceID); err != nil {
		return nil, err
	}
	if cmd.DestID != "" {
		if err := model.ValidateSandboxID(cmd.DestID); err != nil {
			return nil, err
		}
	}
	if cmd.MemoryMiB < 0 {
		return nil, fmt.Errorf("%w: memory %d is negative", model.ErrInvalidMemory, cmd.MemoryMiB)
	}
	if cmd.VCPUs < 0 {
		return nil, fmt.Errorf("%w: %d vcpus is negative", model.ErrInvalidVCPUs, cmd.VCPUs)
	}

	// THE SOURCE LOCK IS HELD FOR THE WHOLE FORK. The destination has no lock:
	// it does not exist yet, and the atomic reservation below is what stops two
	// forks racing to the same name.
	release, err := u.deps.Locks.Acquire(ctx, cmd.SourceID)
	if err != nil {
		return nil, err
	}
	defer release()

	// RE-READ under the lock: the source may have been stopped, resumed or
	// deleted while this waited.
	src, err := u.repo.Get(cmd.SourceID)
	if err != nil {
		return nil, err
	}

	// THE DISK RULE, decided by what is on disk (WritablePreserved), not by
	// state. A Stopped source with no preserved disk is a genuine inconsistency.
	preserved := src.WritablePreserved()
	if !preserved && src.State() == model.StateStopped {
		return nil, fmt.Errorf("fork %q: source sandbox %q is Stopped but has no preserved disk",
			cmd.DestID, src.ID())
	}

	if err := requireResolver(cmd.DNS); err != nil {
		return nil, err
	}
	if err := u.admit(); err != nil {
		return nil, err
	}

	ref := src.Image()
	if cmd.Image != "" {
		parsed, perr := image.ParseImageRef(cmd.Image)
		if perr != nil {
			return nil, perr
		}
		ref = parsed
	}
	memMiB := cmd.MemoryMiB
	if memMiB == 0 {
		memMiB = int(src.MemoryMiB())
	}
	vcpus := cmd.VCPUs
	if vcpus == 0 {
		vcpus = int(src.VCPUs())
	}
	mem, err := model.NewMemoryMiB(memMiB)
	if err != nil {
		return nil, err
	}
	cpu, err := model.NewVCPUs(vcpus)
	if err != nil {
		return nil, err
	}

	destID := cmd.DestID
	if destID == "" {
		destID = u.deps.IDs.NewID()
	}
	sb, err := model.NewSandbox(destID, ref, mem, cpu)
	if err != nil {
		return nil, err
	}
	if err := applyForkConfig(sb, src, cmd); err != nil {
		return nil, err
	}

	// RESERVE THE DESTINATION ATOMICALLY before any disk work. A taken name is
	// refused here, so the loser of a race performs no side effect at all and
	// cannot purge the winner's disk.
	if !u.repo.PutIfAbsent(sb) {
		return nil, fmt.Errorf("%w: sandbox %q already exists; pick another name or delete it first",
			ErrSandboxExists, destID)
	}

	var s forkSeed
	if err := u.bootFork(ctx, sb, src, preserved, cmd, &s); err != nil {
		return u.fail(ctx, sb, s, err)
	}
	// The reservation counts itself in Live(), so admission after the boot is
	// checked against the count without it.
	if capErr := u.admitLive(u.deps.Sandboxes.Live() - 1); capErr != nil {
		return u.fail(ctx, sb, s, capErr)
	}
	if err := sb.Advance(model.StateReady); err != nil {
		return u.fail(ctx, sb, s, err)
	}

	u.repo.Put(sb)
	return sb, nil
}

// forkSeed is what the fork's compensation has to undo, in reverse.
type forkSeed struct {
	machine   ports.Machine
	attached  *model.Attachment
	artifacts bool
	// disk is set once a destination disk MAY exist on disk: Writable and
	// ClonePreserved both create the destination directory before the reflink,
	// so a failed call can leave one behind.
	disk bool
}

// bootFork runs the side-effecting steps: materialise the fork's image, mint its
// disk from the source's preserved disk (or its base image), attach a fresh
// network, boot a fresh VM and re-provision the guest with Resume.
func (u *ForkSandbox) bootFork(ctx context.Context, sb, src *model.Sandbox, preserved bool, cmd ForkCommand, s *forkSeed) error {
	if err := sb.Advance(model.StateBooting); err != nil {
		return err
	}

	art, err := u.deps.Artifacts.Materialize(ctx, sb.Image())
	if err != nil {
		return fmt.Errorf("materialize %v: %w", sb.Image(), err)
	}
	s.artifacts = true

	if preserved {
		art, err = u.deps.Artifacts.ClonePreserved(ctx, art, src.ID(), sb.ID())
		s.disk = true
		if err != nil {
			return fmt.Errorf("clone preserved disk of %q for %q: %w", src.ID(), sb.ID(), err)
		}
	} else {
		art, err = u.deps.Artifacts.Writable(ctx, art, sb.ID())
		s.disk = true
		if err != nil {
			return fmt.Errorf("writable for %q: %w", sb.ID(), err)
		}
	}

	att, err := u.deps.Network.Attach(ctx, sb.ID())
	if err != nil {
		return fmt.Errorf("attach network for %q: %w", sb.ID(), err)
	}
	a := att
	s.attached = &a
	if err := sb.Attach(att); err != nil {
		return err
	}

	p := &guestProvisioner{
		deps:      u.deps,
		sandboxID: sb.ID(),
		image:     sb.Image(),
		art:       art,
		gid:       cmd.GIDPolicy,
		dns:       cmd.DNS,
		// Resume, not Provision: the fork's disk carries the source's guest-side
		// state, and the fresh VM must run the same re-provisioning sequence a
		// resume does.
		provision: u.deps.GuestAgent.Resume,
		diagnose:  runtimeDiagnose(u.deps),
	}
	att, machine, err := p.runBooted(ctx, sb, att)
	if att.NetworkID() != "" {
		s.attached = &att
	}
	s.machine = machine
	if err != nil {
		return err
	}
	return nil
}

// fail compensates a failed fork: stop the VM if one was booted, detach the
// network, release the materialised artifact, PURGE the destination disk, and
// only after the purge succeeds remove the reservation. If the purge fails (or
// a VMM would not stop) the Failed aggregate stays in the repository naming the
// leftover disk, exactly as delete keeps its record when Purge fails.
//
// The source is never touched here: the destination id is the only id every
// step names.
func (u *ForkSandbox) fail(ctx context.Context, sb *model.Sandbox, s forkSeed, cause error) (*model.Sandbox, error) {
	var errs []error
	errs = append(errs, cause)
	tctx, cancel := teardown(ctx)
	defer cancel()

	machineAlive := false
	if s.machine != nil {
		if err := u.deps.Runtime.Stop(tctx, s.machine); err != nil {
			machineAlive = true
			errs = append(errs, fmt.Errorf("compensate stop: %w: %w", err, ErrProcessSurvived))
		} else {
			u.deps.Machines.Drop(s.machine.Ref())
		}
	}
	if s.attached != nil {
		if err := u.deps.Network.Detach(tctx, *s.attached); err != nil {
			errs = append(errs, fmt.Errorf("compensate detach: %w", err))
		}
	}
	if s.artifacts {
		if err := u.deps.Artifacts.Release(tctx, sb.Image()); err != nil {
			errs = append(errs, fmt.Errorf("compensate release: %w", err))
		}
	}

	// PURGE BEFORE THE RECORD IS REMOVED, and never under a live writer.
	purgeFailed := false
	if !machineAlive && s.disk {
		if err := u.deps.Artifacts.Purge(tctx, sb.ID()); err != nil {
			purgeFailed = true
			errs = append(errs, fmt.Errorf("compensate purge %q: %w", sb.ID(), err))
		}
	}

	if sb.State() != model.StateFailed {
		if err := sb.Advance(model.StateFailed); err != nil {
			errs = append(errs, fmt.Errorf("mark failed: %w", err))
		}
	}
	if s.machine != nil && !machineAlive {
		_ = sb.ForgetMachine()
	}

	// The reservation is removed only AFTER the purge succeeded. A failed purge
	// keeps the Failed aggregate so the leftover disk can be named again.
	if !purgeFailed && !machineAlive {
		if err := u.repo.Delete(sb.ID()); err != nil {
			errs = append(errs, fmt.Errorf("release reservation for %q: %w", sb.ID(), err))
		}
	}
	return sb, fmt.Errorf("%w: %w", ErrCompensated, errors.Join(errs...))
}

// admit reports whether one more sandbox may be created, or ErrAtCapacity naming
// the limit.
func (u *ForkSandbox) admit() error {
	if !u.capacity().Configured() {
		return nil
	}
	return u.admitLive(u.deps.Sandboxes.Live())
}

func (u *ForkSandbox) admitLive(live int) error {
	if u.capacity().Admits(live) {
		return nil
	}
	return fmt.Errorf("%w: %d sandbox(es) are live and -max-sandboxes is %d; raise the "+
		"limit or stop a sandbox", ErrAtCapacity, live, int(u.capacity()))
}
