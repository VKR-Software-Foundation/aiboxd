package ports

import (
	"context"

	"aiboxd/internal/shared/image"
)

// Artifact is one materialised image artifact.
type Artifact struct {
	// Ref is the image the artifact was built from, echoed for tracing.
	Ref image.ImageRef
	// KernelPath is a host path the runtime boots from: the guest kernel, from
	// the deployment's -kernel. An OCI image carries no kernel blob, so this
	// cannot be derived from Ref; a store that does not know it reports "".
	KernelPath string
	// RootFSPath is the host path to the guest root filesystem, i.e. the kata
	// guest image (vda) from the deployment's -rootfs. It is NOT the image's
	// filesystem: see ImagePath.
	RootFSPath string
	// ImagePath is the host path to the filesystem built from the OCI image —
	// the ext4 that becomes a sandbox's writable drive (vdb), and therefore the
	// clone source for Writable. It is empty for a store that holds no image.
	ImagePath string
	// WritablePath is the per-sandbox writable filesystem cloned from ImagePath.
	// It is set only by ArtifactStore.Writable: Materialize is cached per ref and
	// its result is shared, so a per-sandbox path cannot be minted there. Empty
	// means the sandbox boots with no writable drive.
	WritablePath string
	// ImageConfig is the config blob read from the image during
	// Materialize: the User, Env, WorkingDir, Entrypoint and Cmd the image
	// declares. It is here because the image config is only reachable while
	// pulling, and the create path builds the container spec from it
	// (image.ImageConfig, GuestSpec). The zero value means the store
	// did not read one, which is what a store that never pulls reports.
	ImageConfig image.ImageConfig
}

// ArtifactStore turns an image reference into bootable host paths.
type ArtifactStore interface {
	// Materialize returns bootable artifacts for ref. Implementations may
	// cache by ref; the caller must not mutate the returned paths per
	// sandbox. The returned WritablePath is always empty: it is per-sandbox,
	// and Materialize's result is the shared cached one.
	Materialize(ctx context.Context, ref image.ImageRef) (Artifact, error)
	// Writable mints a per-sandbox writable filesystem from art's image and
	// returns the artifact with WritablePath set. Materialize's result is shared
	// and cached, so the writable cannot be minted there.
	//
	// It is a separate call because the writable is the one artifact that is NOT
	// shareable: two sandboxes mounting one ext4 read-write would see each
	// other's writes.
	Writable(ctx context.Context, art Artifact, sandboxID string) (Artifact, error)
	// Preserve stops a sandbox's writable from being a writable: it atomically
	// renames <cache-dir>/sandboxes/<id>/artifact.ext4 to the same directory's
	// snapshot.ext4 and returns the preserved file's size.
	//
	// ANY existing snapshot.ext4 under that directory is REPLACED. A snapshot is
	// the unit a sandbox is later resumed from, and two generations with one name
	// would make "which disk am I resuming" depend on which file a rename left
	// behind; the newest preserve wins, and the caller owns that decision.
	//
	// A missing artifact.ext4 is an ERROR, not a success: the caller has just
	// stopped a sandbox on the strength of this call, and reporting a snapshot
	// that was never taken is a resume that fails later, at boot, naming a path
	// instead of the preserve that skipped it.
	//
	// It is a RENAME rather than a copy or reflink for the same reason: after
	// Preserve there is no artifact.ext4, so the create-failure cleanup (Discard)
	// cannot later remove what was preserved, and the preserved disk costs
	// nothing.
	//
	// Like Writable, it is per sandbox, and the id must be a usable path
	// component.
	Preserve(ctx context.Context, sandboxID string) (int64, error)
	// Reopen mints a fresh writable for sandboxID from its PRESERVED disk: it
	// reflinks snapshot.ext4 to artifact.ext4 (the same Cloner seam Writable
	// uses) and returns art with WritablePath set to that artifact path.
	//
	// It does NOT consume, mutate or delete snapshot.ext4. The snapshot is the
	// durable copy, and a resume that ate it would make the second resume of the
	// same snapshot a missing-file error.
	//
	// art is the same materialised artifact Writable takes: it carries the boot
	// paths (kernel, guest rootfs) that a resumed sandbox still needs. Its
	// ImagePath is NOT the clone source here; the preserved disk is, because the
	// sandbox's own writes are what a resume preserves.
	//
	// A missing snapshot.ext4 is an error: cloning nothing would surface as a
	// VMM drive error naming neither the sandbox nor the preserve it skipped.
	// A filesystem that cannot reflink is reported as ErrReflinkUnsupported, as
	// for Writable.
	Reopen(ctx context.Context, art Artifact, sandboxID string) (Artifact, error)
	// ClonePreserved mints destSandboxID's writable from sourceSandboxID's
	// PRESERVED disk: it reflinks sandboxes/<source>/snapshot.ext4 to
	// sandboxes/<dest>/artifact.ext4 through the same Cloner seam Writable and
	// Reopen use, and returns art with WritablePath set to that artifact path.
	//
	// It is the fork disk primitive. The source's preserved disk is the SOURCE:
	// it is left in place and unmodified, so the source stays resumable and can
	// be forked again. The source's live artifact.ext4 is never a clone source.
	//
	// A missing source snapshot.ext4 is an error naming the missing preserved
	// disk; cloning nothing would surface as a VMM drive error naming neither
	// the source nor the preserve it skipped. A filesystem that cannot reflink
	// is reported as ErrReflinkUnsupported, as for Writable.
	ClonePreserved(ctx context.Context, art Artifact, sourceSandboxID, destSandboxID string) (Artifact, error)
	// DiscardWritable removes ONLY sandboxID's artifact.ext4, leaving a preserved
	// snapshot.ext4 in place. A missing writable is success.
	//
	// It is the RESUME-FAILURE cleanup: Reopen mints a fresh writable for a
	// sandbox that is being resumed, and a resume that fails before the guest is
	// provisioned must be able to remove that clone without touching the
	// preserved disk the next attempt will resume from.
	//
	// It is NOT Discard under another name. Discard removes the whole
	// sandboxes/<id> directory and is the CREATE-FAILURE cleanup only; calling it
	// on a preserved sandbox directory would delete the snapshot.
	DiscardWritable(ctx context.Context, sandboxID string) error
	// SweepTransient removes entries under the store's sandbox and snapshot trees
	// whose names are in neither liveSandboxes nor liveSnapshots, and returns how
	// many entries it removed. A missing subtree is success.
	//
	// The live sets are the caller's records — running sandboxes and existing
	// snapshots — and an entry absent from both is state no operation will ever
	// address again: a create that died between Writable and Provision, a
	// sandbox whose stop and snapshot both failed. Left in place it leaks its
	// disk for the life of the deployment.
	//
	// It NEVER touches the image cache. Cached images are keyed by ref, not by
	// sandbox and not by snapshot, so a live set cannot name them — a sweep that
	// enumerated the image tree would delete the cache on every start.
	SweepTransient(ctx context.Context, liveSandboxes, liveSnapshots []string) (int, error)
	// Discard removes the writable Writable created for sandboxID, i.e. the whole
	// sandboxes/<id> directory.
	//
	// It is the CREATE-FAILURE cleanup ONLY: it exists to unwind a create that
	// died after minting a writable. NEVER call it for a sandbox whose disk was
	// Preserved — the preserved snapshot lives in that same directory, and this
	// call removes it. Resume-failure cleanup is DiscardWritable. It is safe when
	// nothing was created. It is separate from Release because the writable is per
	// sandbox while Release is per ref, and a successful create never calls
	// Release.
	Discard(ctx context.Context, sandboxID string) error
	// Purge removes EVERYTHING the store holds for sandboxID: the whole
	// sandboxes/<id> directory, including a preserved snapshot.ext4.
	//
	// It is the DELETE-SANDBOX verb: the aggregate is going away, so both the
	// writable and the preserved disk must go with it. It is deliberately
	// distinct from Discard, which is the create-failure cleanup and MUST never
	// be called on a preserved sandbox; the delete path uses Purge for that
	// reason. It is safe when nothing was created, and it refuses an id that is
	// not a usable path component.
	Purge(ctx context.Context, sandboxID string) error
	// Release drops what Materialize acquired for ref. CreateSandbox calls it
	// only on its compensation path; it must be safe to call when nothing is
	// held.
	Release(ctx context.Context, ref image.ImageRef) error
}
