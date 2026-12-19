// Package artifacts is the production ArtifactStore: it turns a domain.ImageRef
// into bootable host paths by pulling an OCI image, applying its layers into a
// directory rootfs, packing that tree into a raw ext4 artifact, caching the
// artifact by image ref, and cloning it per sandbox with a reflink.
//
// It is a port of the pipeline the project measured end to end in demo/:
// alpine:3.20 flattened in 1,431 ms (pull 1,320 / apply 28 / mkfs.ext4 -d 83)
// and 50 reflink clones of a 64 MiB artifact in 68 ms. The stage order is that
// pipeline's order and the external commands are the same ones:
//
//  1. pull   demo/cmd/ingest/main.go:243-257
//  2. apply  demo/cmd/ingest/main.go:284-302 (containerd archive.Apply, in order)
//  3. mkfs   demo/cmd/ingest/main.go:318-345 (mkfs.ext4 -d, raw, retry on ENOSPC)
//  4. cache  the demo caches nothing; the artifact is cached here by image ref
//  5. clone  demo/cmd/reflink/main.go:62 (cp --reflink=always)
//
// containerd appears here for pkg/archive only — a library that extracts a
// diff tar correctly (whiteouts, hardlinks, device nodes, xattrs, ownership).
// This package never imports containerd/v2/client, never starts a daemon and
// never touches the CRI or a containerd socket.
package artifacts

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"

	"github.com/containerd/containerd/v2/pkg/archive"
	"github.com/moby/sys/userns"
)

const (
	// defaultSizeBytes is the artifact the demo measured (64 MiB): large enough
	// for alpine:3.20, small enough that a clone is metadata.
	// demo/cmd/ingest/main.go:40 ("-size" default "64MiB").
	defaultSizeBytes = 64 << 20
	// maxSizeBytes bounds the mkfs retry loop, as the demo does
	// (demo/cmd/ingest/main.go:23, :339-341). A tree that does not fit in 1 GiB
	// is a bug or a far larger image, not something to keep doubling into.
	maxSizeBytes = 1 << 30
)

// InGuestWorkingDir is the directory this backend advertises as a session's
// default cwd, and therefore the directory every artifact must contain.
//
// It is an ALIAS of domain.DefaultWorkingDir, not a second constant. The value
// has to be the same one internal/adapters/httpapi serves as the session default
// (handlers_sandbox.go's defaultCwd), and the two adapters must not reference
// each other, so the value lives in domain and both name it. It used to be a
// literal here, which made two sources of truth: an edit to one would leave the
// served cwd naming a directory the image does not contain, and the SDK's
// default exec would then fail with ENOENT in the guest.
//
// The SDK sends this path for a command that names no cwd, and no OCI image
// contains it by convention, so ensureWorkingDir creates it in every artifact.
const InGuestWorkingDir = domain.DefaultWorkingDir

// imageSource fetches an image's config blob and its layer blobs in manifest
// order. It exists so the pipeline can be exercised without a registry: the
// production implementation is registrySource (pull.go), and tests supply a
// local fixture.
type imageSource interface {
	pull(ctx context.Context, ref domain.ImageRef) (domain.ImageConfig, []layerBlob, error)
}

// layerBlob is one layer, in manifest order, with its uncompressed tar bytes
// available lazily. Reading is deferred so a very large layer is read only when
// it is about to be applied, and read reports its own failure rather than
// returning a truncated stream that Apply would misread as a short layer.
type layerBlob struct {
	index int
	read  func() ([]byte, error)
}

// Config is the adapter's wiring.
type Config struct {
	// Root is the directory artifacts are cached under. Required.
	Root string
	// KernelPath is the guest kernel the runtime boots with, from the
	// deployment's -kernel. Required: the store is what reports the host paths
	// the runtime boots from (ports.Artifact.KernelPath), and an OCI image
	// carries no kernel, so no later stage can supply it.
	KernelPath string
	// GuestRootFSPath is the kata guest root filesystem, from the deployment's
	// -rootfs. Required, and NOT the image's filesystem: the guest boots this as
	// vda and mounts the image's ext4 (ImagePath) as vdb.
	GuestRootFSPath string
	// SizeBytes is the ext4 artifact size to start from, grown on ENOSPC when
	// zero (defaultSizeBytes).
	SizeBytes int64
	// Resolvers are the nameservers written into the container's
	// /etc/resolv.conf inside every artifact this store builds. They are the
	// SAME list the composition root resolved once and hands to
	// GuestSpec.DNS (main.go, app/create.go), not a second spelling: one
	// decision, two consumers.
	//
	// Empty means "write no file". The real backend cannot supply an empty list
	// (dnsServerList is an error when nothing usable remains), so this is the
	// zero value a test or a caller with no resolver arrives at — and writing an
	// empty file there would shadow a valid image file.
	Resolvers []string
	// Source supplies image configs and layers. Defaults to a registry source
	// over HTTP.
	Source imageSource
	// Run executes external commands (mkfs.ext4, cp). Defaults to execRunner.
	// A test substitutes it to assert argv.
	Run runner
	// InUserNS reports whether the process runs in a user namespace. Defaults
	// to userns.RunningInUserNS. It is injected because archive.Apply's own
	// check is silent (see applyLayers).
	InUserNS func() bool
	// UserGroupPolicy decides the gid for an image whose User names only a uid.
	// It is the SAME policy app and kata use (domain.ImageConfig.UserIDs), so
	// the directory's owner and the container's process user cannot disagree.
	// Zero value is domain.DefaultUserGroupPolicy.
	UserGroupPolicy domain.UserGroupPolicy
}

// Store is the production ports.ArtifactStore.
type Store struct {
	root      string
	kernel    string
	guestFS   string
	sizeBytes int64
	source    imageSource
	run       runner
	// cloner is the reflink step Writable uses. It shares run, so the argv
	// assertion a test makes through Config.Run also covers the clone.
	cloner *Cloner
	// runInUserNS is the injected predicate. Named for what it answers rather
	// than for its default, because the whole point is that it is testable.
	runInUserNS func() bool
	// userGroupPolicy resolves an image's User to a uid/gid for the directory
	// the artifact must carry. Same semantics as the container spec's.
	userGroupPolicy domain.UserGroupPolicy
	// resolvers are written into the container's /etc/resolv.conf. Copied
	// from Config, so a caller mutating its slice cannot change what a later
	// build writes.
	resolvers []string
	// strip is the sanitiser step build() calls on the finished tree, before it
	// is packed. It is a field so a test can inject a refusal and observe that a
	// failed sanitise publishes nothing (TestIngestRefusesCharDeviceThroughTheBuild):
	// no device node can be created on a host whose SELinux is Enforcing, so the
	// build's failure handling would otherwise be untestable here. Production
	// always uses StripPrivilegedMetadata.
	strip func(tree string) error

	mu    sync.Mutex
	cache map[string]*entry
}

// entry is one cached artifact. The mutex guards it; the artifact is handed out
// by value and its ImageConfig slices are copied so a caller cannot mutate the
// cached entry.
type entry struct {
	artifact ports.Artifact
	err      error
	done     chan struct{}
}

// New builds a store. It does not touch the filesystem beyond creating Root.
//
// KernelPath and GuestRootFSPath are rejected when empty, by name, for the same
// reason cmd/aiboxd's requireAsset rejects an empty flag: the alternative is a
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
		s.sizeBytes = defaultSizeBytes
	}
	if s.source == nil {
		s.source = newRegistrySource()
	}
	if s.run == nil {
		s.run = execRunner
	}
	// The production sanitiser. A nil field is NOT tolerated: a store that
	// silently skipped the strip would cache privileged metadata, which is the
	// defect this step exists to prevent.
	s.strip = StripPrivilegedMetadata
	// Constructed FROM s.run, so the clone and the pack are observed by the same
	// seam: a test that swaps the runner sees both mkfs.ext4 and cp argv.
	s.cloner = NewCloner(s.run)
	if s.runInUserNS == nil {
		// The real predicate. Production must never default to "not in a
		// user namespace": that would make the drop silent again.
		s.runInUserNS = userns.RunningInUserNS
	}
	return s, nil
}

var _ ports.ArtifactStore = (*Store)(nil)

// Materialize returns the cached artifact for ref, building it on first use.
//
// Concurrent callers for the same ref share one build: the first inserts an
// entry and others wait on it, so a burst of sandboxes from one image does not
// flatten it N times.
func (s *Store) Materialize(ctx context.Context, ref domain.ImageRef) (ports.Artifact, error) {
	key := cacheKey(ref)

	s.mu.Lock()
	if e, ok := s.cache[key]; ok {
		s.mu.Unlock()
		select {
		case <-e.done:
			art := e.artifact
			art.ImageConfig = copyConfig(e.artifact.ImageConfig)
			return art, e.err
		case <-ctx.Done():
			return ports.Artifact{}, ctx.Err()
		}
	}
	e := &entry{done: make(chan struct{})}
	s.cache[key] = e
	s.mu.Unlock()

	e.artifact, e.err = s.build(ctx, ref)
	close(e.done)

	if e.err != nil {
		// A failed build must not poison the cache: the next caller retries.
		s.mu.Lock()
		delete(s.cache, key)
		s.mu.Unlock()
		return ports.Artifact{}, e.err
	}
	art := e.artifact
	art.ImageConfig = copyConfig(e.artifact.ImageConfig)
	return art, nil
}

// cacheKey is the artifact's identity. Architecture is NOT part of it: the
// port's key is the image ref (ports/artifact.go Materialize documents "cached
// by ref"), and this adapter resolves the host architecture when pulling, so
// one ref yields one artifact per store root.
func cacheKey(ref domain.ImageRef) string { return ref.String() }

// build runs the pipeline for one ref.
//
// IT DOES NOT BUILD IN PLACE. The tree is assembled in a fresh staging directory
// beside the final one and renamed into place only after every stage succeeded,
// so:
//
//   - a FAILED build leaves nothing behind — not a partially-populated rootfs
//     the next build would adopt, and not a half-written ext4 a sandbox could
//     boot. The old code MkdirAll'd the final directory first and applied layers
//     straight into <dir>/rootfs, so a failure at layer 3 left layers 1-2 there
//     and the next Materialize of the same ref inherited them.
//   - a build that races another process (or an earlier one that crashed
//     mid-way) cannot observe a half-written tree: readers only ever see a
//     directory that was renamed into place complete.
//
// The rename is within one parent, so it is atomic. The staging directory lives
// under imageRoot() (same filesystem, same parent as the target) and is removed
// on every failure path.
func (s *Store) build(ctx context.Context, ref domain.ImageRef) (ports.Artifact, error) {
	dir := s.artifactDir(ref)
	if err := os.MkdirAll(s.imageRoot(), 0o755); err != nil {
		return ports.Artifact{}, fmt.Errorf("artifacts: %w", err)
	}
	staging, err := os.MkdirTemp(s.imageRoot(), ".building-")
	if err != nil {
		return ports.Artifact{}, fmt.Errorf("artifacts: stage %s: %w", ref, err)
	}
	// staging is the tree everything is written into. removeStaging makes every
	// early return below erase it; the successful path clears it after the
	// rename so nothing is left over then either.
	removeStaging := func() { _ = os.RemoveAll(staging) }

	// 1. pull
	cfg, layers, err := s.source.pull(ctx, ref)
	if err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: pull %s: %w", ref, err)
	}
	if err := cfg.Validate(); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: %s: %w", ref, err)
	}

	// 2. apply, in order, into a directory rootfs. It is created by Apply itself
	// from an empty staging directory, so there is no inherited state by
	// construction — this is why no explicit "clear the tree" step is needed or
	// wanted here.
	tree := filepath.Join(staging, "rootfs")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: %w", err)
	}
	if err := s.applyLayers(ctx, tree, layers); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: apply %s: %w", ref, err)
	}

	// 2b. the advertised default working directory, owned by the image's user.
	// It is created HERE, in the artifact, not at container start: the artifact
	// is the shared cached unit, so a per-boot mkdir would be a second source of
	// truth that only the runtime knew about.
	if err := ensureWorkingDir(tree, cfg, s.userGroupPolicy); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: %s: %w", ref, err)
	}

	// 2b-ii. THE CONTAINER'S RESOLVER, written into the tree the container's '/'
	// becomes. It goes here, not at container start, for the same reason as the
	// working directory: the artifact is the shared unit, and the file is part of
	// it. It goes BEFORE the strip so the sanitiser sees the final tree, and its
	// mode is set by writeResolvConf rather than by the walk.
	//
	// It is NOT a substitute for CreateSandboxRequest.dns, which stays as it is:
	// that list is what kata's own resolver and its guest-side setup use. This is
	// what the CONTAINER reads, which kata's guest-side bind mount never reaches
	// (see resolvconf.go's comment).
	if err := writeResolvConf(tree, s.resolvers); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: %s: %w", ref, err)
	}

	// 2c. SANITISE, and it is deliberately the last thing that touches the tree
	// before it is packed. The tree becomes the CACHED artifact (step 4 renames
	// this very staging directory into place), and every sandbox from this ref
	// boots a clone of it, so sanitised state is what must enter the cache.
	// Placing it here rather than inside applyLayers has three reasons:
	//
	//   - applyLayers runs PER LAYER, and metadata can be introduced by any
	//     layer or by ensureWorkingDir: a walk over the finished tree has one
	//     place to get right instead of N.
	//   - the per-entry archive.Filter cannot do this work at all. Filter is a
	//     predicate over the HEADER that runs BEFORE the entry is created
	//     (tar.go:238 vs :246); it can refuse an entry but cannot chmod or
	//     unlink one that already exists, so "strip after extraction" is the
	//     only site that sees the real inode.
	//   - the device-node refusal has to observe the created node to know
	//     whether mknod actually happened (containerd skips devices inside a
	//     user namespace without an error, tar_unix.go:99-107).
	if err := s.strip(tree); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: sanitise %s: %w", ref, err)
	}

	// 3. mkfs.ext4 -d into a raw filesystem image, inside the staging tree.
	out := filepath.Join(staging, "rootfs.ext4")
	if err := s.pack(ctx, tree, out); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: pack %s: %w", ref, err)
	}

	// 4. publish: an existing final directory (a previous build of this ref, or
	// a crash) is replaced wholesale so the published tree is exactly this
	// build's. os.Rename onto an existing EMPTY directory is fine; onto a
	// non-empty one it fails, hence the removal first. The window is not a
	// correctness problem: Materialize's in-process entry serialises builds of a
	// ref, and a concurrent process is refused by the rename rather than
	// consulted.
	if err := os.RemoveAll(dir); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: replace %s: %w", dir, err)
	}
	if err := os.Rename(staging, dir); err != nil {
		removeStaging()
		return ports.Artifact{}, fmt.Errorf("artifacts: publish %s: %w", ref, err)
	}

	return ports.Artifact{
		Ref: ref,
		// The kernel and the guest rootfs are DEPLOYMENT assets, not image
		// contents: an OCI image carries neither. The store reports them because
		// ports.Artifact is what app copies into BootSpec, and a "" here is the
		// observed "firecracker: invalid boot spec: no kernel path".
		KernelPath: s.kernel,
		// vda is the kata guest rootfs (-rootfs), NOT the tree we just packed.
		RootFSPath: s.guestFS,
		// ImagePath is what was packed from the OCI image: the container's
		// filesystem, cloned per sandbox onto vdb.
		ImagePath: filepath.Join(dir, "rootfs.ext4"),
		// WritablePath is per-SANDBOX and cannot be minted here: Materialize
		// is cached per ref and its result is shared. Writable fills it.
		WritablePath: "",
		ImageConfig:  cfg,
	}, nil
}

// ensureWorkingDir creates InGuestWorkingDir inside the applied tree and gives
// it to the image's user.
//
// Ownership reuses the SAME resolution the container spec uses:
// domain.ImageConfig.UserIDs (internal/domain/image_config.go:182), called with
// the configured domain.UserGroupPolicy. That matters for the uid-only image
// form ("USER 1000"), where the gid is policy-derived: if the directory used a
// different rule from the process, a non-root container could own a directory it
// cannot write. The empty User is uid 0, gid 0 by that method's contract, so an
// image that declares no user gets a root-owned directory — which is what the
// image asked for.
//
// It is idempotent: MkdirAll succeeds when the directory already exists (an
// image that already ships the path), and MkdirAll's chown is applied either way,
// so re-running an ingest over an existing tree converges rather than fails.
func ensureWorkingDir(tree string, cfg domain.ImageConfig, policy domain.UserGroupPolicy) error {
	uid, gid, err := cfg.UserIDs(policy)
	if err != nil {
		// A named user needs /etc/passwd from the rootfs to become an id. That
		// is a real limitation, not something to paper over: report it rather
		// than guessing root and handing the container a directory it may not
		// be able to write.
		return fmt.Errorf("resolve User %q for %s: %w", cfg.User, InGuestWorkingDir, err)
	}

	dir := filepath.Join(tree, strings.TrimPrefix(InGuestWorkingDir, "/"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", InGuestWorkingDir, err)
	}
	if err := os.Chown(dir, int(uid), int(gid)); err != nil {
		return fmt.Errorf("chown %s to %d:%d: %w", InGuestWorkingDir, uid, gid, err)
	}
	return nil
}

// applyLayers applies the layers in manifest order.
//
// A DEVICE ENTRY IS REFUSED HERE, from the layer's own headers, and this is
// deliberately not left to the post-apply walk. The walk can only judge the
// inodes a layer produced, and whether it produced a device node depends on the
// HOST: containerd mknod's outside a user namespace (tar_unix.go:113-125) and
// silently drops the entry inside one (tar_unix.go:99-107, warned with no error
// at tar.go:246-249). A refusal that depended on the host would accept a
// hostile image on some hosts and refuse it on others, and would accept it in a
// user namespace — which is exactly the environment where the check is easiest to
// get wrong.
//
// So the header is the authority, and the walk (StripPrivilegedMetadata) remains
// the backstop for a node that exists anyway. Refusing here also means nothing is
// extracted for that layer, so the refusal holds before mknod can run at all.
func (s *Store) applyLayers(ctx context.Context, tree string, layers []layerBlob) error {
	for _, l := range layers {
		data, err := l.read()
		if err != nil {
			return fmt.Errorf("read layer %d: %w", l.index, err)
		}
		// Filter runs BEFORE the entry is created (tar.go:238 vs :246), so
		// returning an error here refuses the entry before containerd can mknod
		// it, on every host.
		_, err = archive.Apply(ctx, tree, bytes.NewReader(data), archive.WithFilter(
			func(hdr *tar.Header) (bool, error) {
				if hdr.Typeflag == tar.TypeBlock || hdr.Typeflag == tar.TypeChar {
					return false, fmt.Errorf("%w: %s (layer %d, %s, device %d:%d)",
						ErrDeviceNodeInImage, hdr.Name, l.index, deviceKindForTypeflag(hdr.Typeflag),
						hdr.Devmajor, hdr.Devminor)
				}
				return true, nil
			}))
		if err != nil {
			return fmt.Errorf("layer %d: %w", l.index, err)
		}
	}
	return nil
}

// pack writes tree into a raw ext4 filesystem at out, growing the target when
// mke2fs reports it is too small.
//
// The argv is the demo's, verbatim: mkfs.ext4 -t ext4 -d <dir> -F -q -m 0 <out>
// (demo/cmd/ingest/main.go:323). -d populates the filesystem straight from the
// directory; the result is a raw filesystem with NO partition table, which is
// what virtio-blk must receive.
func (s *Store) pack(ctx context.Context, tree, out string) error {
	size := s.sizeBytes
	var last error
	for {
		if err := truncateFile(out, size); err != nil {
			return err
		}
		err := s.run(ctx, "mkfs.ext4", "-t", "ext4", "-d", tree, "-F", "-q", "-m", "0", out)
		if err == nil {
			return nil
		}
		last = err
		if !isSpaceFailure(err) {
			return err
		}
		if size*2 > maxSizeBytes {
			return fmt.Errorf("grew past %d bytes without fitting: %w", maxSizeBytes, last)
		}
		size *= 2
	}
}

// isSpaceFailure reports whether mkfs.ext4 failed because the target was too
// small, using the markers of the demo's isSpaceFailure
// (demo/cmd/ingest/main.go:349-365) read from the command's stderr.
func isSpaceFailure(err error) bool {
	var ce *commandError
	if !errors.As(err, &ce) {
		return false
	}
	low := strings.ToLower(ce.stderr)
	for _, marker := range []string{
		"could not allocate inode in ext2 filesystem",
		"could not allocate block in ext2 filesystem",
		"filesystem too small for a journal",
		"not enough space",
		"no space left on device",
		"does not fit",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// truncateFile creates or resizes the artifact before mke2fs writes into it,
// as the demo does (demo/cmd/ingest/main.go:367-374).
func truncateFile(p string, size int64) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Truncate(size)
}

func (s *Store) artifactDir(ref domain.ImageRef) string {
	return filepath.Join(s.imageRoot(), artifactDirName(ref))
}

// The two subtrees under Root. They are separate NAMESPACES, and that is the
// whole safety property: a cached image lives only under images/, a per-sandbox
// clone only under sandboxes/. No client-chosen string can reach the other tree,
// because the tree is chosen by which operation is running, not by the value.
//
// The previous layout put both directly under Root:
//
//	cached image   <Root>/<sanitiseSlug(ref)>   e.g. <Root>/alpine_3.20
//	sandbox clone  <Root>/<sandboxID>/         e.g. <Root>/alpine_3.20/artifact.ext4
//
// and the sandbox id is CLIENT-SUPPLIED (handlers_sandbox.go:101-106 passes the
// create request's name straight through; domain/sandbox.go:193-207 allows
// [A-Za-z0-9._-]). So a client that named a sandbox after a cached ref's key made
// Writable write its clone INSIDE the cached image's directory, and Stop ->
// Discard RemoveAll'd the whole thing: one unauthenticated request destroyed a
// cached image every other sandbox boots from.
//
// Validating ids against "looks like a ref" would be a denylist over an
// unbounded input — the id may be any legal id, and tomorrow's ref scope adds
// new spellings. Separating the trees is a structural property that holds for
// every id, present and future.
const (
	imageTreeName   = "images"
	sandboxTreeName = "sandboxes"
)

// imageRoot is the ONLY directory a cached image is written under.
func (s *Store) imageRoot() string { return filepath.Join(s.root, imageTreeName) }

// sandboxRoot is the ONLY directory a per-sandbox clone is written under.
func (s *Store) sandboxRoot() string { return filepath.Join(s.root, sandboxTreeName) }

// sandboxDir is one sandbox's own subtree. Discard removes exactly this.
func (s *Store) sandboxDir(sandboxID string) string { return filepath.Join(s.sandboxRoot(), sandboxID) }

// sanitiseSlug turns a ref into a readable path component for humans. It is NOT
// the cache key: it is not injective ("a/b:1" and "a_b:1" both become "a_b_1"),
// which is exactly why cacheKey appends a hash of the full ref.
//
// Every byte that is not [a-z0-9._-] becomes '_', and the result is bounded, so
// the component is always a legal, short directory name. Uppercase is folded to
// lowercase only for the SLUG; the hash is taken over the exact ref string, so
// folding cannot merge two refs into one directory.
func sanitiseSlug(ref domain.ImageRef) string {
	s := ref.String()
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			b.WriteByte(c)
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		default:
			b.WriteByte('_')
		}
	}
	slug := strings.Trim(b.String(), "._-")
	if slug == "" {
		slug = "ref"
	}
	if len(slug) > slugMaxLen {
		slug = strings.TrimRight(slug[:slugMaxLen], "._-")
		if slug == "" {
			slug = "ref"
		}
	}
	return slug
}

// slugMaxLen bounds the readable part. A ref's lengthy part is its digest
// ("@sha256:<64 hex>"), which adds nothing a human needs to read once the hash
// is present; the directory name stays well under any NAME_MAX.
const slugMaxLen = 64

// cacheKey is the artifact subdirectory name for ref, and it is INJECTIVE: two
// different refs never share a directory, and the same ref always produces the
// same one.
//
// The shape is "<readable slug>-<hash of the full ref>". The slug makes the tree
// debuggable (`ls images/` reads like the refs it holds); the hash is what makes
// it injective, which the old '_' mapping was not — that mapping folded "a/b:1"
// and "a_b:1" to the same "a_b_1", so two distinct images shared one rootfs/ and
// a sandbox could boot another image's filesystem.
//
// The hash is SHA-256 of the EXACT ref string (domain.ImageRef.String(), which
// is the canonical form), truncated to 16 hex characters (64 bits). At the
// handful of images a host caches, a 64-bit collision is not a practical
// concern, and the length is fixed so a bounded slug plus this suffix is always a
// bounded name.
func artifactDirName(ref domain.ImageRef) string {
	sum := sha256.Sum256([]byte(ref.String()))
	return sanitiseSlug(ref) + "-" + hex.EncodeToString(sum[:])[:cacheHashLen]
}

// cacheHashLen is how many hex characters of the ref's digest the key carries.
const cacheHashLen = 16

// clone gives one sandbox its own writable artifact at metadata cost.
//
// --reflink=always is mandatory: it makes cp FAIL rather than fall back to a
// full copy when the filesystem cannot reflink (demo/cmd/reflink/main.go:62-65
// treats that failure as fatal). A silent fallback would turn a ~1 ms clone of
// 64 MiB into a 64 MiB copy per sandbox.
//
// This is exposed for the runtime-side caller that materialises per-sandbox
// disks; Materialize itself returns a shared, cached artifact and cannot mint a
// per-sandbox path.
func (c *Cloner) clone(ctx context.Context, src, dst string) error {
	if err := c.run(ctx, "cp", "--reflink=always", src, dst); err != nil {
		if isReflinkUnsupported(err) {
			return fmt.Errorf("%w (%s -> %s): %v; put the artifact root on a "+
				"reflink-capable filesystem (btrfs/xfs) — a full copy per sandbox is not "+
				"an acceptable fallback", ErrReflinkUnsupported, src, dst, err)
		}
		return fmt.Errorf("clone %s -> %s: %w", src, dst, err)
	}
	return nil
}

// Cloner is the reflink step. It is separate from Store because it is a
// per-sandbox operation, not a per-ref one.
type Cloner struct {
	run runner
}

// NewCloner returns the reflink step bound to run (execRunner when nil).
func NewCloner(r runner) *Cloner {
	if r == nil {
		r = execRunner
	}
	return &Cloner{run: r}
}

// Clone copies src to dst with cp --reflink=always, failing with
// ErrReflinkUnsupported when the destination filesystem cannot reflink.
func (c *Cloner) Clone(ctx context.Context, src, dst string) error { return c.clone(ctx, src, dst) }

// isReflinkUnsupported reports whether cp failed because the filesystem cannot
// reflink, rather than for any other reason (missing source, permissions).
func isReflinkUnsupported(err error) bool {
	var ce *commandError
	if !errors.As(err, &ce) {
		return false
	}
	low := strings.ToLower(ce.stderr)
	return strings.Contains(low, "operation not supported") ||
		strings.Contains(low, "invalid argument") ||
		strings.Contains(low, "reflink")
}

func copyConfig(c domain.ImageConfig) domain.ImageConfig {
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

// Writable mints one sandbox's writable disk from the image artifact.
//
// The layout is <Root>/sandboxes/<sandboxID>/artifact.ext4: one directory per
// sandbox, which is what makes Discard a directory removal rather than a hunt.
// It is under the SANDBOX subtree, never the image subtree, so no choice of
// sandbox id can make a clone land among cached images (see imageTreeName).
// The clone is a reflink (cp --reflink=always, via Cloner), so a 64 MiB image
// costs metadata rather than 64 MiB per sandbox — and when the filesystem cannot
// reflink it FAILS with ErrReflinkUnsupported instead of quietly copying.
//
// It is a no-op with an error when art carries no image: cloning "" would either
// be refused by cp or, worse, produce a missing path the VMM then rejects with
// a message about the drive rather than about the store.
func (s *Store) Writable(ctx context.Context, art ports.Artifact, sandboxID string) (ports.Artifact, error) {
	if err := validateSandboxDirName(sandboxID); err != nil {
		return ports.Artifact{}, err
	}
	if art.ImagePath == "" {
		return ports.Artifact{}, fmt.Errorf("artifacts: %s has no ImagePath to clone a writable from", art.Ref)
	}
	dst := s.writablePath(sandboxID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return ports.Artifact{}, fmt.Errorf("artifacts: create %s: %w", filepath.Dir(dst), err)
	}
	if err := s.cloner.Clone(ctx, art.ImagePath, dst); err != nil {
		return ports.Artifact{}, fmt.Errorf("artifacts: writable for %s: %w", sandboxID, err)
	}
	art.WritablePath = dst
	return art, nil
}

// Discard removes the writable Writable created for sandboxID.
//
// IT IS THE CREATE-FAILURE CLEANUP ONLY, and that is now a safety requirement,
// not just a description: it removes the whole sandboxes/<sandboxID> directory,
// because Writable creates exactly that directory and nothing else may live
// there. But a PRESERVED sandbox's snapshot.ext4 lives in that same directory, so
// calling Discard for a sandbox whose disk was Preserved deletes the preserved
// disk. Never call it on a preserved sandbox directory: resume-failure cleanup
// is DiscardWritable, which removes only artifact.ext4.
//
// It is still the right verb for the create path — a create that fails after
// Writable has nothing to preserve, and a successful create never calls it.
// Because the directory is under the sandbox subtree it CANNOT reach a cached
// image, whatever the id. Release cannot do this: it is per ref, and a successful
// create never calls it, so a stopped sandbox's clone would leak ~64 MiB for the
// life of the deployment.
//
// A missing directory is success: the caller is the stop path, which must be
// able to run for a sandbox that never got a writable (a create that failed
// before Writable, or a sandbox stopped twice).
func (s *Store) Discard(_ context.Context, sandboxID string) error {
	if err := validateSandboxDirName(sandboxID); err != nil {
		return err
	}
	if err := os.RemoveAll(s.sandboxDir(sandboxID)); err != nil {
		return fmt.Errorf("artifacts: discard writable for %s: %w", sandboxID, err)
	}
	return nil
}

// validateSandboxDirName keeps a sandbox id usable as ONE path component under
// the sandbox subtree.
//
// The id comes from the create command, and Writable/Discard build paths from
// it. "." and ".." would resolve to the subtree root and to its parent — Discard
// would then RemoveAll the whole sandbox subtree, taking every other sandbox's
// clone with it. The separator checks are belt and braces for the same reason:
// an id containing '/' escapes its directory.
//
// Note what this function does NOT do: it does not try to decide whether an id
// "looks like" an image ref. Ids and refs are not disambiguated by spelling; they
// are kept apart by living in different subtrees.
func validateSandboxDirName(id string) error {
	if id == "" {
		return errors.New("artifacts: empty sandbox id")
	}
	if id == "." || id == ".." {
		return fmt.Errorf("artifacts: sandbox id %q is not a usable directory name", id)
	}
	if strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("artifacts: sandbox id %q contains a path separator", id)
	}
	return nil
}

// Release is a no-op beyond reporting: artifacts are cached per ref and, as
// ports.ArtifactStore documents, create calls Release only on its compensation
// path for artifacts it materialised during a FAILED create. The artifact
// outlives the VM, so a successful create never reaches here and the cache is
// deliberately kept. Dropping it on a failed create would re-flatten a 1.3 s
// pull for the next sandbox using the same image.
func (s *Store) Release(_ context.Context, _ domain.ImageRef) error { return nil }
