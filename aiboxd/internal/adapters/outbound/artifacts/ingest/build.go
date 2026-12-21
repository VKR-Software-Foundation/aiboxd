package ingest

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"

	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/adapters/outbound/artifacts/runner"

	"github.com/containerd/containerd/v2/pkg/archive"
)

// Settings is what the pipeline knows about the deployment beyond the image
// itself.
type Settings struct {
	// Resolvers are the nameservers written into the container's
	// /etc/resolv.conf inside every artifact built. Empty means "write no file".
	Resolvers []string
	// UserGroupPolicy decides the gid for an image whose User names only a uid.
	// It is the SAME policy app and kata use (image.ImageConfig.UserIDs), so the
	// directory's owner and the container's process user cannot disagree.
	UserGroupPolicy kernel.UserGroupPolicy
}

// Build assembles one image into a directory rootfs.
//
// IT DOES NOT BUILD IN PLACE. The tree is written into a fresh staging
// directory and the packed ext4 is written inside it; the CALLER renames the
// staging directory into place only after every stage succeeded, so:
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
// The stages, in order, are the demo's (demo/cmd/ingest/main.go):
//
//  1. apply the layers, in manifest order, into a directory rootfs;
//  2. create the advertised default working directory, owned by the image's
//     user;
//  3. write the container's resolv.conf;
//  4. strip privileged metadata (the sanitiser);
//  5. pack the tree into a raw ext4 at staging/rootfs.ext4.
//
// On ANY error the staging directory is removed, so the caller has nothing to
// clean up.
//
// Sanitise is a parameter rather than a direct StripPrivilegedMetadata call so a
// test can inject a refusal and observe that a failed sanitise publishes nothing
// (TestIngestRefusesCharDeviceThroughTheBuild): no device node can be created on
// a host whose SELinux is Enforcing, so the build's failure handling would
// otherwise be untestable here. Pass StripPrivilegedMetadata in production.
func Build(ctx context.Context, cfg image.ImageConfig, layers []registry.LayerBlob, staging string, s Settings, run runner.Runner, sanitise func(string) error, startSize, maxSize int64) (imagePath string, err error) {
	removeStaging := func() { _ = os.RemoveAll(staging) }

	// 1. apply, in order, into a directory rootfs. It is created here from an
	// empty staging directory, so there is no inherited state by construction —
	// this is why no explicit "clear the tree" step is needed or wanted.
	tree := filepath.Join(staging, "rootfs")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		removeStaging()
		return "", fmt.Errorf("artifacts: %w", err)
	}
	if err := ApplyLayers(ctx, tree, layers); err != nil {
		removeStaging()
		return "", fmt.Errorf("artifacts: apply: %w", err)
	}

	// 2. the advertised default working directory, owned by the image's user.
	// It is created HERE, in the artifact, not at container start: the artifact
	// is the shared cached unit, so a per-boot mkdir would be a second source of
	// truth that only the runtime knew about.
	if err := EnsureWorkingDir(tree, cfg, s.UserGroupPolicy); err != nil {
		removeStaging()
		return "", fmt.Errorf("artifacts: %w", err)
	}

	// 3. THE CONTAINER'S RESOLVER, written into the tree the container's '/'
	// becomes. It goes here, not at container start, for the same reason as the
	// working directory: the artifact is the shared unit, and the file is part of
	// it. It goes BEFORE the strip so the sanitiser sees the final tree, and its
	// mode is set by WriteResolvConf rather than by the walk.
	//
	// It is NOT a substitute for CreateSandboxRequest.dns, which stays as it is:
	// that list is what kata's own resolver and its guest-side setup use. This is
	// what the CONTAINER reads, which kata's guest-side bind mount never reaches
	// (see resolvconf.go's comment).
	if err := WriteResolvConf(tree, s.Resolvers); err != nil {
		removeStaging()
		return "", fmt.Errorf("artifacts: %w", err)
	}

	// 4. SANITISE, and it is deliberately the last thing that touches the tree
	// before it is packed. The tree becomes the CACHED artifact (the caller
	// renames this very staging directory into place), and every sandbox from
	// this ref boots a clone of it, so sanitised state is what must enter the
	// cache. Placing it here rather than inside ApplyLayers has three reasons:
	//
	//   - ApplyLayers runs PER LAYER, and metadata can be introduced by any
	//     layer or by EnsureWorkingDir: a walk over the finished tree has one
	//     place to get right instead of N.
	//   - the per-entry archive.Filter cannot do this work at all. Filter is a
	//     predicate over the HEADER that runs BEFORE the entry is created
	//     (tar.go:238 vs :246); it can refuse an entry but cannot chmod or
	//     unlink one that already exists, so "strip after extraction" is the
	//     only site that sees the real inode.
	//   - the device-node refusal has to observe the created node to know
	//     whether mknod actually happened (containerd skips devices inside a
	//     user namespace without an error, tar_unix.go:99-107).
	if err := sanitise(tree); err != nil {
		removeStaging()
		return "", fmt.Errorf("artifacts: sanitise: %w", err)
	}

	// 5. mkfs.ext4 -d into a raw filesystem image, inside the staging tree.
	out := filepath.Join(staging, ArtifactFileName)
	if err := Pack(ctx, tree, out, run, startSize, maxSize); err != nil {
		removeStaging()
		return "", fmt.Errorf("artifacts: pack: %w", err)
	}
	return out, nil
}

// RunFunc is the external-command seam Pack uses (mkfs.ext4).
type RunFunc = runner.Runner

// ApplyLayers applies the layers in manifest order.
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
func ApplyLayers(ctx context.Context, tree string, layers []registry.LayerBlob) error {
	for _, l := range layers {
		data, err := l.Read()
		if err != nil {
			return fmt.Errorf("read layer %d: %w", l.Index, err)
		}
		// Filter runs BEFORE the entry is created (tar.go:238 vs :246), so
		// returning an error here refuses the entry before containerd can mknod
		// it, on every host.
		_, err = archive.Apply(ctx, tree, bytes.NewReader(data), archive.WithFilter(
			func(hdr *tar.Header) (bool, error) {
				if hdr.Typeflag == tar.TypeBlock || hdr.Typeflag == tar.TypeChar {
					return false, fmt.Errorf("%w: %s (layer %d, %s, device %d:%d)",
						ErrDeviceNodeInImage, hdr.Name, l.Index, deviceKindForTypeflag(hdr.Typeflag),
						hdr.Devmajor, hdr.Devminor)
				}
				return true, nil
			}))
		if err != nil {
			return fmt.Errorf("layer %d: %w", l.Index, err)
		}
	}
	return nil
}

// EnsureWorkingDir creates InGuestWorkingDir inside the applied tree and gives
// it to the image's user.
//
// Ownership reuses the SAME resolution the container spec uses:
// image.ImageConfig.UserIDs (internal/shared/image/imageconfig.go), called with
// the configured kernel.UserGroupPolicy. That matters for the uid-only image
// form ("USER 1000"), where the gid is policy-derived: if the directory used a
// different rule from the process, a non-root container could own a directory it
// cannot write. The empty User is uid 0, gid 0 by that method's contract, so an
// image that declares no user gets a root-owned directory — which is what the
// image asked for.
//
// It is idempotent: an existing directory is opened and its ownership
// reapplied, so re-running an ingest over an existing tree converges rather
// than fails. Every path component is opened with O_NOFOLLOW and the final
// directory is chowned through its descriptor, so a symlink shipped by the
// image cannot redirect the create or the chown outside the staging tree.
func EnsureWorkingDir(tree string, cfg image.ImageConfig, policy kernel.UserGroupPolicy) error {
	uid, gid, err := cfg.UserIDs(policy)
	if err != nil {
		// A named user needs /etc/passwd from the rootfs to become an id. That
		// is a real limitation, not something to paper over: report it rather
		// than guessing root and handing the container a directory it may not
		// be able to write.
		return fmt.Errorf("resolve User %q for %s: %w", cfg.User, InGuestWorkingDir, err)
	}

	rel := strings.TrimPrefix(InGuestWorkingDir, "/")
	dirFd, err := openDirPath(tree, rel, true)
	if err != nil {
		return fmt.Errorf("create %s: %w", InGuestWorkingDir, err)
	}
	defer syscall.Close(dirFd)
	if err := syscall.Fchown(dirFd, int(uid), int(gid)); err != nil {
		return fmt.Errorf("chown %s to %d:%d: %w", InGuestWorkingDir, uid, gid, err)
	}
	return nil
}
