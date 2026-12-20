package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot/model"
)

// creationMethodSnapshot is the only creation path this backend has.
const creationMethodSnapshot = "snapshot"

// SnapshotSession stops one running sandbox and captures its preserved disk.
//
// The order is the rule: FLUSH, KILL, DETACH, PRESERVE, COPY. A capture before
// the VM is dead would copy a filesystem the VMM is still writing, which is the
// half-written disk this whole mechanism exists to avoid.
//
// The state table, applied under the sandbox lock before any side effect:
//
//   - Ready: proceed.
//   - Stopped: ErrSandboxStopped (410) — the session already ended.
//   - Stopping, Snapshotting: their transient sentinels (422).
//   - Failed: ErrSandboxNotResumable — nothing consistent to capture.
//   - Pending, Booting: sandbox.ErrNotReady.
//
// Failure rules, and what each one leaves behind:
//
//   - Sync failing is NON-FATAL and LOGGED: the disk is ext4 and its journal
//     replays, exactly as for a plain stop.
//   - Runtime.Stop failing means the VMM may still write the disk: the sandbox is
//     Failed, NOTHING is captured, and the disk is neither discarded nor
//     preserved.
//   - Network.Detach or Preserve failing is a failure AFTER the VM died: the
//     sandbox is Failed. The disk is NOT discarded — the VMM is gone, so what
//     remains is the sandbox's state and a retry can still capture it — and an
//     attachment whose detach failed is kept so the retry can name it.
//   - SnapshotStore.Create failing is a failure of the COPY and only of the
//     copy: the disk was preserved, so the sandbox is left STOPPED (in ONE
//     update, with no snapshot, no capture time and no stop reason), its disk
//     intact, and it resumes. No record enters the registry. A manifest that
//     cannot be ENCODED is the same outcome, before the store is called.
//   - Every step after the decision to tear down runs on teardown(ctx): a client
//     that hung up does not cancel the capture of the disk it asked for.
func (u *SnapshotService) SnapshotSession(ctx context.Context, cmd model.SnapshotCommand) (model.SnapshotResult, error) {
	sandboxID, epoch, ok := sandbox.ParseSessionID(cmd.SessionID)
	if !ok {
		return model.SnapshotResult{}, fmt.Errorf("%w: %q is not a session id", sandbox.ErrSandboxNotFound, cmd.SessionID)
	}
	if err := validateExpiration(cmd.Expiration); err != nil {
		return model.SnapshotResult{}, err
	}
	if _, err := u.repo.Get(sandboxID); err != nil {
		return model.SnapshotResult{}, err
	}

	release, err := u.deps.Locks.Acquire(ctx, sandboxID)
	if err != nil {
		return model.SnapshotResult{}, err
	}
	defer release()

	// RE-READ under the lock: the epoch or the state may have moved while this
	// waited behind a stop or a resume.
	sb, err := u.repo.Get(sandboxID)
	if err != nil {
		return model.SnapshotResult{}, err
	}
	if sb.CurrentSessionEpoch() != epoch {
		return model.SnapshotResult{}, fmt.Errorf("%w: session %q ended; sandbox %q is serving %q",
			sandbox.ErrSandboxStopped, cmd.SessionID, sandboxID, sb.CurrentSessionID())
	}
	if err := snapshotRefusal(sb); err != nil {
		return model.SnapshotResult{}, err
	}
	return u.snapshotReady(ctx, sb, cmd)
}

// snapshotRefusal forwards to the sandbox package's ONE state-refusal table.
//
// The capture has a stricter question than a command ("Ready only, because there
// is nothing to capture otherwise"), so it keeps its own message for the Stopped
// case but takes the sentinels from Assess — the same values the HTTP layer maps
// to 410/422/409. The STATES and their sentinels must not be restated here: that
// is how a command and a capture on the same sandbox came to disagree.
func snapshotRefusal(sb *sandbox.Sandbox) error {
	if sb.State() == sandbox.StateStopped {
		return fmt.Errorf("%w: sandbox %q is stopped; nothing is running to snapshot",
			sandbox.ErrSandboxStopped, sb.ID())
	}
	return sandbox.Assess(sb)
}

// snapshotReady runs the capture for a Ready sandbox.
func (u *SnapshotService) snapshotReady(ctx context.Context, sb *sandbox.Sandbox, cmd model.SnapshotCommand) (model.SnapshotResult, error) {
	sandboxID := sb.ID()
	sessionID := sb.CurrentSessionID()
	if err := sb.Advance(sandbox.StateSnapshotting); err != nil {
		return model.SnapshotResult{}, err
	}
	tctx, cancel := sandbox.Teardown(ctx)
	defer cancel()

	stopper := sandbox.NewStopSandbox(u.deps.Deps, u.repo)
	errs, fatal := stopper.TearDown(tctx, sb)
	if fatal != nil {
		_, err := sandbox.SettleFailed(sb, []error{fatal})
		return model.SnapshotResult{}, err
	}

	if _, err := u.deps.Artifacts.Preserve(tctx, sandboxID); err != nil {
		errs = append(errs, fmt.Errorf("preserve writable for %q: %w", sandboxID, err))
		sb.SetWritablePreserved(false)
		_, jerr := u.settleFailed(sb, errs)
		return model.SnapshotResult{}, jerr
	}
	sb.SetWritablePreserved(true)
	if len(errs) > 0 {
		// The VM is dead, so the disk is the sandbox's state: it is preserved
		// and the sandbox is Failed, not diskless. A retry can capture it.
		_, jerr := u.settleFailed(sb, errs)
		return model.SnapshotResult{}, jerr
	}

	// The manifest is built but NOT marshalled yet: it carries the size the store
	// reports, so the size is only known after Create — and the manifest is the
	// store's LAST write, which means it must be handed to Create complete rather
	// than patched afterwards. The store measures the file it made and returns
	// the number; this side cannot know it in advance.
	//
	// The sandbox is NOT Stopped yet, and no snapshot exists yet: a reader that saw
	// Stopped here would find a stopped sandbox with no snapshot and no reason,
	// and if the Create below failed it would stay that way. The stop is completed
	// on the success path (below) and on the failure path (the failed copy), each
	// as ONE update.
	snapshotID := u.deps.IDs.NewSnapshotID()
	now := time.Now().UTC()
	snap := model.Snapshot{
		ID:              snapshotID,
		SourceSessionID: sessionID,
		SourceSandboxID: sandboxID,
		Region:          cmd.Region,
		Image:           sb.Image().String(),
		CreatedAt:       now,
		UpdatedAt:       now,
		CreationMethod:  creationMethodSnapshot,
		Status:          model.SnapshotStatusCreated,
	}
	if cmd.Expiration > 0 {
		snap.ExpiresAt = now.Add(time.Duration(cmd.Expiration) * time.Millisecond)
	}

	meta, err := json.Marshal(snapshotMetadataFor(snap))
	if err != nil {
		// The capture never started. The disk IS preserved by now, so the
		// sandbox is settled exactly as a failed Store.Create settles it:
		// Stopped, preserved, no snapshot, no capture time, no stop reason —
		// resumable, because leaving it Snapshotting would refuse every later
		// verb forever.
		encodeErr := fmt.Errorf("snapshot %q: encode manifest: %w", snapshotID, err)
		setErr := sb.SettleStop("", time.Time{}, "", true)
		return model.SnapshotResult{}, errors.Join(encodeErr, setErr)
	}
	size, err := u.deps.Snapshots.Create(tctx, snapshotID, sandboxID, meta)
	if err != nil {
		// The CAPTURE failed, not the stop: the disk was preserved, so the
		// sandbox is parked and resumable — and it is settled as ONE update that
		// says exactly that: Stopped, preserved, NO snapshot, NO capture time, and
		// no stop reason. The previous stop's reason and reference are cleared
		// with it, so a client is not told about a capture that did not happen.
		//
		// The settle error is joined: a state the domain refused would leave the
		// sandbox outside Stopped, and a caller must not be told the sandbox is
		// parked when it is not.
		setErr := sb.SettleStop("", time.Time{}, "", true)
		return model.SnapshotResult{}, errors.Join(
			fmt.Errorf("snapshot %q of %q: %w", snapshotID, sandboxID, err), setErr)
	}

	snap.SizeBytes = size
	snap.SourceSessionID = sessionID

	// THE REGISTRY RECORD GOES IN BEFORE THE SANDBOX BECOMES VISIBLY STOPPED, so a
	// reader can never see a stopped sandbox naming a snapshot the registry does
	// not hold. The record is Complete here (the store returned its size), which
	// is what makes it safe to publish first.
	u.deps.Registry.Put(snap)

	// ONE CRITICAL SECTION for the state and everything it describes: Stopped with
	// the new snapshot id, its capture time, stopReason "snapshot" and the
	// preserved disk. Applied apart, a reader saw a stopped sandbox with no
	// snapshot.
	if err := sb.SettleStop(snapshotID, snap.CreatedAt, sandbox.StopReasonSnapshot, true); err != nil {
		// The registry keeps the record — its disk exists and is complete, and a
		// client may restore it — but the sandbox is not Stopped, so it is Failed
		// rather than reported as parked.
		_, jerr := u.settleFailed(sb, []error{err})
		return model.SnapshotResult{}, jerr
	}

	return model.SnapshotResult{Sandbox: sb, Snapshot: snap}, nil
}
