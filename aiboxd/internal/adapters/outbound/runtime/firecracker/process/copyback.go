package process

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// copyJailWritable publishes the jail copy of the writable drive onto the HOST
// artifact path, atomically.
//
// WHY THIS EXISTS: staging copies the writable drive INTO the jail (stage.Stage
// -> LinkOrCopy, a full copy on purpose) and Firecracker opens that jail copy
// read-write, because the drive is not read-only in the generated config. Every
// guest write therefore lands in the jail copy, and the host artifact keeps its
// pre-boot content. Stop used to remove the tree and leave the host file as it
// found it, so a clean stop lost every guest write — and Preserve, which renames
// that untouched host file to snapshot.ext4, then snapshotted the empty disk.
//
// THE ORDER IS THE DURABILITY CONTRACT:
//
//  1. open the jail copy; a MISSING one is not an error (see below);
//  2. create a temp file in the host artifact's OWN directory, so the rename in
//     step 5 stays within one filesystem;
//  3. copy, chmod and fsync the temp file;
//  4. close it;
//  5. rename it over the host artifact, and fsync that directory.
//
// The host artifact is never truncated in place: until the rename it still holds
// its previous content, and a crash at any earlier step leaves it untouched (at
// worst a stray temp file). That is what makes a half-written disk unpublishable.
//
// A MISSING jail copy is success and leaves the host artifact alone. It means the
// boot had no drive to stage or the jailer never staged it; creating an empty
// host file there would turn "nothing to save" into "the disk is now zero bytes",
// which is worse than the state before the stop.
//
// THE SOURCE IS DERIVED FROM config, NOT REBUILT. It is the jail root the jailer
// chroots into (<sandbox-dir>/<config.JailRootName>) joined with the
// chroot-relative WritableArg, because JailDir is the SANDBOX directory (what
// Stop removes) and joining JailDir alone would name a path staging never wrote.
// It goes through config.JailRootIn and never through a local copy of the level
// name: this read is the only thing that finds the guest's writes, and a source
// that does not exist is treated as success below, so a second hard-coded "root"
// here would disable the copy-back silently if the layout ever moved.
// boot/tests/copyback_layout_test.go closes that: it boots the real staging and
// requires Stop to publish exactly the path the adapter's own layout names.
//
// OWNERSHIP: the jail copy was chowned to RunUID so the VMM could open it
// (stage.Stage's chown note), and a plain copy would carry that ownership to the
// host artifact. The temp file is created by THIS process instead, so the host
// artifact stays owned by the daemon (root in production), and it takes the host
// file's existing mode when there is one.
//
// CANCELLATION IS PART OF THE CONTRACT: ctx is checked before the first read and
// again before the rename, and a cancelled stop publishes NOTHING — the host
// artifact keeps its previous content, the temp file is removed, the jail tree is
// left for the caller (Stop returns the context error before removing it), and
// the ctx error is what is returned. A stop the operator abandoned must not be
// the one that overwrites their disk.
func (c *Controller) copyJailWritable(ctx context.Context, m *boot.Machine) error {
	host := m.HostWritable()
	if host == "" {
		return nil
	}
	// The staged drive lives at the JAIL ROOT, which is <jail-dir>/root: JailDir
	// is the sandbox directory while the drive is rooted at the chroot Firecracker
	// sees, so joining the chroot-relative WritableArg to JailDir alone would name
	// a path staging never wrote.
	src := filepath.Join(config.JailRootIn(m.JailDir()), strings.TrimPrefix(c.cfg.WritableArg, "/"))
	return copyFileAtomic(ctx, c.cfg.CopyBack(), src, host)
}

// copyFileAtomic is copyJailWritable's sequence over the injected seam. It is a
// free function so the seam is the only filesystem the copy touches, and it takes
// ctx so the cancellation checks sit next to the steps they guard.
func copyFileAtomic(ctx context.Context, ops config.CopyBackOps, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("firecracker: copy back %s: %w", src, err)
	}
	in, err := ops.Open(src)
	if err != nil {
		if isNotExist(err) {
			// Nothing staged: leave the host artifact exactly as it is.
			return nil
		}
		return fmt.Errorf("firecracker: open jail writable %s: %w", src, err)
	}
	defer in.Close()

	dir := filepath.Dir(dst)
	// The mode is the host file's own when it exists, so a copy-back does not
	// change the artifact's permissions; 0644 otherwise.
	mode := os.FileMode(0o644)
	if info, statErr := ops.Stat(dst); statErr == nil {
		mode = info.Mode().Perm()
	} else if !isNotExist(statErr) {
		return fmt.Errorf("firecracker: stat host writable %s: %w", dst, statErr)
	}

	tmp, err := ops.CreateTemp(dir, filepath.Base(dst)+".*.tmp")
	if err != nil {
		return fmt.Errorf("firecracker: create temp for %s: %w", dst, err)
	}
	// Remove on every failure path below; after a successful rename the path no
	// longer names the file, so the deferred call is a harmless no-op.
	tmpPath := tmp.Name()
	published := false
	defer func() {
		if !published {
			_ = ops.Remove(tmpPath)
		}
	}()

	if _, err := ops.Copy(tmp, in); err != nil {
		_ = ops.CloseFile(tmp)
		return fmt.Errorf("firecracker: copy %s to %s: %w", src, tmpPath, err)
	}
	if err := ops.Chmod(tmp, mode); err != nil {
		_ = ops.CloseFile(tmp)
		return fmt.Errorf("firecracker: set mode %v on %s: %w", mode, tmpPath, err)
	}
	if err := ops.SyncFile(tmp); err != nil {
		_ = ops.CloseFile(tmp)
		return fmt.Errorf("firecracker: fsync %s: %w", tmpPath, err)
	}
	if err := ops.CloseFile(tmp); err != nil {
		return fmt.Errorf("firecracker: close %s: %w", tmpPath, err)
	}
	// The second cancellation check: everything up to here wrote only the temp
	// file, so returning now leaves the host artifact exactly as it was and the
	// deferred Remove deletes the temp file. Checking HERE rather than earlier is
	// what makes a cancel that arrives mid-copy cheap to honour, and checking at
	// all is what keeps an abandoned stop from publishing over the operator's disk.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("firecracker: publish %s: %w", dst, err)
	}
	if err := ops.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("firecracker: publish %s -> %s: %w", tmpPath, dst, err)
	}
	published = true
	// The rename is durable only once the directory entry is: sync the directory
	// that now names the new file.
	if err := ops.SyncDir(dir); err != nil {
		return fmt.Errorf("firecracker: fsync %s: %w", dir, err)
	}
	return nil
}

// isNotExist reports whether err is a missing-file error, which the copy-back
// treats as "there is nothing to publish" rather than a failure.
func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
