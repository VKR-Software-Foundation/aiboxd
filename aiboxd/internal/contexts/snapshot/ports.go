package snapshot

import "context"

// SnapshotStore is the EXPLICIT snapshot half of the artifact store: a sandbox's
// preserved disk copied out as an immutable snapshot the deployment retains,
// restored as a new sandbox's writable, and deleted on request.
//
// It is separate from sandbox.ArtifactStore because it answers a different
// question about a different lifecycle. ArtifactStore's Preserve/Reopen/Delete
// are the SANDBOX's own disk, addressed by the sandbox id and owned by stop and
// resume; an explicit snapshot outlives the sandbox that produced it, is addressed
// by its own id, and is never consumed. Keeping them apart is what lets the
// snapshot-scoped HTTP routes exist without every fake that implements the
// create/stop path growing three more methods.
//
// meta is OPAQUE to this port: the bytes are stored verbatim as meta.json beside
// the disk and are never parsed here. The schema (JSON) is this package's
// business, exactly as it is for the wire: a store that decoded the manifest would
// be a second reader of a document it does not own.
type SnapshotStore interface {
	// Create captures sandboxID's preserved disk as snapshotID and returns the
	// snapshot rootfs's size in bytes.
	//
	// The disk is REFLINKED (the same Cloner seam sandbox.ArtifactStore.Writable
	// uses) from the sandbox's own preserved snapshot, which is left in place: a
	// resume of the sandbox still boots from it. meta is written to a temporary
	// file and renamed into place only AFTER the rootfs is complete, so no reader
	// can see a manifest describing a disk that is still being copied.
	//
	// On ANY failure the snapshot directory is REMOVED: a partial snapshot would
	// be a name a client could restore, and restoring it would boot a truncated
	// filesystem.
	Create(ctx context.Context, snapshotID, sandboxID string, meta []byte) (int64, error)
	// Restore reflinks snapshotID's rootfs to sandboxID's writable and returns
	// that path.
	//
	// The snapshot is IMMUTABLE: it is never consumed, renamed or rewritten, so
	// two sandboxes can be created from one snapshot and the snapshot survives
	// both. A filesystem that cannot reflink is reported as the adapter's
	// reflink-unsupported sentinel, wrapped, so the caller can detect it with
	// errors.Is.
	Restore(ctx context.Context, snapshotID, sandboxID string) (string, error)
	// Delete removes snapshotID's whole subtree.
	//
	// A MISSING snapshot is success: a delete states that the name is gone, and a
	// name that is already gone satisfies it. This is deliberately different from
	// Get/Delete at the service layer, where the registry is the authority on
	// whether a snapshot exists and answers ErrSnapshotNotFound.
	Delete(ctx context.Context, snapshotID string) error
}
