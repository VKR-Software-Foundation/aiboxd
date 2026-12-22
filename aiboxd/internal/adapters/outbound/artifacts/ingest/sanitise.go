package ingest

import (
	"archive/tar"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ErrDeviceNodeInImage is the refusal for an image whose layers carry a
// character or block device entry.
//
// It is a NAMED error because the caller has to be able to tell "this image is
// not acceptable" apart from "the registry failed" and "mkfs ran out of space":
// the first is the image's fault and the operator can act on it, the others are
// not.
//
// Why refuse rather than skip. containerd creates device nodes with mknod when
// the host is not in a user namespace (tar_unix.go:113-125), and artifact ingest
// runs as root on the host, so an image's /dev entries would otherwise land in
// the cached artifact and be packed into every sandbox's vdb. Inside a user
// namespace containerd instead SILENTLY drops them and logs one warning
// (skipFile, tar_unix.go:99-107; tar.go:246-249). Neither answer is acceptable
// here:
//
//   - creating them hands a hostile image a device node whose major/minor it
//     chooses, in a container that has CAP_MKNOD and no user namespace;
//   - skipping them leaves the image half-applied with no signal, and the
//     artifact would then differ from the image in a way nothing reports.
//
// A refusal says the image is not acceptable, at ingest, before anything is
// cached.
var ErrDeviceNodeInImage = errors.New("image carries a device node, which this artifact store refuses")

// StripPrivilegedMetadata removes the privilege-gaining metadata a hostile layer
// can place in an extracted tree, and refuses an image that carries device
// nodes.
//
// It is deliberately a WALK OVER THE FINISHED TREE, called once by build after
// every layer has been applied and before the tree is packed, because:
//
//   - archive.Apply honours the layer's uid/gid (tar.go:396-403; WithNoSameOwner
//     is not set), reapplies setuid/setgid AFTER the chown (tar.go:428) and
//     writes SCHILY.xattr.security.* records (tar.go:406-425), so the privileges
//     exist on the inodes only once extraction has finished;
//   - the cache publishes THIS tree (build renames the staging directory into
//     <Root>/images) and every sandbox boots a clone, so a step that ran anywhere
//     else would sanitise a tree no sandbox ever sees;
//   - the per-entry archive.Filter cannot do the work at all: it is a predicate
//     over the HEADER and runs BEFORE the entry is created (tar.go:238 vs :246),
//     so it can refuse an entry but cannot chmod or unlink the inode that already
//     exists.
//
// Per entry:
//
//  1. S_ISUID and S_ISGID are cleared on files AND directories. The container has
//     no USER namespace (containerSpec in payload_spec.go asks for mount, ipc and
//     uts only), so inode uid 0 is the guest kernel's real root: a setuid-root
//     binary in the image is a real escalation for the unprivileged user the
//     image declares.
//  2. the security.capability xattr is removed — see dropSecurityCapability for
//     why that one attribute and not the whole security.* namespace.
//  3. a character or block device is REFUSED with ErrDeviceNodeInImage, after the
//     node has been unlinked so no failure path can leave it on the host.
//
// The walk clears only the two privilege bits and that one attribute, so the tree
// is otherwise exactly the image's: an ordinary 0644 file keeps its mode and its
// user.* xattrs.
//
// On error the tree is NOT restored: the caller discards it (build removes the
// staging directory), which is the only safe end state once a device node has
// been seen.
func StripPrivilegedMetadata(tree string) error {
	return filepath.WalkDir(tree, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		// Lstat, not d.Info(): Info follows a symlink, and a link's mode and
		// xattrs belong to the link, not to its target (which the walk reaches in
		// its own right).
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", path, err)
		}
		entry := PathEntry{Path: path, Mode: info.Mode(), Rdev: rdevOf(info)}
		if entry.isDevice() {
			// Unlink FIRST: the refusal must not depend on the caller remembering
			// to remove the tree, because a device node left on the host is the
			// one artefact this step exists to prevent.
			if rerr := os.Remove(path); rerr != nil {
				return fmt.Errorf("remove device node %s: %w", path, rerr)
			}
		}
		return SanitiseEntry(entry)
	})
}

// PathEntry is one member of the tree as the walk sees it: the path, its mode,
// and its device number when it is a device.
//
// It is exported so the DECISION about an entry — refuse a device, clear the
// privilege bits, drop the capability — is a pure function of what was observed,
// and can therefore be tested for the device case on a host where mknod(2) is
// refused (SELinux Enforcing, no CAP_MKNOD): there the branch would otherwise be
// reachable only in a skipped test, which proves nothing. The walk stays the only
// production caller, so no production path is added.
type PathEntry struct {
	Path string
	Mode os.FileMode
	Rdev uint64
}

func (e PathEntry) isDevice() bool { return e.Mode&os.ModeDevice != 0 }

// SanitiseEntry applies the per-entry rules to one member of the tree.
//
// The device case has already unlinked the node by the time this is called (see
// StripPrivilegedMetadata); this function only decides and reports, so the
// refusal is a pure result of the observation.
//
// It is exported for the reason PathEntry is: the refusal branch must be
// testable on a host where no device node can be created, so the decision is
// reachable from a test in this package while the walk remains its only
// production caller.
func SanitiseEntry(e PathEntry) error {
	if e.isDevice() {
		return fmt.Errorf("%w: %s (%s, rdev %d:%d)", ErrDeviceNodeInImage, e.Path,
			deviceKind(e.Mode), sysMajor(e.Rdev), sysMinor(e.Rdev))
	}

	switch {
	case e.Mode.IsRegular(), e.Mode.IsDir():
		if e.Mode&(os.ModeSetuid|os.ModeSetgid) != 0 {
			// The permission bits plus the STICKY bit, and nothing else: clearing
			// S_ISUID/S_ISGID must not turn a 01777 /tmp into 00777.
			want := e.Mode.Perm()
			if e.Mode&os.ModeSticky != 0 {
				want |= os.ModeSticky
			}
			if cerr := os.Chmod(e.Path, want); cerr != nil {
				return fmt.Errorf("clear setuid/setgid on %s: %w", e.Path, cerr)
			}
		}
		return dropSecurityCapability(e.Path)

	default:
		// FIFOs and sockets confer no privilege on exec and their xattrs are not
		// honoured by anything this container runs. Left as shipped.
		return nil
	}
}

// rdevOf returns the device number from an lstat result, or 0 for a path that is
// not a device.
func rdevOf(info os.FileInfo) uint64 {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return uint64(stat.Rdev)
}

// deviceKind names a device node's kind for the refusal message.
func deviceKind(mode os.FileMode) string {
	if mode&os.ModeCharDevice != 0 {
		return "character device"
	}
	return "block device"
}

// deviceKindForTypeflag is the same naming for a tar header, used by the
// header-level refusal in ApplyLayers, which never has an os.FileMode.
func deviceKindForTypeflag(t byte) string {
	if t == tar.TypeChar {
		return "character device"
	}
	return "block device"
}

// sysMajor and sysMinor decode a Linux dev_t. The encoding is the kernel's
// (major: bits 8-19 plus the high 12 bits, minor: bits 0-7 plus 20-31); the
// message names the node rather than printing a raw number.
func sysMajor(rdev uint64) uint64 { return (rdev>>8)&0xfff | (rdev>>32)&^0xfff }

func sysMinor(rdev uint64) uint64 { return rdev&0xff | (rdev>>12)&^0xff }

// dropSecurityCapability removes exactly the security.capability xattr from
// path.
//
// THE SCOPE IS DELIBERATE, and narrower than "all of security.*" for a reason
// that was MEASURED, not assumed: the first attempt removed every security.*
// attribute and failed every build with EPERM on security.selinux. That attribute
// is the LABEL the host's renderer put on the tree it just created, and removing
// it is neither this step's business nor something the step can do. A sanitise
// step that blocks every image because a host security module labelled the tree
// is worse than no step at all.
//
// security.capability is different in kind: it is a grant the file carries into
// any kernel that honours it, it is the vector the operator's decision names, and
// CAP_SETFCAP lets anything holding it re-grant one that was merely blanked.
// The host daemon holds CAP_SETFCAP from the systemd unit (contrib/aiboxd.service)
// so ingest can removexattr this attribute; the container side receives
// CAP_SETFCAP from the payload capability policy (payload_capabilities.go), not
// from the host unit.
//
// The other security.* attributes are out of scope: security.ima and
// security.evm cannot be created by an OCI layer through this pipeline (the
// kernel refuses setxattr on them without the matching key), and
// security.selinux is the renderer's, not the image's.
//
// ENODATA ("no attribute") and ENOTSUP ("no xattr support") are the goal state,
// not failures.
func dropSecurityCapability(path string) error {
	if err := removeXattr(path, securityCapabilityXattr); err != nil {
		if isNoAttr(err) || isXattrUnsupported(err) {
			return nil
		}
		return fmt.Errorf("remove %s from %s: %w", securityCapabilityXattr, path, err)
	}
	return nil
}

// securityCapabilityXattr is the one attribute this step removes. It is a
// constant rather than a prefix list so a future widening is a deliberate edit
// here instead of an accidental one through a shared helper.
const securityCapabilityXattr = "security.capability"
