package snapshots

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/outbound/artifacts/disk"
	"aiboxd/internal/adapters/outbound/artifacts/layout"
)

// The explicit-snapshot files are the same pair the sandbox tree uses, with a
// different meaning: under sandboxes/<id> they are one sandbox's preserved disk
// and its transient writable, while under snapshots/<id> rootfs.ext4 is the
// immutable capture and meta.json is the manifest the app wrote.
const (
	snapshotRootFSFileName = "rootfs.ext4"
	snapshotMetaFileName   = "meta.json"
	// snapshotMetaTempName is the staging name Create writes and renames. It is
	// a fixed name inside the snapshot's OWN directory, so two Creates of one id
	// cannot collide — the per-snapshot lock upstream is what serializes those.
	snapshotMetaTempName = "meta.json.tmp"
)

// Create reflinks sandboxID's PRESERVED disk into snapshots/<snapshotID>/ and
// writes the manifest beside it.
//
// The source is the sandbox's snapshot.ext4 and not its writable: an explicit
// snapshot is taken from a STOPPED sandbox, so the only disk that exists is the
// preserved one, and it is left in place — the sandbox keeps resuming from it.
//
// The order is the contract:
//
//  1. the directory is created, so a reflink has somewhere to land,
//  2. the rootfs is reflinked THROUGH the Cloner (cp --reflink=always), which
//     reports disk.ErrReflinkUnsupported rather than quietly copying,
//  3. the size is read from the reflinked file,
//  4. the manifest is written to meta.json.tmp and RENAMED into place.
//
// meta.json is LAST and ATOMIC on purpose: it is the marker that a snapshot is
// complete, so a reader that finds it may trust the rootfs. A crash between 2
// and 4 leaves a directory with no manifest, which no client can name (the
// registry is written after Create returns) and the startup sweep collects.
//
// Every failure removes the whole snapshot directory: a half-reflinked rootfs is
// a filesystem nobody should boot.
func Create(ctx context.Context, root string, cloner *disk.Cloner, snapshotID, sandboxID string, meta []byte) (int64, error) {
	return CreateWithCleanup(ctx, root, cloner, snapshotID, sandboxID, meta, os.RemoveAll)
}

// CreateWithCleanup is Create with the partial-directory removal function
// injected. Production uses os.RemoveAll; a test injects a refusal to observe
// that a cleanup error is joined with the original failure.
func CreateWithCleanup(ctx context.Context, root string, cloner *disk.Cloner, snapshotID, sandboxID string, meta []byte, removeAll func(string) error) (int64, error) {
	if removeAll == nil {
		removeAll = os.RemoveAll
	}
	dir, err := layout.SnapshotPath(root, snapshotID)
	if err != nil {
		return 0, err
	}
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return 0, err
	}
	src := layout.PreservedPath(root, sandboxID)
	dst := filepath.Join(dir, snapshotRootFSFileName)

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, fmt.Errorf("artifacts: create %s: %w", dir, err)
	}
	// createSnapshot is a named step over cleanup so every exit below has exactly
	// one unwind: a path that forgot it would leave the partial snapshot the whole
	// rule is about.
	if err := createSnapshot(ctx, cloner, snapshotID, src, dst, meta); err != nil {
		if rmErr := removeAll(dir); rmErr != nil {
			return 0, errors.Join(err, fmt.Errorf("artifacts: remove partial snapshot %s: %w", dir, rmErr))
		}
		return 0, err
	}

	info, err := os.Stat(dst)
	if err != nil {
		sizeErr := fmt.Errorf("artifacts: size the snapshot rootfs for %s: %w", snapshotID, err)
		if rmErr := removeAll(dir); rmErr != nil {
			return 0, errors.Join(sizeErr, fmt.Errorf("artifacts: remove partial snapshot %s: %w", dir, rmErr))
		}
		return 0, sizeErr
	}
	return info.Size(), nil
}

// createSnapshot is Create's body, separated so the cleanup in Create is a
// single path. It does not remove anything on failure: the caller does.
func createSnapshot(ctx context.Context, cloner *disk.Cloner, snapshotID, src, dst string, meta []byte) error {
	// The source is checked by name rather than letting the reflink fail with a
	// bare ENOENT: the caller has just stopped a sandbox, and "no preserved disk
	// at <path>" names the step that did not run.
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("artifacts: snapshot %s: no preserved disk at %s (stop the sandbox first)",
				snapshotID, src)
		}
		return fmt.Errorf("artifacts: snapshot %s: %w", snapshotID, err)
	}
	if err := cloner.Clone(ctx, src, dst); err != nil {
		return fmt.Errorf("artifacts: snapshot %s: %w", snapshotID, err)
	}

	dir := filepath.Dir(dst)
	tmp := filepath.Join(dir, snapshotMetaTempName)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("artifacts: write %s: %w", tmp, err)
	}
	if _, err := f.Write(meta); err != nil {
		f.Close()
		return fmt.Errorf("artifacts: write %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("artifacts: sync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("artifacts: close %s: %w", tmp, err)
	}
	final := filepath.Join(dir, snapshotMetaFileName)
	if err := os.Rename(tmp, final); err != nil {
		return fmt.Errorf("artifacts: publish %s: %w", final, err)
	}
	// fsync the containing directory so the rename itself is durable: syncing
	// the file alone does not guarantee the new directory entry survives a
	// crash.
	df, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("artifacts: sync dir %s: %w", dir, err)
	}
	if err := df.Sync(); err != nil {
		df.Close()
		return fmt.Errorf("artifacts: sync dir %s: %w", dir, err)
	}
	if err := df.Close(); err != nil {
		return fmt.Errorf("artifacts: close dir %s: %w", dir, err)
	}
	return nil
}

// Restore reflinks a snapshot's rootfs to a new sandbox's writable.
//
// It is the create-from-snapshot half of Reopen: the SOURCE is
// snapshots/<snapshotID>/rootfs.ext4, the DESTINATION is
// sandboxes/<sandboxID>/artifact.ext4, and the destination directory is created
// first (Writable is not called on this path, so nothing else has made it).
//
// The snapshot is never touched: no rename, no unlink, no copy back. Two
// sandboxes restored from one snapshot share nothing but the source blocks of a
// reflink, and the snapshot remains restorable after both.
//
// A missing snapshot is refused before the clone, so the failure names the
// snapshot rather than leaving cp's ENOENT to be read as a sandbox problem.
func Restore(ctx context.Context, root string, cloner *disk.Cloner, snapshotID, sandboxID string) (string, error) {
	src, err := layout.SnapshotPath(root, snapshotID)
	if err != nil {
		return "", err
	}
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return "", err
	}
	rootfs := filepath.Join(src, snapshotRootFSFileName)
	if _, err := os.Stat(rootfs); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("artifacts: restore %s: no snapshot rootfs at %s", snapshotID, rootfs)
		}
		return "", fmt.Errorf("artifacts: restore %s: %w", snapshotID, err)
	}
	dst := layout.WritablePath(root, sandboxID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", fmt.Errorf("artifacts: create %s: %w", filepath.Dir(dst), err)
	}
	if err := cloner.Clone(ctx, rootfs, dst); err != nil {
		return "", fmt.Errorf("artifacts: restore %s into %s: %w", snapshotID, sandboxID, err)
	}
	return dst, nil
}

// Delete removes snapshots/<snapshotID> wholesale.
//
// The id is validated FIRST: a ".." would resolve to the snapshot tree's parent
// and RemoveAll would take every snapshot with it. Because that is the worst
// outcome in this file, the check is on the joined path rather than on the id
// alone — layout.SnapshotPath refuses anything that is not one safe component.
//
// A missing directory is SUCCESS: Delete states that the snapshot is gone, and a
// snapshot already gone satisfies that. The service layer is where
// ErrSnapshotNotFound belongs, because the registry, not the filesystem, decides
// whether an id names a snapshot a client may see.
func Delete(_ context.Context, root, snapshotID string) error {
	dir, err := layout.SnapshotPath(root, snapshotID)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("artifacts: delete snapshot %s: %w", snapshotID, err)
	}
	return nil
}
