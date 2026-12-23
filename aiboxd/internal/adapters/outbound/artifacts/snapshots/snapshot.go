// Package snapshots owns the state a stopped sandbox leaves behind: the
// preserved disk a resume reflinks back, and the immutable snapshots a
// deployment retains, restores and deletes.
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
	"aiboxd/internal/domain/sandbox"
)

// Preserve renames sandboxID's writable to its preserved disk and returns the
// preserved size.
//
// The rename is within one directory, so it is atomic: a crash mid-way leaves
// either the writable or the preserved disk, never a truncated one. os.Rename
// replaces an existing snapshot.ext4 in the same step, so "the newest preserve
// wins" without unlinking the prior preserved disk first; if the rename fails,
// the prior snapshot remains intact.
//
// The size is read from the same Stat that validates the writable, BEFORE the
// rename: the rename moves the inode without changing its size, and a stat
// after the rename could fail once the disk is already preserved, turning a
// successful preserve into an error.
func Preserve(_ context.Context, root, sandboxID string) (int64, error) {
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return 0, err
	}
	src := layout.WritablePath(root, sandboxID)
	dst := layout.PreservedPath(root, sandboxID)
	// A missing writable is refused by the rename itself below (ENOENT), naming
	// the source; the explicit check here is for the message: it must say that
	// nothing was preserved, because the caller has just stopped a sandbox.
	info, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("artifacts: preserve %s: no writable at %s", sandboxID, src)
		}
		return 0, fmt.Errorf("artifacts: preserve %s: %w", sandboxID, err)
	}
	if err := os.Rename(src, dst); err != nil {
		return 0, fmt.Errorf("artifacts: preserve writable for %s: %w", sandboxID, err)
	}
	return info.Size(), nil
}

// Reopen reflinks sandboxID's preserved disk back to a fresh writable.
//
// It goes through the same Cloner Writable uses, so a filesystem that cannot
// reflink is refused with disk.ErrReflinkUnsupported rather than quietly copied,
// and the preserved disk is the SOURCE: it is left in place, because a resume
// that consumed it would make the next resume of the same disk a missing-file
// error.
//
// The source is the preserved disk, never art.ImagePath: the image is what a NEW
// sandbox starts from, and resuming restores the sandbox's own accumulated
// writes. art is echoed back with WritablePath set, so the caller keeps the boot
// paths a resumed VM needs.
func Reopen(ctx context.Context, root string, cloner *disk.Cloner, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return sandbox.Artifact{}, err
	}
	src := layout.PreservedPath(root, sandboxID)
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return sandbox.Artifact{}, fmt.Errorf("artifacts: reopen %s: no preserved disk at %s", sandboxID, src)
		}
		return sandbox.Artifact{}, fmt.Errorf("artifacts: reopen %s: %w", sandboxID, err)
	}
	dst := layout.WritablePath(root, sandboxID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: create %s: %w", filepath.Dir(dst), err)
	}
	if err := cloner.Clone(ctx, src, dst); err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: reopen %s: %w", sandboxID, err)
	}
	art.WritablePath = dst
	return art, nil
}

// ClonePreserved reflinks sourceSandboxID's preserved disk to a fresh writable
// for destSandboxID.
//
// It is Reopen's cross-sandbox variant: the same Cloner seam and the same
// "preserved disk is the SOURCE" rule. The source's snapshot.ext4 is never
// consumed or mutated, so the source remains resumable and forkable; the source's
// live artifact.ext4 is never a clone source. The destination is destSandboxID's
// writable (sandboxes/<dest>/artifact.ext4), not a second preserved disk.
//
// A missing source preserved disk is refused with a message naming it, before
// the destination directory is created.
func ClonePreserved(ctx context.Context, root string, cloner *disk.Cloner, art sandbox.Artifact, sourceSandboxID, destSandboxID string) (sandbox.Artifact, error) {
	if err := layout.ValidateSandboxDirName(sourceSandboxID); err != nil {
		return sandbox.Artifact{}, err
	}
	if err := layout.ValidateSandboxDirName(destSandboxID); err != nil {
		return sandbox.Artifact{}, err
	}
	src := layout.PreservedPath(root, sourceSandboxID)
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return sandbox.Artifact{}, fmt.Errorf("artifacts: fork %s: no preserved disk at %s", sourceSandboxID, src)
		}
		return sandbox.Artifact{}, fmt.Errorf("artifacts: fork %s: %w", sourceSandboxID, err)
	}
	dst := layout.WritablePath(root, destSandboxID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: create %s: %w", filepath.Dir(dst), err)
	}
	if err := cloner.Clone(ctx, src, dst); err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: fork %s -> %s: %w", sourceSandboxID, destSandboxID, err)
	}
	art.WritablePath = dst
	return art, nil
}

// DiscardWritable removes ONLY sandboxID's writable. A missing writable is
// success; a preserved snapshot.ext4 in the same directory is untouched.
//
// It is the RESUME-FAILURE cleanup: a resume mints a writable and may fail
// before the guest is provisioned, and that unwind must not be Discard — Discard
// removes the whole sandbox directory, which is where the preserved disk lives.
func DiscardWritable(_ context.Context, root, sandboxID string) error {
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return err
	}
	if err := os.Remove(layout.WritablePath(root, sandboxID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("artifacts: discard writable for %s: %w", sandboxID, err)
	}
	return nil
}

// SweepTransient removes sandbox- and snapshot-tree entries no live set owns.
//
// What it sweeps, and what it must NOT:
//
//   - sandboxes/<name>: removed unless name is in liveSandboxes. This is a NEW
//     sandbox id space. A stopped sandbox is not live — its PRESERVED disk is
//     owned by the sandbox record, and the record outlives the run — so the
//     caller's live-sandbox set is what names it, not the snapshot set: a
//     snapshot id and a sandbox id are different id spaces that may spell the
//     same string, and consulting one for the other kept a directory the reclaim
//     was asked to remove.
//   - snapshots/<name>: removed unless name is in liveSnapshots.
//   - images/: never enumerated. A cached image is keyed by ref and can be
//     shared by every future sandbox; the live sets cannot name it, so a sweep
//     that looked there would delete the cache on every start.
//
// Each tree is validated with its OWN alphabet: sandbox ids are the jailer's
// [A-Za-z0-9.-], snapshot ids also allow '_' because the snapshot generator mints
// them. One rule for both reported a forged name for an entry the other rule
// allows.
//
// A missing subtree is success: a fresh root has no sandboxes/ or snapshots/ yet,
// and the first start must not fail.
//
// The counted unit is one entry: one sandbox directory, or one snapshot
// directory. The sweep stops at the first failed removal and returns the count so
// far, so the count never claims state it did not remove.
func SweepTransient(_ context.Context, root string, liveSandboxes, liveSnapshots []string) (int, error) {
	sandboxKeep := make(map[string]struct{}, len(liveSandboxes))
	for _, id := range liveSandboxes {
		sandboxKeep[id] = struct{}{}
	}
	snapshotKeep := make(map[string]struct{}, len(liveSnapshots))
	for _, id := range liveSnapshots {
		snapshotKeep[id] = struct{}{}
	}

	n, err := sweepEntries(layout.SandboxRoot(root), sandboxKeep, layout.ValidateSandboxDirName)
	if err != nil {
		return n, err
	}
	m, err := sweepEntries(layout.SnapshotRoot(root), snapshotKeep, layout.ValidateSnapshotDirName)
	return n + m, err
}

// sweepEntries removes each entry of parent whose name is not in keep and
// returns how many it removed. A missing parent is success.
//
// Each name is re-validated before it is joined to parent, with the validator
// the CALLER's tree uses (see SweepTransient): the entries come from the
// filesystem rather than from a caller, so this is the only place a joined path
// could otherwise carry a name no writer would have produced.
func sweepEntries(parent string, keep map[string]struct{}, validate func(string) error) (int, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("artifacts: list %s: %w", parent, err)
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if _, ok := keep[name]; ok {
			continue
		}
		path := filepath.Join(parent, name)
		if err := validate(name); err != nil {
			return removed, fmt.Errorf("artifacts: sweep %s: %w", path, err)
		}
		if err := os.RemoveAll(path); err != nil {
			return removed, fmt.Errorf("artifacts: sweep %s: %w", path, err)
		}
		removed++
	}
	return removed, nil
}
