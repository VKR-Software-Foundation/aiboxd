package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"aiboxd/internal/domain"
)

// SnapshotStatus is the wire lifecycle of an explicit snapshot. The three values
// are the SDK's own enum: a snapshot is created, deleted, or failed. There is no
// "creating" state a client can observe, because the record enters the registry
// only once the disk is complete.
type SnapshotStatus string

const (
	SnapshotStatusCreated SnapshotStatus = "created"
	SnapshotStatusDeleted SnapshotStatus = "deleted"
	SnapshotStatusFailed  SnapshotStatus = "failed"
)

// Snapshot is one explicit snapshot: a sandbox's preserved disk copied out under
// its own id, restorable any number of times, deleted on request.
//
// It is a RECORD, not an aggregate: nothing here can transition, and the only
// mutation is MarkDeleted. That is deliberate — a snapshot is immutable data, and
// giving it a state machine would suggest operations the API does not have.
type Snapshot struct {
	ID string
	// SourceSessionID is the WIRE session id the snapshot was taken from, and
	// SourceSandboxID the sandbox underneath it. Both are kept because the SDK
	// reports the session and an operator debugs with the name.
	SourceSessionID string
	SourceSandboxID string
	// Region is the region the snapshot is reported in. It is a RECORDED value,
	// not a decision: this backend runs one deployment, so the row is whatever
	// the request carried.
	Region string
	// Image is the image reference the source sandbox booted, so a sandbox
	// created from this snapshot materialises the same image for its image
	// config and boot paths.
	Image string
	// SizeBytes is the captured rootfs's size, read from the store.
	SizeBytes int64
	CreatedAt time.Time
	UpdatedAt time.Time
	// ExpiresAt is the retention deadline, zero when the request set none. The
	// sweep that acts on it is not part of this step.
	ExpiresAt time.Time
	// CreationMethod is how the snapshot came to be. This backend has exactly
	// one path ("snapshot"), and the field is carried because the SDK's schema
	// has it.
	CreationMethod string
	// ParentID is the snapshot a fork was taken from; empty when none.
	ParentID string
	Status   SnapshotStatus
}

// SnapshotMetadata is the manifest the service writes beside a snapshot's disk
// (meta.json). The SnapshotStore treats it as opaque bytes: the schema is this
// package's, and a store that decoded it would be a second reader of a document
// it does not own.
type SnapshotMetadata struct {
	ID              string         `json:"id"`
	SourceSessionID string         `json:"sourceSessionId"`
	SourceSandboxID string         `json:"sourceSandboxId"`
	Region          string         `json:"region,omitempty"`
	Image           string         `json:"image"`
	SizeBytes       int64          `json:"sizeBytes"`
	CreatedAt       time.Time      `json:"createdAt"`
	ExpiresAt       *time.Time     `json:"expiresAt,omitempty"`
	CreationMethod  string         `json:"creationMethod,omitempty"`
	ParentID        string         `json:"parentId,omitempty"`
	Status          SnapshotStatus `json:"status"`
}

// creationMethodSnapshot is the only creation path this backend has.
const creationMethodSnapshot = "snapshot"

// SnapshotRegistry is the in-process record of the explicit snapshots that exist.
//
// It is the AUTHORITY on whether an id names a snapshot a client may see: the
// store answers "is there a disk", the registry answers "may this id be named".
// A deleted record is retained as DELETED rather than removed, so the delete
// response can describe what it deleted and a second delete can answer
// ErrSnapshotNotFound from the same table instead of from a missing directory.
//
// Every method takes the mutex: a snapshot session, a delete and a
// create-from-snapshot run on different requests and may be concurrent.
type SnapshotRegistry struct {
	mu   sync.RWMutex
	byID map[string]Snapshot
}

// NewSnapshotRegistry returns an empty registry.
func NewSnapshotRegistry() *SnapshotRegistry {
	return &SnapshotRegistry{byID: map[string]Snapshot{}}
}

// Put stores s under its id, overwriting any previous record. A value, not a
// pointer: the map is the shared state and a caller holding a reference to a
// stored struct could mutate the table without the lock.
func (r *SnapshotRegistry) Put(s Snapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byID[s.ID] = s
}

// Get returns a created snapshot. A missing or deleted one is
// ErrSnapshotNotFound: a client is never handed a record the disk behind it no
// longer matches.
func (r *SnapshotRegistry) Get(id string) (Snapshot, error) {
	s, ok := r.get(id)
	if !ok || s.Status != SnapshotStatusCreated {
		return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	return s, nil
}

// GetIncludingDeleted returns any record, deleted or not. It is the delete
// response's reader: the answer to "what did I just delete" has to include the
// record that was just marked.
func (r *SnapshotRegistry) GetIncludingDeleted(id string) (Snapshot, error) {
	s, ok := r.get(id)
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	return s, nil
}

func (r *SnapshotRegistry) get(id string) (Snapshot, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.byID[id]
	return s, ok
}

// List returns the created snapshots in ID order.
//
// Sorted by id rather than by insertion: the list response must be stable across
// calls and across map iteration, and an insertion order would need a sequence
// nobody reads.
func (r *SnapshotRegistry) List() ([]Snapshot, error) {
	r.mu.RLock()
	out := make([]Snapshot, 0, len(r.byID))
	for _, s := range r.byID {
		if s.Status == SnapshotStatusCreated {
			out = append(out, s)
		}
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Live returns the ids of the created snapshots, in the same order List uses. It
// is what a caller that only needs NAMES — a sweep's keep set — should read.
func (r *SnapshotRegistry) Live() ([]string, error) {
	all, err := r.List()
	if err != nil {
		return nil, err
	}
	out := make([]string, len(all))
	for i, s := range all {
		out[i] = s.ID
	}
	return out, nil
}

// MarkDeleted moves id to the deleted status and returns the record as it now
// stands. A missing id is ErrSnapshotNotFound.
func (r *SnapshotRegistry) MarkDeleted(id string) (Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byID[id]
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	s.Status = SnapshotStatusDeleted
	s.UpdatedAt = time.Now().UTC()
	r.byID[id] = s
	return s, nil
}

// SnapshotCommand is a request to snapshot one running session.
type SnapshotCommand struct {
	// SessionID is the WIRE session id ("sess_<sandbox>[_<epoch>]"), because
	// the route is session-scoped. A stale epoch is ErrSandboxStopped, the
	// resume signal, not a snapshot of the boot that replaced it.
	SessionID string
	// Expiration is the retention in MILLISECONDS, zero when the request set
	// none. It becomes Snapshot.ExpiresAt; nothing acts on it yet.
	Expiration int64
	// Region is recorded on the snapshot. It is not a placement decision: this
	// backend runs one deployment.
	Region string
}

// maxExpirationMS is the largest retention a request may name, in milliseconds:
// ten years.
//
// The lower bound is what matters for correctness — milliseconds become a
// time.Duration by multiplying by 1e6, so anything above MaxInt64/1e6 (~292
// years) wraps and names a deadline in the PAST. The horizon is set well below
// that so the rule a client reads is a retention rule, not an integer rule; the
// overflow test pins the ceiling it must stay under.
const maxExpirationMS int64 = 10 * 365 * 24 * 60 * 60 * 1000

// validateExpiration refuses a retention this backend cannot honour, before any
// side effect. Negative is a deadline that already passed; above the horizon is
// either a typo or a value whose unit conversion would wrap.
func validateExpiration(ms int64) error {
	switch {
	case ms < 0:
		return fmt.Errorf("%w: %d ms is negative", domain.ErrInvalidExpiration, ms)
	case ms > maxExpirationMS:
		return fmt.Errorf("%w: %d ms exceeds the %d ms (10 year) horizon",
			domain.ErrInvalidExpiration, ms, maxExpirationMS)
	}
	return nil
}

// SnapshotResult is what a snapshot session produced: the sandbox it stopped and
// the snapshot it captured.
type SnapshotResult struct {
	Sandbox  *domain.Sandbox
	Snapshot Snapshot
}

// SnapshotService captures, reads and deletes explicit snapshots.
//
// The lock ordering it obeys, and the only one anything in this package takes:
//
//	snapshot lock ("snapshot:<snapshotID>") → sandbox lock (<sandboxID>)
//
// DeleteSnapshot holds the snapshot lock for the whole delete and then takes each
// referencing sandbox's lock to clear the reference. SnapshotSession takes only
// the sandbox lock and touches the registry (which has its own mutex and takes no
// app lock).
//
// CreateSandbox's FROM-SNAPSHOT path takes the snapshot lock too, and takes it
// BEFORE the new sandbox's lock, so it obeys the same order: it resolves the
// record, restores the disk and records the reference under the snapshot lock,
// and only then holds both. Taking them the other way (sandbox first, snapshot
// second) would deadlock against a delete that is clearing this sandbox's
// reference. An image-only create takes no snapshot lock at all: it names no
// snapshot to be deleted.
//
// The consequence is the invariant this table enforces: a delete and a
// create-from-the-same-snapshot are SERIALIZED. Either the create restores a disk
// that exists and the delete then clears the reference it recorded, or the delete
// wins and the create answers ErrSnapshotNotFound with no side effect — never a
// restore against a RemoveAll'd tree, and never a dangling currentSnapshotId.
type SnapshotService struct {
	deps Deps
	repo *Repo
}

// NewSnapshotService wires the service against deps and repo.
//
// It panics when deps.validate() fails, like every other use case constructor.
// Deps.validate() rejects a nil Snapshots store or a nil Registry, and the
// registry is a POINTER precisely so the service and create-from-snapshot share
// one table.
func NewSnapshotService(deps Deps, repo *Repo) *SnapshotService {
	if err := deps.validate(); err != nil {
		panic(err)
	}
	return &SnapshotService{deps: deps, repo: repo}
}

// snapshotLockKey namespaces a snapshot id in the shared lock table.
//
// The colon is what makes this safe: sandbox and snapshot ids are both
// [A-Za-z0-9.-], so a bare snapshot id could name a sandbox and the two
// operations would serialize on one lock while each believed it was alone. ':' is
// not in either alphabet, so a key of this form can never be a sandbox id.
func snapshotLockKey(snapshotID string) string { return "snapshot:" + snapshotID }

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
//   - Pending, Booting: domain.ErrNotReady.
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
func (u *SnapshotService) SnapshotSession(ctx context.Context, cmd SnapshotCommand) (SnapshotResult, error) {
	sandboxID, epoch, ok := domain.ParseSessionID(cmd.SessionID)
	if !ok {
		return SnapshotResult{}, fmt.Errorf("%w: %q is not a session id", domain.ErrSandboxNotFound, cmd.SessionID)
	}
	if err := validateExpiration(cmd.Expiration); err != nil {
		return SnapshotResult{}, err
	}
	if _, err := u.repo.Get(sandboxID); err != nil {
		return SnapshotResult{}, err
	}

	release, err := u.deps.Locks.Acquire(ctx, sandboxID)
	if err != nil {
		return SnapshotResult{}, err
	}
	defer release()

	// RE-READ under the lock: the epoch or the state may have moved while this
	// waited behind a stop or a resume.
	sb, err := u.repo.Get(sandboxID)
	if err != nil {
		return SnapshotResult{}, err
	}
	if sb.CurrentSessionEpoch() != epoch {
		return SnapshotResult{}, fmt.Errorf("%w: session %q ended; sandbox %q is serving %q",
			ErrSandboxStopped, cmd.SessionID, sandboxID, sb.CurrentSessionID())
	}
	if err := snapshotRefusal(sb); err != nil {
		return SnapshotResult{}, err
	}
	return u.snapshotReady(ctx, sb, cmd)
}

// snapshotRefusal applies the state table. It returns nil only for Ready.
func snapshotRefusal(sb *domain.Sandbox) error {
	switch sb.State() {
	case domain.StateReady:
		return nil
	case domain.StateStopped:
		return fmt.Errorf("%w: sandbox %q is stopped; nothing is running to snapshot",
			ErrSandboxStopped, sb.ID())
	case domain.StateStopping:
		return fmt.Errorf("%w: sandbox %q is stopping", ErrSandboxStopping, sb.ID())
	case domain.StateSnapshotting:
		return fmt.Errorf("%w: sandbox %q is snapshotting", ErrSandboxSnapshotting, sb.ID())
	case domain.StateFailed:
		return fmt.Errorf("%w: sandbox %q failed and has no consistent disk to capture",
			ErrSandboxNotResumable, sb.ID())
	default:
		return fmt.Errorf("%w: sandbox %q is %v and never ran a session to snapshot",
			domain.ErrNotReady, sb.ID(), sb.State())
	}
}

// snapshotReady runs the capture for a Ready sandbox.
func (u *SnapshotService) snapshotReady(ctx context.Context, sb *domain.Sandbox, cmd SnapshotCommand) (SnapshotResult, error) {
	sandboxID := sb.ID()
	sessionID := sb.CurrentSessionID()
	if err := sb.Advance(domain.StateSnapshotting); err != nil {
		return SnapshotResult{}, err
	}
	tctx, cancel := teardown(ctx)
	defer cancel()

	stopper := &StopSandbox{deps: u.deps, repo: u.repo}
	machine, mErr := stopper.machineOf(sb)
	if mErr != nil {
		// Nothing was stopped, so nothing may be captured or discarded.
		stopper.detach(tctx, sb)
		_, err := u.settleFailed(sb, []error{fmt.Errorf("snapshot machine for %q: %w", sandboxID, mErr)})
		return SnapshotResult{}, err
	}

	stopper.sync(ctx, sandboxID, machine)

	if machine != nil {
		if err := u.deps.Runtime.Stop(tctx, machine); err != nil {
			// The VMM may still hold the disk: capture nothing, discard nothing.
			stopper.detach(tctx, sb)
			_, err := u.settleFailed(sb, []error{
				fmt.Errorf("stop machine for %q: %w: %w", sandboxID, err, ErrProcessSurvived),
			})
			return SnapshotResult{}, err
		}
		u.deps.Machines.Drop(machine.Ref())
		sb.SetMachineRef(0)
	}

	var errs []error
	if att := sb.Attachment(); att != nil {
		if err := u.deps.Network.Detach(tctx, *att); err != nil {
			errs = append(errs, fmt.Errorf("detach network for %q: %w", sandboxID, err))
		} else {
			stopper.clearAttachment(sb)
		}
	}

	if _, err := u.deps.Artifacts.Preserve(tctx, sandboxID); err != nil {
		errs = append(errs, fmt.Errorf("preserve writable for %q: %w", sandboxID, err))
		sb.SetWritablePreserved(false)
		_, jerr := u.settleFailed(sb, errs)
		return SnapshotResult{}, jerr
	}
	sb.SetWritablePreserved(true)
	if len(errs) > 0 {
		// The VM is dead, so the disk is the sandbox's state: it is preserved
		// and the sandbox is Failed, not diskless. A retry can capture it.
		_, jerr := u.settleFailed(sb, errs)
		return SnapshotResult{}, jerr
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
	snap := Snapshot{
		ID:              snapshotID,
		SourceSessionID: sessionID,
		SourceSandboxID: sandboxID,
		Region:          cmd.Region,
		Image:           sb.Image().String(),
		CreatedAt:       now,
		UpdatedAt:       now,
		CreationMethod:  creationMethodSnapshot,
		Status:          SnapshotStatusCreated,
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
		return SnapshotResult{}, errors.Join(encodeErr, setErr)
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
		return SnapshotResult{}, errors.Join(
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
	if err := sb.SettleStop(snapshotID, snap.CreatedAt, domain.StopReasonSnapshot, true); err != nil {
		// The registry keeps the record — its disk exists and is complete, and a
		// client may restore it — but the sandbox is not Stopped, so it is Failed
		// rather than reported as parked.
		_, jerr := u.settleFailed(sb, []error{err})
		return SnapshotResult{}, jerr
	}

	return SnapshotResult{Sandbox: sb, Snapshot: snap}, nil
}

// snapshotMetadataFor renders a Snapshot as the JSON written beside its disk.
func snapshotMetadataFor(s Snapshot) SnapshotMetadata {
	m := SnapshotMetadata{
		ID:              s.ID,
		SourceSessionID: s.SourceSessionID,
		SourceSandboxID: s.SourceSandboxID,
		Region:          s.Region,
		Image:           s.Image,
		SizeBytes:       s.SizeBytes,
		CreatedAt:       s.CreatedAt,
		CreationMethod:  s.CreationMethod,
		ParentID:        s.ParentID,
		Status:          s.Status,
	}
	if !s.ExpiresAt.IsZero() {
		t := s.ExpiresAt
		m.ExpiresAt = &t
	}
	return m
}

// GetSnapshot returns one created snapshot, or ErrSnapshotNotFound.
func (u *SnapshotService) GetSnapshot(_ context.Context, id string) (Snapshot, error) {
	return u.deps.Registry.Get(id)
}

// ListSnapshots returns the created snapshots, in id order.
func (u *SnapshotService) ListSnapshots(_ context.Context) ([]Snapshot, error) {
	return u.deps.Registry.List()
}

// DeleteSnapshot removes a snapshot and every reference to it.
//
// The snapshot lock is taken FIRST and the sandbox locks after it, which is the
// one order this package takes (see SnapshotService). The alternative — clearing
// references first, then deleting — would leave a window in which a create reads
// a live record for a disk that is about to go.
//
// Deleting an explicit snapshot does NOT break a resume of the sandbox it came
// from: resume boots the sandbox's OWN preserved disk (sandboxes/<id>/
// snapshot.ext4), and the explicit snapshot is a separate copy under
// snapshots/<id>/. The reference is cleared because it would otherwise describe a
// disk a client can no longer fetch.
//
// A second delete names a snapshot that is gone: ErrSnapshotNotFound.
func (u *SnapshotService) DeleteSnapshot(ctx context.Context, id string) (Snapshot, error) {
	release, err := u.deps.Locks.Acquire(ctx, snapshotLockKey(id))
	if err != nil {
		return Snapshot{}, err
	}
	defer release()

	// The registry is the authority: already deleted and never created are the
	// same answer.
	if _, err := u.deps.Registry.Get(id); err != nil {
		return Snapshot{}, err
	}

	if err := u.deps.Snapshots.Delete(ctx, id); err != nil {
		// The record survives, so the delete can be retried: reporting the
		// snapshot deleted while its disk remains would be a lie a client cannot
		// see through.
		return Snapshot{}, fmt.Errorf("delete snapshot %q: %w", id, err)
	}
	deleted, err := u.deps.Registry.MarkDeleted(id)
	if err != nil {
		return Snapshot{}, err
	}

	u.clearReferences(ctx, id)
	return deleted, nil
}

// clearReferences forgets id on every sandbox that names it, under that
// sandbox's lock.
//
// The sandbox is re-read under its lock and the reference is only cleared if it
// still NAMES id: a sandbox that resumed (or was snapshotted again) while this
// waited has a different current snapshot, and clearing that one would describe a
// disk that does exist.
//
// ForgetSnapshot, not ClearSnapshot: it also clears stopReason when that reason is
// the snapshot's, in the same critical section. Without it a deleted snapshot left
// the session rendering stopReason "snapshot" and a stoppedAt with no snapshot id
// — a capture that no longer exists. The preserved disk is untouched, so the
// sandbox still resumes.
//
// A sandbox lock that cannot be taken (the request ended) is skipped: the
// reference to a deleted snapshot is stale mainly for rendering, and failing the
// delete the client asked for over a lock it cannot get would be worse than
// leaving one sandbox briefly naming a gone id. The skip is logged when a logger
// is wired.
func (u *SnapshotService) clearReferences(ctx context.Context, id string) {
	for _, sandboxID := range u.repo.IDs() {
		release, err := u.deps.Locks.Acquire(ctx, sandboxID)
		if err != nil {
			if u.deps.Logf != nil {
				u.deps.Logf("delete snapshot %q: could not clear the reference on %q (%v)",
					id, sandboxID, err)
			}
			continue
		}
		sb, gerr := u.repo.Get(sandboxID)
		if gerr == nil && sb.CurrentSnapshotID() == id {
			sb.ForgetSnapshot()
		}
		release()
	}
}

// settleFailed moves the sandbox to Failed and joins every reason, the same rule
// the stop path uses — including ErrSandboxFailed, so the HTTP layer can render
// the failure as "exists, not bootable, clean it up by stopping it" rather than a
// server bug.
func (u *SnapshotService) settleFailed(sb *domain.Sandbox, errs []error) (*domain.Sandbox, error) {
	errs = append(errs, fmt.Errorf("%w: %q will be cleaned up by stopping it again", ErrSandboxFailed, sb.ID()))
	if err := sb.Advance(domain.StateFailed); err != nil {
		errs = append(errs, err)
	}
	return sb, errors.Join(errs...)
}

// LiveSnapshotIDs is the keep set of a sweep: the created snapshots' ids.
//
// It is a function over the registry rather than a method on the service so the
// sweep wiring (cmd/aiboxd) can name the same question without holding a service,
// and so the answer cannot drift from the list route: both read Live().
func LiveSnapshotIDs(r *SnapshotRegistry) ([]string, error) { return r.Live() }
