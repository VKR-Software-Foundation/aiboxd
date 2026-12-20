package artifacts

import (
	"aiboxd/internal/shared/image"
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The snapshot, resolvconf, sweep and privileged-metadata tests drive the store
// through package-private constructors (newSnapshotTestStore, seedSnapshotTree,
// newStoreWithResolvers) and assert the exact tree and xattr state left behind.
// They are grouped by behaviour, not by source file.

// ==== from snapshot_test.go ====
// snapshotTestStore wires a store whose cp is EMULATED (regular files at the
// destination), so the layout assertions run on any filesystem: Preserve is a
// rename and DiscardWritable is one unlink, while Reopen is the only part that
// needs the cloner seam.
//
// The emulated cp is also the seam that proves Reopen goes through the Cloner: a
// Reopen that copied by hand would leave cpCalls at zero.

// The image rootfs carries the resolvers as nameserver lines, root-owned 0644, in order, replacing a symlinked file rather than following it.

// resolvconfPathInTree is where the file must appear, relative to the assembled
// rootfs. Named once so a test cannot pass against a differently-spelled path
// that the container would never read.
const resolvconfPathInTree = "etc/resolv.conf"

// tarTypeSymlink is tar.TypeSymlink spelled once, so the fixture does not
// depend on the caller remembering the constant's package.
const tarTypeSymlink = tar.TypeSymlink

// testResolvRef is the ref every test here builds. One value, so a test cannot
// assert against a directory the store never wrote.
func testResolvRef(t *testing.T) image.ImageRef { return mustRef(t, "registry.test/team/app:1") }

// ownerOf returns a file's uid and gid.
func ownerOf(t *testing.T, info os.FileInfo) (uint32, uint32) {
	t.Helper()
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no syscall.Stat_t for %v; this test needs a Linux host", info.Name())
	}
	return st.Uid, st.Gid
}

// mustLinkTarget is the link text of rootfs/etc/resolv.conf, for the failure
// messages. It is only called after a test has established the path IS a link.
func mustLinkTarget(t *testing.T, tree string) string {
	t.Helper()
	target, err := os.Readlink(filepath.Join(tree, resolvconfPathInTree))
	if err != nil {
		return "<unreadable: " + err.Error() + ">"
	}
	return target
}

// newStoreWithResolvers is newTestStore with the resolver list the composition
// root passes: the SAME []string that reaches GuestSpec.DNS and hence
// CreateSandboxRequest.dns, not a second spelling of the addresses.
func newStoreWithResolvers(t *testing.T, src *fixtureSource, resolvers []string) *Store {
	t.Helper()
	root := reflinkTempDir(t)
	store, err := New(Config{
		Root:            root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          src,
		Resolvers:       resolvers,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return store
}

// buildTree returns the assembled rootfs directory of a built artifact.
//
// It reaches the tree the only way a test can: the store publishes
// <Root>/images/<name>/rootfs beside the packed ext4 (artifacts.go:304, :379),
// so reading it is reading the exact tree mkfs.ext4 was handed.
func buildTree(t *testing.T, store *Store, ref image.ImageRef) string {
	t.Helper()
	if _, err := store.Materialize(context.Background(), ref); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	return filepath.Join(store.artifactDir(ref), "rootfs")
}

// readResolvconf returns the file's bytes and its lstat, failing when the path
// is absent — absence is the defect, so it must never be a silent skip.
func readResolvconf(t *testing.T, tree string) ([]byte, os.FileInfo) {
	t.Helper()
	p := filepath.Join(tree, resolvconfPathInTree)
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatalf("the container rootfs has no %s: %v (the container would read "+
			"whatever the image shipped, which for alpine:3.20 is nothing)", resolvconfPathInTree, err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", resolvconfPathInTree, err)
	}
	return data, info
}

// TestRootfsCarriesTheResolversAsNameserverLines is the primary assertion: the
// assembled container rootfs has /etc/resolv.conf and it names the resolvers.
//
// Mutation: remove the write from build() (or guard it out) -> RED, "the
// container rootfs has no etc/resolv.conf".
func TestRootfsCarriesTheResolversAsNameserverLines(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newStoreWithResolvers(t, src, []string{"203.0.113.9"})

	tree := buildTree(t, store, testResolvRef(t))
	data, info := readResolvconf(t, tree)

	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("%s is a symlink to %q, want a regular file: a link resolves "+
			"relative to the container's '/' and, if dangling, is the same "+
			"\"bad address\" as no file at all", resolvconfPathInTree, mustLinkTarget(t, tree))
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s mode = %v, want a regular file", resolvconfPathInTree, info.Mode())
	}
	want := "nameserver 203.0.113.9"
	if !strings.Contains(string(data), want+"\n") {
		t.Fatalf("%s = %q, want it to contain %q as a line", resolvconfPathInTree, data, want)
	}
}

// TestRootfsResolvconfIsMode0644 pins the mode. resolfconf is read by libc and
// by every unprivileged process in the image, so it must be world-readable;
// 0755 would make it executable for no reason and 0600 would break non-root
// containers, which is the common case (`USER nobody`).
//
// Mutation: write the file with 0o755 (or 0o600) -> RED on the mode line; the
// write used to go through a helper whose mode literal is the thing under test.
func TestRootfsResolvconfIsMode0644(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newStoreWithResolvers(t, src, []string{"203.0.113.9"})

	tree := buildTree(t, store, testResolvRef(t))
	_, info := readResolvconf(t, tree)

	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("%s mode = %04o, want 0644", resolvconfPathInTree, got)
	}
}

// TestRootfsResolvconfIsOwnedByRoot: the file is in the image rootfs, and the
// image root filesystem's owner is root. A file owned by the image's user could
// be rewritten by the container's own process, so a compromised workload could
// point the sandbox's resolver anywhere for the next exec.
//
// Mutation: chown the file to the image's user -> RED.
func TestRootfsResolvconfIsOwnedByRoot(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newStoreWithResolvers(t, src, []string{"203.0.113.9"})

	tree := buildTree(t, store, testResolvRef(t))
	_, info := readResolvconf(t, tree)

	uid, gid := ownerOf(t, info)
	if uid != 0 || gid != 0 {
		t.Fatalf("%s owner = %d:%d, want 0:0", resolvconfPathInTree, uid, gid)
	}
}

// TestMultipleResolversKeepTheirOrder: resolv.conf is tried front to back, and
// the -dns flag's whole shape exists to preserve the operator's fallback order
// (backend_dns.go dnsValue). Reordering, sorting or de-duplicating here would
// quietly override that choice.
//
// Mutation: sort the resolvers (or iterate a map) -> RED, because the test
// expects the caller's order and the caller deliberately supplies them
// out of address order.
func TestMultipleResolversKeepTheirOrder(t *testing.T) {
	requireApplyCapable(t)
	resolvers := []string{"198.51.100.2", "203.0.113.9", "192.0.2.53"}
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newStoreWithResolvers(t, src, resolvers)

	tree := buildTree(t, store, testResolvRef(t))
	data, _ := readResolvconf(t, tree)

	// Built from the caller's slice, not from a literal: an assertion that
	// restates the addresses could agree with whatever the code wrote.
	var want strings.Builder
	for _, r := range resolvers {
		want.WriteString("nameserver " + r + "\n")
	}
	if got := string(data); got != want.String() {
		t.Fatalf("%s = %q, want exactly %q (one ordered nameserver line per "+
			"resolver, and nothing else)", resolvconfPathInTree, got, want.String())
	}
}

// TestASymlinkedResolvconfIsReplacedNotFollowed: an image that ships
// /etc/resolv.conf as a symlink (an Alpine derivative pointing at
// /run/systemd/resolve/stub-resolv.conf is the realistic case) must end up with
// a REGULAR file at that path.
//
// Two distinct failures are asserted against:
//
//   - following the link: os.WriteFile would create the TARGET, so the
//     container's /etc/resolv.conf stays a symlink to a path that only exists
//     while systemd-resolved is running — in practice dangling, and a dangling
//     resolv.conf is "bad address" again. Also the write would land outside the
//     path the image intended to describe.
//   - keeping the link and refusing: a silent no-op, which is the defect.
//
// Mutation: write with os.WriteFile (follows the link) instead of removing the
// link first -> RED on both "still a symlink" and "the link's target was
// created".
func TestASymlinkedResolvconfIsReplacedNotFollowed(t *testing.T) {
	requireApplyCapable(t)

	// The symlink target is INSIDE the tree so that following it is observable
	// here rather than by root at /run. The build creates the target's PARENT
	// directory (the mimicry of an image that ships /run/systemd/resolve/), so a
	// write that follows the link succeeds and creates the target — which is the
	// failure this asserts against. The target itself does not exist before the
	// build: a symlink to a missing path is precisely the dangling case.
	const linkTarget = "/run/systemd/resolve/stub-resolv.conf"
	const linkTargetDir = "run/systemd/resolve"
	layers := fixtureLayers()
	layers[0] = append(layers[0],
		tarEntry{name: linkTargetDir + "/", mode: 0o755},
		tarEntry{
			name:     "etc/resolv.conf",
			mode:     0o777,
			typeflag: tarTypeSymlink,
			linkname: linkTarget,
		},
	)

	src := newFixtureSource(t, layers, representableUser(t, fixtureImageConfig()))
	store := newStoreWithResolvers(t, src, []string{"203.0.113.9"})
	tree := buildTree(t, store, testResolvRef(t))

	p := filepath.Join(tree, resolvconfPathInTree)
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatalf("lstat %s: %v", resolvconfPathInTree, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("%s is STILL a symlink to %q: the container would follow it to a "+
			"target that does not exist in the guest, which reads as the original "+
			"\"bad address\"", resolvconfPathInTree, mustLinkTarget(t, tree))
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s mode = %v, want a regular file (the symlink must be "+
			"REPLACED, not followed)", resolvconfPathInTree, info.Mode())
	}

	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", resolvconfPathInTree, err)
	}
	if want := "nameserver 203.0.113.9\n"; string(data) != want {
		t.Fatalf("%s = %q, want %q at the LINK's path", resolvconfPathInTree, data, want)
	}

	// The follow-the-link failure, asserted directly: writing through the link
	// creates the resolved target. Its absence is what distinguishes "replaced"
	// from "written through".
	followed := filepath.Join(tree, strings.TrimPrefix(linkTarget, "/"))
	if _, err := os.Lstat(followed); err == nil {
		t.Fatalf("the symlink's target %q was CREATED: the write followed the "+
			"link instead of replacing it, so %s in the container is still a "+
			"dangling symlink", linkTarget, resolvconfPathInTree)
	} else if !os.IsNotExist(err) {
		t.Fatalf("lstat %s: %v", followed, err)
	}
}

// TestNoResolversWritesNothingAndLeavesTheImageFileAlone: with an empty list
// the artifact must not gain a resolv.conf, and an image that DID ship one must
// keep it verbatim.
//
// Writing an empty file instead would SHADOW a valid image file with one that
// names no server — the sandbox would look provisioned and resolve nothing. The
// honest answer for "no resolvers" is to leave the image as the image is (and
// rely on the startup refusal in backend_dns.go, which makes an empty list
// unreachable from the real backend anyway).
//
// Mutation: write the file unconditionally, even when the list is empty -> RED
// on "an image file was overwritten" (and on "a file appeared in an image that
// had none").
func TestNoResolversWritesNothingAndLeavesTheImageFileAlone(t *testing.T) {
	requireApplyCapable(t)

	const shipped = "nameserver 192.0.2.53\noptions timeout:2\n"
	layers := fixtureLayers()
	layers[0] = append(layers[0], tarEntry{
		name: "etc/resolv.conf", mode: 0o644, body: shipped,
	})

	t.Run("image ships a resolv.conf", func(t *testing.T) {
		src := newFixtureSource(t, layers, representableUser(t, fixtureImageConfig()))
		store := newStoreWithResolvers(t, src, nil)
		tree := buildTree(t, store, testResolvRef(t))

		data, info := readResolvconf(t, tree)
		if string(data) != shipped {
			t.Fatalf("%s = %q, want the image's own %q: an empty resolver "+
				"list must not shadow a valid image file", resolvconfPathInTree, data, shipped)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Fatalf("%s mode = %04o, want the image's 0644 untouched", resolvconfPathInTree, got)
		}
	})

	t.Run("image ships none", func(t *testing.T) {
		src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
		store := newStoreWithResolvers(t, src, nil)
		tree := buildTree(t, store, testResolvRef(t))

		p := filepath.Join(tree, resolvconfPathInTree)
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("lstat %s = %v, want ENOENT: no resolvers means NO file, "+
				"not an empty one", resolvconfPathInTree, err)
		}
	})
}

// TestTheGuestSideKataWriteNeedsNothingFromTheArtifact records the decision the
// brief asks for, as an executable statement rather than a comment: this
// artifact does NOT try to satisfy kata's guest-side gate.
//
// kata's setup_guest_dns only acts when the GUEST rootfs has
// /etc/resolv.conf (fs::metadata(dst); is_err -> return Ok(())). The guest
// rootfs is p1.erofs, a SHARED READ-ONLY artifact, so writing into it
// per-sandbox is wrong and out of scope. It is also unnecessary: the container's
// own file is what the container reads, and that file is now authoritative.
//
// Mutation: none — this asserts an absence (the store must not touch the guest
// rootfs), and the test fails if step 2 ever grows a write there.
func TestTheGuestSideKataWriteNeedsNothingFromTheArtifact(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	root := reflinkTempDir(t)

	// A stand-in guest rootfs the store is pointed at. It must be byte-identical
	// after a build: the artifact pipeline's only input is the OCI image.
	guestFS := filepath.Join(root, "p1.erofs")
	if err := os.WriteFile(guestFS, []byte("read-only guest rootfs"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := New(Config{
		Root:            filepath.Join(root, "cache"),
		KernelPath:      testKernelPath,
		GuestRootFSPath: guestFS,
		Source:          src,
		Resolvers:       []string{"203.0.113.9"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := store.Materialize(context.Background(), testResolvRef(t)); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	got, err := os.ReadFile(guestFS)
	if err != nil {
		t.Fatalf("read guest rootfs: %v", err)
	}
	if string(got) != "read-only guest rootfs" {
		t.Fatalf("the guest rootfs was MODIFIED by the build (%q): it is a shared "+
			"read-only artifact and nothing per-sandbox may write into it", got)
	}
}

// ==== from sweep_test.go ====
// The sweep deletes by NAME, and the two trees it walks are different id spaces:
// sandboxes/<name> is keyed by a sandbox id ([A-Za-z0-9.-], the jailer's
// alphabet) and snapshots/<name> by a snapshot id (which also allows '_', because
// the snapshot generator mints those). Conflating the two was two defects:
//
//   - a snapshot id in the SNAPSHOT set kept the SANDBOX directory of the same
//     name, and a sandbox id in the SANDBOX set kept a snapshot directory, so a
//     dead entry survived the reclaim that exists to remove it;
//   - both trees were validated with the sandbox rule, so a live snapshot whose id
//     contains '_' would be recognised by the keep check and then REFUSED by the
//     validator had it ever needed to be created — and a sweep that validates with
//     the wrong rule reports a forged name for a directory the other rule allows.
