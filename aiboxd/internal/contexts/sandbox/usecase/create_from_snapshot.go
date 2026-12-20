package usecase

import (
	"context"
	"fmt"

	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
	"aiboxd/internal/shared/image"
)

// createFrom restores a snapshot's disk as the new sandbox's writable and runs
// the shared provision sequence with GuestAgent.Resume.
//
// The steps and their order are the resume path's, with Restore where Reopen is:
// materialise the snapshot's image (for the boot paths and the image config),
// restore the disk, attach, boot, re-provision the guest (a fresh VM has none of
// the snapshot's runtime state), record the source.
func (c *CreateSandbox) createFrom(ctx context.Context, sb *model.Sandbox, snap ports.SnapshotRef, cmd CreateCommand, s *seed, releaseSnapshot func()) error {
	if err := requireResolver(cmd.DNS); err != nil {
		return err
	}
	image, err := image.ParseImageRef(snap.Image)
	if err != nil {
		return fmt.Errorf("snapshot %q: %w", snap.ID, err)
	}
	if err := sb.Advance(model.StateBooting); err != nil {
		return err
	}

	art, err := c.deps.Artifacts.Materialize(ctx, image)
	if err != nil {
		return fmt.Errorf("materialize %v: %w", image, err)
	}
	s.artifacts = true

	path, err := c.source.Restore(snap.ID, sb.ID())
	// The restored flag is set BEFORE the error is examined: the store creates the
	// destination directory before the reflink, so a failed Restore can leave one
	// behind, and the compensation is the only thing that will remove it.
	s.restored = true
	if err != nil {
		return fmt.Errorf("restore snapshot %q for %q: %w", snap.ID, sb.ID(), err)
	}
	art.WritablePath = path

	// THE SNAPSHOT LOCK ENDS HERE. The disk was copied by Restore; Attach, Boot
	// and Provision run WITHOUT the lock, so a delete of the source is never
	// parked behind a boot. The REFERENCE is recorded after the boot, under the
	// sandbox lock, which is the same lock a delete's reference clearing takes.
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
		provision: c.deps.GuestAgent.Resume,
		diagnose:  runtimeDiagnose(c.deps),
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
