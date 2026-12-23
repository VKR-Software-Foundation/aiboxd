package artifacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"aiboxd/internal/adapters/outbound/artifacts/disk"
	"aiboxd/internal/adapters/outbound/artifacts/ingest"
	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/adapters/outbound/artifacts/runner"
	"aiboxd/internal/adapters/outbound/artifacts/snapshots"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"

	"github.com/moby/sys/userns"
)

// InGuestWorkingDir is the directory this backend advertises as a session's
// default cwd. It is re-exported from ingest because the facade is the import
// path every caller already has; the definition lives once, in ingest, as an
// alias of kernel.DefaultWorkingDir (see that constant's comment for why).
const InGuestWorkingDir = ingest.InGuestWorkingDir

// The error re-exports keep the facade a facade: a caller that imported this
// package before the split still names the same identifiers, and the value is
// defined once in the subpackage that owns it.
var (
	// ErrReflinkUnsupported is returned when the filesystem cannot reflink.
	ErrReflinkUnsupported = disk.ErrReflinkUnsupported
	// ErrDeviceNodeInImage is the refusal for an image carrying a device node.
	ErrDeviceNodeInImage = ingest.ErrDeviceNodeInImage
)

// Config is the adapter's wiring.
type Config struct {
	// Root is the directory artifacts are cached under. Required.
	Root string
	// KernelPath is the guest kernel the runtime boots with, from the
	// deployment's -kernel. Required: the store is what reports the host paths
	// the runtime boots from (sandbox.Artifact.KernelPath), and an OCI image
	// carries no kernel, so no later stage can supply it.
	KernelPath string
	// GuestRootFSPath is the kata guest root filesystem, from the deployment's
	// -rootfs. Required, and NOT the image's filesystem: the guest boots this as
	// vda and mounts the image's ext4 (ImagePath) as vdb.
	GuestRootFSPath string
	// SizeBytes is the ext4 artifact size to start from. Zero means
	// ingest.DefaultSizeBytes; the packer grows it on ENOSPC up to
	// ingest.MaxSizeBytes.
	SizeBytes int64
	// Resolvers are the nameservers written into the container's
	// /etc/resolv.conf inside every artifact this store builds. They are the
	// SAME list the composition root resolved once and hands to
	// GuestSpec.DNS (composition/wiring, domain/sandbox/usecase/provision.go:guestSpec), not a second spelling: one
	// decision, two consumers.
	//
	// Empty means "write no file". The real backend cannot supply an empty list
	// (dnsServerList is an error when nothing usable remains), so this is the
	// zero value a test or a caller with no resolver arrives at — and writing an
	// empty file there would shadow a valid image file.
	Resolvers []string
	// Source supplies image configs and layers. Defaults to a registry source
	// over HTTP.
	Source registry.Puller
	// Run executes external commands (mkfs.ext4, cp). Defaults to runner.Exec.
	// A test substitutes it to assert argv.
	Run runner.Runner
	// InUserNS reports whether the process runs in a user namespace. Defaults
	// to userns.RunningInUserNS. It is injected because archive.Apply's own
	// check is silent (see ingest.ApplyLayers).
	InUserNS func() bool
	// UserGroupPolicy decides the gid for an image whose User names only a uid.
	// It is the SAME policy app and kata use (image.ImageConfig.UserIDs), so
	// the directory's owner and the container's process user cannot disagree.
	// Zero value is kernel.DefaultUserGroupPolicy.
	UserGroupPolicy kernel.UserGroupPolicy
	// Strip is the sanitiser run on the finished tree before it is packed.
	// Defaults to ingest.StripPrivilegedMetadata. A test injects a refusal to
	// observe that a failed sanitise publishes nothing.
	Strip func(tree string) error
}

// Store is the production sandbox.ArtifactStore.
type Store struct {
	root      string
	kernel    string
	guestFS   string
	sizeBytes int64
	source    registry.Puller
	run       runner.Runner
	// cloner is the reflink step Writable uses. It shares run, so the argv
	// assertion a test makes through Config.Run also covers the clone.
	cloner *disk.Cloner
	// runInUserNS is the injected predicate. Named for what it answers rather
	// than for its default, because the whole point is that it is testable.
	runInUserNS func() bool
	// userGroupPolicy resolves an image's User to a uid/gid for the directory
	// the artifact must carry. Same semantics as the container spec's.
	userGroupPolicy kernel.UserGroupPolicy
	// resolvers are written into the container's /etc/resolv.conf. Copied
	// from Config, so a caller mutating its slice cannot change what a later
	// build writes.
	resolvers []string
	// strip is the sanitiser step build calls on the finished tree, before it
	// is packed. Config.Strip injects a refusal so a test can observe that a
	// failed sanitise publishes nothing (TestIngestRefusesCharDeviceThroughTheBuild):
	// no device node can be created on a host whose SELinux is Enforcing, so the
	// build's failure handling would otherwise be untestable here. Production
	// always uses ingest.StripPrivilegedMetadata.
	strip func(tree string) error

	mu    sync.Mutex
	cache map[string]*entry
}

// entry is one cached artifact. The mutex guards it; the artifact is handed out
// by value and its ImageConfig slices are copied so a caller cannot mutate the
// cached entry.
type entry struct {
	artifact sandbox.Artifact
	err      error
	done     chan struct{}
}

// New builds a store. It does not touch the filesystem beyond creating Root.
//
// KernelPath and GuestRootFSPath are rejected when empty, by name, for the same
// reason options/assets' RequireAsset rejects an empty flag: the alternative is a
// store that runs perfectly until the first create, which then fails inside the
// VMM spec with "no kernel path" — a message that names neither the flag nor the
// file it was supposed to come from.
func New(cfg Config) (*Store, error) {
	if cfg.Root == "" {
		return nil, errors.New("artifacts: Config.Root is required")
	}
	if cfg.KernelPath == "" {
		return nil, errors.New("artifacts: Config.KernelPath is required (the guest kernel, from -kernel)")
	}
	if cfg.GuestRootFSPath == "" {
		return nil, errors.New("artifacts: Config.GuestRootFSPath is required (the kata guest rootfs, from -rootfs)")
	}
	if err := os.MkdirAll(cfg.Root, 0o755); err != nil {
		return nil, fmt.Errorf("artifacts: create root %s: %w", cfg.Root, err)
	}
	s := &Store{
		root:            cfg.Root,
		kernel:          cfg.KernelPath,
		guestFS:         cfg.GuestRootFSPath,
		sizeBytes:       cfg.SizeBytes,
		source:          cfg.Source,
		run:             cfg.Run,
		runInUserNS:     cfg.InUserNS,
		userGroupPolicy: cfg.UserGroupPolicy,
		resolvers:       append([]string(nil), cfg.Resolvers...),
		cache:           make(map[string]*entry),
	}
	if s.sizeBytes == 0 {
		s.sizeBytes = ingest.DefaultSizeBytes
	}
	if s.source == nil {
		s.source = registry.NewSource()
	}
	if s.run == nil {
		s.run = runner.Exec
	}
	// The production sanitiser. A nil field is NOT tolerated: a store that
	// silently skipped the strip would cache privileged metadata, which is the
	// defect this step exists to prevent.
	s.strip = cfg.Strip
	if s.strip == nil {
		s.strip = ingest.StripPrivilegedMetadata
	}
	// Constructed FROM s.run, so the clone and the pack are observed by the same
	// seam: a test that swaps the runner sees both mkfs.ext4 and cp argv.
	s.cloner = disk.NewCloner(s.run)
	if s.runInUserNS == nil {
		// The real predicate. Production must never default to "not in a
		// user namespace": that would make the drop silent again.
		s.runInUserNS = userns.RunningInUserNS
	}
	return s, nil
}

var _ sandbox.ArtifactStore = (*Store)(nil)

// InUserNS reports whether the store's injected predicate says this process
// runs in a user namespace. It observes the default New wires for Config.InUserNS.
func (s *Store) InUserNS() bool { return s.runInUserNS() }

// buildTimeout bounds a shared build after it is detached from the first
// caller's cancellation, so a stuck pull cannot leak the entry forever.
const buildTimeout = 30 * time.Minute

// Materialize returns the cached artifact for ref, building it on first use.
//
// Concurrent callers for the same ref share one build: the first inserts an
// entry and others wait on it, so a burst of sandboxes from one image does not
// flatten it N times. The shared build is detached from the first caller's
// cancellation and bounded by buildTimeout: a cancelled caller returns its own
// context error without failing the other waiters or evicting the entry.
func (s *Store) Materialize(ctx context.Context, ref image.ImageRef) (sandbox.Artifact, error) {
	key := cacheKey(ref)

	s.mu.Lock()
	if e, ok := s.cache[key]; ok {
		s.mu.Unlock()
		return waitArtifact(ctx, e)
	}
	e := &entry{done: make(chan struct{})}
	s.cache[key] = e
	s.mu.Unlock()

	buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), buildTimeout)
	go func() {
		defer cancel()
		e.artifact, e.err = s.build(buildCtx, ref)
		if e.err != nil {
			// A failed build must not poison the cache: the next caller retries.
			s.mu.Lock()
			delete(s.cache, key)
			s.mu.Unlock()
		}
		close(e.done)
	}()
	return waitArtifact(ctx, e)
}

// waitArtifact waits for e's build or the caller's own cancellation. It copies
// the cached config so a caller cannot mutate the shared entry.
func waitArtifact(ctx context.Context, e *entry) (sandbox.Artifact, error) {
	select {
	case <-e.done:
		art := e.artifact
		art.ImageConfig = copyConfig(e.artifact.ImageConfig)
		return art, e.err
	case <-ctx.Done():
		return sandbox.Artifact{}, ctx.Err()
	}
}

// Writable mints one sandbox's writable disk from art. See disk.Writable.
func (s *Store) Writable(ctx context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	return disk.Writable(ctx, s.root, s.cloner, art, sandboxID)
}

// Discard removes the writable Writable created for sandboxID. See disk.Discard.
func (s *Store) Discard(ctx context.Context, sandboxID string) error {
	return disk.Discard(ctx, s.root, sandboxID)
}

// Purge removes the whole sandboxes/<id> directory, including a preserved disk.
// See disk.Purge.
func (s *Store) Purge(ctx context.Context, sandboxID string) error {
	return disk.Purge(ctx, s.root, sandboxID)
}

// Preserve renames sandboxID's writable to its preserved disk. See
// snapshots.Preserve.
func (s *Store) Preserve(ctx context.Context, sandboxID string) (int64, error) {
	return snapshots.Preserve(ctx, s.root, sandboxID)
}

// Reopen reflinks sandboxID's preserved disk back to a fresh writable. See
// snapshots.Reopen.
func (s *Store) Reopen(ctx context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	return snapshots.Reopen(ctx, s.root, s.cloner, art, sandboxID)
}

// ClonePreserved reflinks sourceSandboxID's preserved disk to a fresh writable
// for destSandboxID. See snapshots.ClonePreserved.
func (s *Store) ClonePreserved(ctx context.Context, art sandbox.Artifact, sourceSandboxID, destSandboxID string) (sandbox.Artifact, error) {
	return snapshots.ClonePreserved(ctx, s.root, s.cloner, art, sourceSandboxID, destSandboxID)
}

// DiscardWritable removes only sandboxID's writable. See
// snapshots.DiscardWritable.
func (s *Store) DiscardWritable(ctx context.Context, sandboxID string) error {
	return snapshots.DiscardWritable(ctx, s.root, sandboxID)
}

// SweepTransient removes sandbox- and snapshot-tree entries no live set owns.
// See snapshots.SweepTransient.
func (s *Store) SweepTransient(ctx context.Context, liveSandboxes, liveSnapshots []string) (int, error) {
	return snapshots.SweepTransient(ctx, s.root, liveSandboxes, liveSnapshots)
}

// Create reflinks sandboxID's preserved disk into snapshots/<snapshotID>/ and
// writes the manifest beside it. See snapshots.Create.
func (s *Store) Create(ctx context.Context, snapshotID, sandboxID string, meta []byte) (int64, error) {
	return snapshots.Create(ctx, s.root, s.cloner, snapshotID, sandboxID, meta)
}

// Restore reflinks a snapshot's rootfs to a new sandbox's writable. See
// snapshots.Restore.
func (s *Store) Restore(ctx context.Context, snapshotID, sandboxID string) (string, error) {
	return snapshots.Restore(ctx, s.root, s.cloner, snapshotID, sandboxID)
}

// Delete removes snapshots/<snapshotID> wholesale. See snapshots.Delete.
func (s *Store) Delete(ctx context.Context, snapshotID string) error {
	return snapshots.Delete(ctx, s.root, snapshotID)
}

// cacheKey is the artifact's identity. Architecture is NOT part of it: the
// port's key is the image ref (domain/sandbox/ports/artifact.go Materialize documents "cached
// by ref"), and this adapter resolves the host architecture when pulling, so
// one ref yields one artifact per store root.
func cacheKey(ref image.ImageRef) string { return ref.String() }

func copyConfig(c image.ImageConfig) image.ImageConfig {
	out := c
	out.Entrypoint = append([]string(nil), c.Entrypoint...)
	out.Cmd = append([]string(nil), c.Cmd...)
	out.Env = append([]string(nil), c.Env...)
	if c.Labels != nil {
		out.Labels = make(map[string]string, len(c.Labels))
		for k, v := range c.Labels {
			out.Labels[k] = v
		}
	}
	return out
}

// Release is a no-op beyond reporting: artifacts are cached per ref and, as
// sandbox.ArtifactStore documents, create calls Release only on its compensation
// path for artifacts it materialised during a FAILED create. The artifact
// outlives the VM, so a successful create never reaches here and the cache is
// deliberately kept. Dropping it on a failed create would re-flatten a 1.3 s
// pull for the next sandbox using the same image.
func (s *Store) Release(_ context.Context, _ image.ImageRef) error { return nil }
