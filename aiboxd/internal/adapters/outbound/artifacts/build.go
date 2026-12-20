package artifacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/outbound/artifacts/ingest"
	"aiboxd/internal/adapters/outbound/artifacts/layout"
	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// stagingPrefix names the directory a build assembles into, beside its final
// home under images/. It is dot-prefixed so an operator listing the image tree
// sees build noise separately.
const stagingPrefix = ".building-"

// registryAdapter adapts registry.Source (whose Pull is exported) to the
// in-package imageSource seam (whose pull is package-private, so a test fixture
// is not forced to export one).
type registryAdapter struct{ src *registry.Source }

func (a registryAdapter) pull(ctx context.Context, ref image.ImageRef) (image.ImageConfig, []registry.LayerBlob, error) {
	return a.src.Pull(ctx, ref)
}

// artifactDir is the cached artifact's directory for ref.
func (s *Store) artifactDir(ref image.ImageRef) string { return layout.ArtifactDir(s.root, ref) }

// imageRoot is the ONLY directory a cached image is written under.
func (s *Store) imageRoot() string { return layout.ImageRoot(s.root) }

// sandboxRoot is the ONLY directory a per-sandbox clone is written under.
func (s *Store) sandboxRoot() string { return layout.SandboxRoot(s.root) }

// sandboxDir is one sandbox's own subtree. Discard removes exactly this.
func (s *Store) sandboxDir(sandboxID string) string { return layout.SandboxDir(s.root, sandboxID) }

// snapshotRoot is the ONLY directory a snapshot lives under.
func (s *Store) snapshotRoot() string { return layout.SnapshotRoot(s.root) }

// snapshotDir is one snapshot's own subtree.
func (s *Store) snapshotDir(snapshotID string) string { return layout.SnapshotDir(s.root, snapshotID) }

// snapshotPath returns one snapshot's directory after refusing an id that would
// not stay inside the snapshot tree.
func (s *Store) snapshotPath(snapshotID string) (string, error) {
	return layout.SnapshotPath(s.root, snapshotID)
}

// writablePath is sandboxID's mutable disk.
func (s *Store) writablePath(sandboxID string) string { return layout.WritablePath(s.root, sandboxID) }

// preservedPath is sandboxID's preserved disk.
func (s *Store) preservedPath(sandboxID string) string {
	return layout.PreservedPath(s.root, sandboxID)
}

// applyLayers is the seam the layer-order test drives directly.
func (s *Store) applyLayers(ctx context.Context, tree string, layers []registry.LayerBlob) error {
	return ingest.ApplyLayers(ctx, tree, layers)
}

// build assembles ref into its cached artifact directory and returns the
// artifact. The cache entry is written by Materialize, not here.
//
// The build is STAGED: it assembles into <images>/.building-<n>/ and renames that
// directory into place only once every stage has succeeded, so a failure leaves
// nothing under the final path and a concurrent reader never sees a partial tree.
func (s *Store) build(ctx context.Context, ref image.ImageRef) (sandbox.Artifact, error) {
	final := s.artifactDir(ref)

	cfg, layers, err := s.source.pull(ctx, ref)
	if err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: pull %s: %w", ref, err)
	}

	if _, err := os.Stat(filepath.Join(final, ingest.ArtifactFileName)); err == nil {
		return s.artifact(ref, cfg, final)
	}

	if err := os.MkdirAll(s.imageRoot(), 0o755); err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: create %s: %w", s.imageRoot(), err)
	}
	staging, err := os.MkdirTemp(s.imageRoot(), stagingPrefix)
	if err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: create staging under %s: %w", s.imageRoot(), err)
	}
	// A successful build renames the staging directory away; this removes it on
	// every early return (and is a no-op once the rename has happened).
	defer os.RemoveAll(staging)

	if _, err := ingest.Build(ctx, cfg, layers, staging,
		ingest.Settings{Resolvers: s.resolvers, UserGroupPolicy: s.userGroupPolicy},
		s.run, s.strip, s.sizeBytes, ingest.MaxSizeBytes); err != nil {
		return sandbox.Artifact{}, err
	}

	// mkfs.ext4 wrote the packed image inside staging; the rename carries it, and
	// the rootfs tree beside it, into the final directory in one step.
	if err := os.Rename(staging, final); err != nil {
		// Another process may have published the same ref while we built. If the
		// final directory now holds a complete artifact, theirs wins.
		if _, serr := os.Stat(filepath.Join(final, ingest.ArtifactFileName)); serr == nil {
			return s.artifact(ref, cfg, final)
		}
		return sandbox.Artifact{}, fmt.Errorf("artifacts: publish %s: %w", ref, err)
	}

	return s.artifact(ref, cfg, final)
}

// artifact is the artifact a cache directory describes. The kernel and guest
// rootfs are the store's, not the image's: an OCI image carries neither.
func (s *Store) artifact(ref image.ImageRef, cfg image.ImageConfig, dir string) (sandbox.Artifact, error) {
	imagePath := filepath.Join(dir, ingest.ArtifactFileName)
	if _, err := os.Stat(imagePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return sandbox.Artifact{}, fmt.Errorf("artifacts: %s has no packed image at %s", ref, imagePath)
		}
		return sandbox.Artifact{}, fmt.Errorf("artifacts: stat %s: %w", imagePath, err)
	}
	return sandbox.Artifact{
		Ref:         ref,
		KernelPath:  s.kernel,
		RootFSPath:  s.guestFS,
		ImagePath:   imagePath,
		ImageConfig: cfg,
	}, nil
}
