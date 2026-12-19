package firecracker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestStagedKernelIsARealFileNotASymlink is §4.
//
// os.Link does not dereference: hard-linking a symlinked kernel stages a copy of
// the SYMLINK. The demo's vmlinux.container IS a symlink into the kata root/
// tree (run.sh:377-380), so on a filesystem where the link branch is taken the
// jail would hold a relative link pointing at a host path that does not exist
// inside the chroot -- and Firecracker could not open `/vmlinux`.
//
// It did not fire in the first real boot only because /var/home (dev 55) and
// /var/lib (dev 53) differ, forcing the copy branch. That makes the behaviour
// depend on which filesystem the operator chose, which is not a property this
// adapter may have.
//
// Mutation that must turn this red: keep the unconditional os.Link(src, dst) in
// linkOrCopy.
func TestStagedKernelIsARealFileNotASymlink(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Dir(h.spec.KernelPath)

	// A kernel behind a RELATIVE symlink, exactly like vmlinux.container.
	target := writeFile(t, dir, "vmlinux.real", "kernel-bytes-through-the-link")
	link := filepath.Join(dir, "vmlinux.container")
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the source %s is not a symlink: %v", link, err)
	}

	spec := h.spec
	spec.KernelPath = link
	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}

	staged := filepath.Join(h.sandboxDir, "root", "vmlinux")
	fi, err := os.Lstat(staged)
	if err != nil {
		t.Fatalf("staged kernel %s: %v", staged, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		dest, _ := os.Readlink(staged)
		t.Fatalf("staged kernel %s is a symlink (to %q), not a file: the chroot cannot "+
			"follow it and Firecracker cannot open /vmlinux", staged, dest)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("staged kernel %s has mode %v, want a regular file", staged, fi.Mode())
	}
	body, err := os.ReadFile(staged)
	if err != nil {
		t.Fatalf("read staged kernel: %v", err)
	}
	if string(body) != "kernel-bytes-through-the-link" {
		t.Fatalf("staged kernel content = %q, want the symlink TARGET's content", body)
	}
}

// TestStagedRootFSFollowsASymlink: the same rule for the guest rootfs, because
// nothing in the layout stops an operator from pointing -rootfs at a link.
func TestStagedRootFSFollowsASymlink(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Dir(h.spec.KernelPath)

	rootfsTarget := writeFile(t, dir, "p1.real.erofs", "erofs-through-the-link")
	rootfsLink := filepath.Join(dir, "p1.link.erofs")
	if err := os.Symlink(filepath.Base(rootfsTarget), rootfsLink); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	spec := h.spec
	spec.RootFSPath = rootfsLink

	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	staged := filepath.Join(h.sandboxDir, "root", "rootfs.erofs")
	fi, err := os.Lstat(staged)
	if err != nil {
		t.Fatalf("staged rootfs %s: %v", staged, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("staged rootfs %s is a symlink, want a regular file", staged)
	}
	body, err := os.ReadFile(staged)
	if err != nil || string(body) != "erofs-through-the-link" {
		t.Fatalf("staged rootfs content = %q (%v), want the target's content", body, err)
	}
}
