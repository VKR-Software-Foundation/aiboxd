package artifacts

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/domain"
)

// ---------------------------------------------------------------------------
// Privileged metadata in a hostile layer
//
// archive.Apply runs with containerd/v2@v2.1.4's defaults, and WithNoSameOwner
// is NOT one of them, so a layer decides privileged metadata for files inside
// the artifact. Verified against the vendored source:
//
//   - uid/gid: os.Lchown to hdr.Uid/hdr.Gid (tar.go:396-403), unconditional
//     because NoSameOwner defaults false (tar_opts.go:31,68-73).
//   - setuid/setgid: lchmod(path, hdrInfo.Mode()) AFTER the chown (tar.go:428),
//     so a 04755 entry keeps S_ISUID on disk.
//   - security.capability: PAX "SCHILY.xattr." records are handed to setxattr
//     (tar.go:406-425); only the "trusted." prefix is refused
//     (tar_unix.go:135-141), so security.* passes.
//   - device nodes: mknod'd whenever the host is not in a user namespace
//     (tar_unix.go:99-125), which is how production runs (payloads.go:479-483
//     names only mount/ipc/uts).
//
// The container has no user namespace, so a setuid-root file in the artifact
// gives a real euid 0 in the guest: inode uid 0 IS the guest kernel's root. The
// artifact is also CACHED at <Root>/images and cloned per sandbox
// (artifacts.go:521, :672-688), so one poisoned layer would serve every sandbox
// built from that ref. That is why the assertions below are made on the CACHED
// tree, not on a staging directory that might be sanitised after publication.
// ---------------------------------------------------------------------------

// tarEntryWith is one layer entry INCLUDING the header fields the shared
// buildTar fixture cannot reach: owner ids and PAX records. It is a separate
// helper rather than a change to buildTar so the existing fixtures keep their
// exact bytes.
type tarEntryWith struct {
	hdr  tar.Header
	body string
}

// buildTarWith writes entries in order, preserving each header as given.
func buildTarWith(t *testing.T, entries []tarEntryWith) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		hdr := e.hdr
		if hdr.Typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		hdr.Size = int64(len(e.body))
		if hdr.Typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatalf("tar header %s: %v", hdr.Name, err)
		}
		if hdr.Typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("tar body %s: %v", hdr.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	return buf.Bytes()
}

// capBlob is a plausible file-capability xattr: capData VFS little-endian
// (magic 0x02000001, permitted CAP_NET_RAW = 1<<13, inheritable 0), the blob
// setcap(8) writes. Its exact contents are not the point under test — that the
// xattr REACHES the tree and is then gone is.
func capBlob() string {
	return string([]byte{
		0x01, 0x00, 0x00, 0x02, // 0x02000001, little-endian
		0x00, 0x20, 0x00, 0x00, // permitted = CAP_NET_RAW
		0x00, 0x00, 0x00, 0x00, // inheritable = 0
		0x00, 0x00, 0x00, 0x00, // rootid low
		0x00, 0x00, 0x00, 0x00, // rootid high
	})
}

// poisonedLayer is one layer carrying every privileged-metadata vector the
// sanitise step must remove, plus ordinary files that must SURVIVE untouched, so
// "sanitised" cannot be faked by stripping the whole tree or dropping the layer.
//
//   - bin/suid    04755 root:root — setuid-root by any reading.
//   - bin/sgid    02755 root:root — setgid.
//   - srv/shared/ 02775 root:root — a setgid DIRECTORY.
//   - bin/capfile 0755 with security.capability.
//   - etc/plain   0644 — ordinary; its mode and a user.* xattr must be kept.
func poisonedLayer(t *testing.T) []tarEntryWith {
	t.Helper()
	return []tarEntryWith{
		{hdr: tar.Header{Name: "bin/", Mode: 0o755, Typeflag: tar.TypeDir}},
		{hdr: tar.Header{Name: "bin/suid", Mode: 0o4755}, body: "#!/bin/sh\nid\n"},
		{hdr: tar.Header{Name: "bin/sgid", Mode: 0o2755}, body: "#!/bin/sh\nid\n"},
		{hdr: tar.Header{Name: "srv/", Mode: 0o755, Typeflag: tar.TypeDir}},
		{hdr: tar.Header{Name: "srv/shared/", Mode: 0o2775, Typeflag: tar.TypeDir}},
		{hdr: tar.Header{
			Name: "bin/capfile", Mode: 0o755,
			PAXRecords: map[string]string{"SCHILY.xattr.security.capability": capBlob()},
		}, body: "x"},
		{hdr: tar.Header{Name: "etc/", Mode: 0o755, Typeflag: tar.TypeDir}},
		{hdr: tar.Header{
			Name: "etc/plain", Mode: 0o644,
			PAXRecords: map[string]string{"SCHILY.xattr.user.testnote": "n"},
		}, body: "keep me"},
	}
}

// poisonCharDeviceLayer is the smallest layer that makes archive.Apply create a
// device node: dev/ plus a char device 1:3 (a typical /dev/null), plus one
// ordinary file so a partial application is observable.
func poisonCharDeviceLayer(t *testing.T) []tarEntryWith {
	t.Helper()
	return []tarEntryWith{
		{hdr: tar.Header{Name: "etc/", Mode: 0o755, Typeflag: tar.TypeDir}},
		{hdr: tar.Header{Name: "etc/hostname", Mode: 0o644}, body: "dev"},
		{hdr: tar.Header{Name: "dev/", Mode: 0o755, Typeflag: tar.TypeDir}},
		{hdr: tar.Header{Name: "dev/null", Mode: 0o666, Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}},
	}
}

// storeForPoisoned builds a store whose source is one layer built from entries,
// with the mkfs step stubbed out. The stub matters: these tests assert the CACHED
// RE, not an ext4, so mkfs.ext4's presence must not decide whether they run.
//
// The stub is the existing layout-test seam (store.run), used the same way
// newStoreForLayoutTest uses it; it does not bypass any pipeline stage other
// than invoking mke2fs.
func storeForPoisoned(t *testing.T, entries []tarEntryWith) (*Store, *fixtureSource) {
	t.Helper()
	root := reflinkTempDir(t)
	src := newFixtureSource(t, [][]tarEntry{{}}, representableUser(t, fixtureImageConfig()))
	src.layers = [][]byte{buildTarWith(t, entries)}

	store, err := New(Config{
		Root:            root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          src,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store.run = func(_ context.Context, name string, args ...string) error {
		if name != "mkfs.ext4" {
			return nil
		}
		out := args[len(args)-1]
		return os.WriteFile(out, []byte("stub ext4"), 0o644)
	}
	return store, src
}

// cachedTree is the tree the cache HOLDS for ref: <Root>/images/<key>/rootfs.
// Reading it back — rather than reading the staging tree the build happened to
// use — is what makes a "sanitise the wrong tree" implementation fail.
func cachedTree(t *testing.T, store *Store, ref domain.ImageRef) string {
	t.Helper()
	tree := filepath.Join(store.artifactDir(ref), "rootfs")
	if _, err := os.Lstat(tree); err != nil {
		t.Fatalf("the cache holds no tree at %q: %v", tree, err)
	}
	return tree
}

// readXattr returns the raw value of the named xattr, and whether it was present
// at all.
//
// The observation is `getfattr --only-values`: a real read of the inode through
// the kernel, needing no privilege, no mount and no new dependency (golang.org/x/sys
// is an INDIRECT require in go.mod:34, and promoting it would be a new direct
// dependency, which this change does not add).
//
// getfattr exits 0 with no output for a present-but-empty value, 1 with
// "No such attribute" for an absent one, and anything else is a real error. A
// MISSING getfattr is fatal, not a skip: a skipped capability assertion is the
// silent pass this suite exists to prevent.
func readXattr(t *testing.T, path, name string) (string, bool) {
	t.Helper()
	out, err := exec.Command("getfattr", "--absolute-names", "--only-values", "-n", name, "--", path).Output()
	if err == nil {
		return string(out), true
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("cannot run getfattr (needed to observe %s on %q): %v; install attr(1), "+
			"a skipped xattr assertion would hide a capability grant", name, path, err)
	}
	// getfattr reports an absent attribute on stderr and exits 1; the message
	// differs between attr versions ("No such attribute" / ENODATA), so both
	// spellings are accepted and anything else is a real failure.
	if strings.Contains(string(ee.Stderr), "No such attribute") ||
		strings.Contains(string(ee.Stderr), "ENODATA") ||
		strings.Contains(string(ee.Stderr), "Operation not supported") {
		return "", false
	}
	t.Fatalf("getfattr %s on %q: %v: %s", name, path, err, ee.Stderr)
	return "", false
}

// ---------------------------------------------------------------------------
// TestIngestStripsSetuidAndSetgid
// ---------------------------------------------------------------------------

// TestIngestStripsSetuidAndSetgid asserts, on the CACHED tree, that no extracted
// file or directory carries S_ISUID or S_ISGID, while the ordinary bits of those
// same entries are preserved.
//
// The mode is observed with os.Lstat on the cached path — no mount, no /proc, no
// privilege — so the assertion is about the inode the next sandbox will boot.
//
// THE MUTATION IT CATCHES: remove the setuid/setgid strip (sanitisePrivileged-
// Metadata no longer does chmod &^= S_ISUID|S_ISGID). The tar fixture writes
// 04755/02755/02775 and containerd lchmods them verbatim (tar.go:428), so all
// three subtests go red on that edit. Deleting the whole sanitise call reddens
// this and the capability test together.
func TestIngestStripsSetuidAndSetgid(t *testing.T) {
	requireApplyCapable(t)
	store, _ := storeForPoisoned(t, poisonedLayer(t))
	ref := mustRef(t, "fixture.test/poison:1")

	if _, err := store.Materialize(context.Background(), ref); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	tree := cachedTree(t, store, ref)

	cases := []struct {
		path string
		// wantPerm is what the entry must be left with: the permission bits minus
		// the privilege bits, everything else untouched.
		wantPerm os.FileMode
		what     string
	}{
		{"bin/suid", 0o755, "setuid-root file"},
		{"bin/sgid", 0o755, "setgid file"},
		{"srv/shared", 0o775, "setgid directory"},
	}
	for _, tc := range cases {
		p := filepath.Join(tree, tc.path)
		st, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("%s is not in the cached tree at %q: %v", tc.what, p, err)
		}
		if st.Mode()&os.ModeSetuid != 0 {
			t.Errorf("%s (%s) still has S_ISUID: mode = %#o", p, tc.what, st.Mode())
		}
		if st.Mode()&os.ModeSetgid != 0 {
			t.Errorf("%s (%s) still has S_ISGID: mode = %#o", p, tc.what, st.Mode())
		}
		if got := st.Mode().Perm(); got != tc.wantPerm {
			t.Errorf("%s mode = %#o, want %#o (the strip must remove ONLY the privilege bits)",
				p, got, tc.wantPerm)
		}
	}
}

// ---------------------------------------------------------------------------
// TestIngestDropsSecurityCapabilityXattr
// ---------------------------------------------------------------------------

// TestIngestDropsSecurityCapabilityXattr asserts, on the CACHED tree, that the
// security.capability xattr a layer placed on a file is gone, and that a user.*
// xattr on an ordinary file survives.
//
// The user.* survivor is what makes the test about ONE class of xattr rather
// than "xattrs are broken": an implementation that removed every xattr, or that
// failed to apply the layer at all, would pass the capability assertion while
// failing this one.
//
// THE MUTATION IT CATCHES: remove the xattr drop from sanitisePrivilegedMetadata
// (or the whole call). containerd sets security.capability from
// "SCHILY.xattr.security.capability" (tar.go:406-425) and refuses only
// "trusted." (tar_unix.go:135-141), so the xattr is present on disk before the
// strip and this test goes red without it.
//
// The xattr is expected to be UNREPRESENTABLE rather than merely unset: a
// file capability is PARSEABLE metadata and can be re-granted by anything holding
// CAP_SETFCAP (which the container's five capability sets include,
// payloads.go:545-560), so "clear it" is not the fix — "refuse it" is.
func TestIngestDropsSecurityCapabilityXattr(t *testing.T) {
	requireApplyCapable(t)
	store, _ := storeForPoisoned(t, poisonedLayer(t))
	ref := mustRef(t, "fixture.test/poison:1")

	if _, err := store.Materialize(context.Background(), ref); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	tree := cachedTree(t, store, ref)

	capFile := filepath.Join(tree, "bin/capfile")
	if _, err := os.Lstat(capFile); err != nil {
		t.Fatalf("bin/capfile is missing from the cached tree at %q: %v; a sanitise step must "+
			"strip metadata, not drop the file", capFile, err)
	}
	if v, ok := readXattr(t, capFile, "security.capability"); ok {
		t.Errorf("%s carries security.capability = %x after ingest; a file capability is a "+
			"privilege grant the image did not have to earn", capFile, v)
	}

	plain := filepath.Join(tree, "etc/plain")
	st, err := os.Lstat(plain)
	if err != nil {
		t.Fatalf("etc/plain is missing from the cached tree: %v", err)
	}
	if got := st.Mode().Perm(); got != 0o644 {
		t.Errorf("etc/plain mode = %#o, want 0644: an ordinary file must be untouched", got)
	}
	if v, ok := readXattr(t, plain, "user.testnote"); !ok || v != "n" {
		t.Errorf("etc/plain user.testnote = %q (present=%v), want \"n\": the strip must target "+
			"the security.* namespace, not every xattr", v, ok)
	}
}

// ---------------------------------------------------------------------------
// TestIngestRefusesCharDevice
// ---------------------------------------------------------------------------

// TestIngestRefusesCharDevice asserts the device refusal at the level this host
// can actually reach.
//
// WHAT CANNOT BE TESTED HERE, and why it is stated instead of skipped silently:
// a real device node cannot be created in this environment at all. mknod(2) is
// refused with EPERM both outside and inside `unshare -r` (verified:
// `unshare -r mknod ... c 1 3` → EPERM; SELinux is Enforcing and the sandbox has
// no CAP_MKNOD in the effective set). So a test that built a node would SKIP —
// and a skipped assertion is exactly the silent pass this suite exists to
// prevent. containerd cannot produce the node either, for the same reason plus
// its own: inside a user namespace it drops device entries by design
// (tar_unix.go:99-107, tar.go:246-249).
//
// So the refusal is asserted where the decision is MADE. StripPrivilegedMetadata
// delegates to sanitiseEntry, a pure function of (path, mode, rdev) — the same
// observation the walk makes — and the test feeds it the mode os.Lstat reports
// for a char device and for a block device. That is the production function, not
// a copy of it, so a mutation of the refusal reddens this test.
//
// The WALK half (that the node is unlinked before the error is returned, and that
// the build publishes nothing) cannot be asserted without a node; it is covered
// by the code path itself and is reported as a coverage gap, not claimed.
//
// THE MUTATION IT CATCHES: `if false {` around the device branch in
// sanitiseEntry, or changing its error to a non-wrapped one / nil. Verified: with
// the branch disabled this test fails; with it enabled it passes.
func TestIngestRefusesCharDevice(t *testing.T) {
	cases := []struct {
		name string
		mode os.FileMode
		rdev uint64
	}{
		{"character device (1:3, /dev/null)", os.ModeDevice | os.ModeCharDevice | 0o666, 0x103},
		{"block device (8:0, a disk)", os.ModeDevice | 0o660, 0x800},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := sanitiseEntry(pathEntry{path: "/rootfs/dev/x", mode: tc.mode, rdev: tc.rdev})
			if !errors.Is(err, ErrDeviceNodeInImage) {
				t.Fatalf("sanitiseEntry(%s) = %v, want it to wrap ErrDeviceNodeInImage so a "+
					"caller can tell a refused image from a registry or mkfs failure",
					tc.name, err)
			}
			// The message must name the node: an operator reading the create
			// failure needs to know which entry to fix.
			if !strings.Contains(err.Error(), "/rootfs/dev/x") {
				t.Errorf("error %q does not name the refused path", err)
			}
		})
	}
}

// TestIngestRefusesCharDeviceThroughTheBuild asserts the OTHER half of the same
// contract that this host CAN reach: when the sanitiser returns a device
// refusal, build() fails and publishes nothing.
//
// It injects the refusal through store.strip (the seam build uses) rather than
// through a device node, because no node can exist here. That means the test
// pins build()'s failure handling — removeStaging on a sanitiser error — and not
// the sanitiser's own device detection, which
// TestIngestRefusesCharDevice covers directly.
//
// THE MUTATION IT CATCHES: drop `removeStaging()` from the sanitise error branch
// in build (the staging directory then survives under images/, and the next
// build of the same ref adopts a half-applied, unsanitised tree).
func TestIngestRefusesCharDeviceThroughTheBuild(t *testing.T) {
	requireApplyCapable(t)
	store, _ := storeForPoisoned(t, poisonCharDeviceLayer(t))
	ref := mustRef(t, "fixture.test/devnode:1")

	refusal := fmt.Errorf("%w: /rootfs/dev/null (character device, rdev 1:3)", ErrDeviceNodeInImage)
	store.strip = func(string) error { return refusal }

	_, err := store.Materialize(context.Background(), ref)
	if !errors.Is(err, ErrDeviceNodeInImage) {
		t.Fatalf("Materialize with a refusing sanitiser = %v, want the refusal to propagate so "+
			"the operator sees an unacceptable image rather than a broken build", err)
	}
	assertNoCachedArtifact(t, store, ref)
}

// assertNoCachedArtifact fails unless the cache holds nothing for ref: neither a
// published directory nor a leftover staging directory (staging lives under the
// same parent as the final tree, by convention named ".building-*").
//
// It lists the parent instead of using filepath.Walk so a permission error on a
// device node inside a leftover staging tree cannot turn "the tree is still there"
// into a pass.
func assertNoCachedArtifact(t *testing.T, store *Store, ref domain.ImageRef) {
	t.Helper()
	dir := store.artifactDir(ref)
	if _, err := os.Lstat(dir); err == nil {
		t.Fatalf("the refused build left the published artifact directory %q behind; the "+
			"cache must hold no artifact for an image that was refused", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat %q: %v", dir, err)
	}

	entries, err := os.ReadDir(store.imageRoot())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		t.Fatalf("read %q: %v", store.imageRoot(), err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("the refused build left %d entries under %q: %v; staging must be removed on "+
			"every failure path", len(entries), store.imageRoot(), names)
	}
}
