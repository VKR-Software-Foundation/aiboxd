package testkit

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/disk"
	"aiboxd/internal/adapters/outbound/artifacts/layout"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// ReadFile reads p as a string or fails the test.
func ReadFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

// EqualStrings compares two string slices element-wise.
func EqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// AssertInImage fails unless path exists in the ext4 image at image. It reads
// the entry's owner via InImageOwner, which also fails when the path is absent.
func AssertInImage(t *testing.T, image, path string) {
	t.Helper()
	InImageOwner(t, image, path)
}

// InImageOwner returns the uid and gid of path in the ext4 image, read with
// debugfs (no mount, so no privilege and no loop device).
func InImageOwner(t *testing.T, image, path string) (uint32, uint32) {
	t.Helper()
	out, err := exec.Command("debugfs", "-R", "stat "+path, image).CombinedOutput()
	if err != nil {
		t.Fatalf("debugfs stat %s in %s: %v: %s", path, image, err, out)
	}
	s := string(out)
	if strings.Contains(s, "File not found") {
		t.Fatalf("%s is NOT in the built image: the artifact does not carry it "+
			"(debugfs: %s)", path, strings.TrimSpace(s))
	}
	return ParseDebugfsOwner(t, s)
}

// ParseDebugfsOwner reads the "User:  N   Group:  N" line of `debugfs stat`.
func ParseDebugfsOwner(t *testing.T, out string) (uint32, uint32) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "User:") {
			continue
		}
		fields := strings.Fields(line)
		// "User:", "<uid>", "Group:", "<gid>", ...
		if len(fields) < 4 || fields[2] != "Group:" {
			break
		}
		uid, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil {
			t.Fatalf("parse uid from %q: %v", line, err)
		}
		gid, err := strconv.ParseUint(fields[3], 10, 32)
		if err != nil {
			t.Fatalf("parse gid from %q: %v", line, err)
		}
		return uint32(uid), uint32(gid)
	}
	t.Fatalf("debugfs stat output has no User/Group line:\n%s", out)
	return 0, 0
}

// CanChownTo reports whether this process can chown a file it owns to uid:gid.
// It is the honest probe for "does the user namespace map this id", which
// decides whether an ownership assertion is about the pipeline or about the
// sandbox we happen to run in.
func CanChownTo(uid, gid int) bool {
	dir, err := os.MkdirTemp("", "chown-probe-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "probe")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		return false
	}
	return os.Chown(p, uid, gid) == nil
}

// RequireApplyCapable skips t when this process cannot chown to arbitrary uids,
// which containerd's archive.Apply needs to preserve a layer's ownership.
// Mirrors demo/internal/layers/apply_test.go:13-28: run `unshare -r go test
// ./...` when not root.
func RequireApplyCapable(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "probe")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(p, 0, 0); err != nil {
		t.Skipf("cannot chown in this environment (%v); run `unshare -r go test ./...`", err)
	}
}

// ErrFakeExit1 stands in for cp's exit status in the failure-path tests.
var ErrFakeExit1 = errors.New("exit status 1")

// ErrorsIsReflink reports whether err wraps disk.ErrReflinkUnsupported.
func ErrorsIsReflink(err error) bool { return errors.Is(err, disk.ErrReflinkUnsupported) }

// ReflinkTempDir returns a temp directory under the repository home tree.
//
// It deliberately does NOT use t.TempDir() blindly: /tmp is tmpfs in this
// environment and tmpfs cannot reflink. The home tree is btrfs here. Override
// with AIBOXD_REFLINK_TMPDIR when the layout differs.
func ReflinkTempDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("AIBOXD_REFLINK_TMPDIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatalf("UserHomeDir: %v", err)
		}
		base = filepath.Join(home, ".cache", "aiboxd-artifact-tests")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", base, err)
	}
	dir, err := os.MkdirTemp(base, "artifacts-")
	if err != nil {
		t.Fatalf("MkdirTemp in %s: %v", base, err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// RequireReflink skips t when dir's filesystem cannot satisfy
// `cp --reflink=always`. The probe is the very command the pipeline runs, so
// the skip condition cannot drift from the thing under test.
func RequireReflink(t *testing.T, dir string) {
	t.Helper()
	src := filepath.Join(dir, "reflink-probe-src")
	dst := filepath.Join(dir, "reflink-probe-dst")
	if err := os.WriteFile(src, []byte("probe"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(src)
	defer os.Remove(dst)
	if out, err := exec.Command("cp", "--reflink=always", src, dst).CombinedOutput(); err != nil {
		t.Skipf("filesystem at %s does not support reflink (cp --reflink=always: %v: %s); "+
			"set AIBOXD_REFLINK_TMPDIR to a btrfs/xfs directory", dir, err, out)
	}
}

// MknodChar creates a character device node at path, major:minor, with the given
// permission bits.
//
// It exists so a test can build the node where containerd would have built it.
// It uses the stdlib's syscall.Mknod, so nothing is added to go.mod.
func MknodChar(path string, major, minor uint32, perm uint32) error {
	return syscall.Mknod(path, syscall.S_IFCHR|perm, int(Mkdev(major, minor)))
}

// Mkdev encodes major:minor as a Linux dev_t (glibc's gnu_dev_makedev): minor
// bits 0-7 and 20-31, major bits 8-19 and 32-63.
func Mkdev(major, minor uint32) uint64 {
	return uint64(minor&0xff) | uint64(major&0xfff)<<8 |
		uint64(minor&^0xff)<<12 | uint64(major&^0xfff)<<32
}

// The two deployment assets every test store is built with. They are host
// paths, never paths an image supplies: -kernel and -rootfs name files the
// operator has, and the store's job is to report them, not to invent them.
const (
	TestKernelPath      = "/opt/kata/vmlinux.container"
	TestGuestRootFSPath = "/opt/kata/p1.erofs"
)

// RepresentableUser is the User to give a fixture whose test is NOT about
// ownership: the configured one when this environment can chown to it, and root
// otherwise. A user namespace with one subuid/subgid range maps only 0:0, so a
// fixture that insists on 1000:42 would fail on the environment rather than on
// the pipeline under test.
func RepresentableUser(t *testing.T, cfg image.ImageConfig) image.ImageConfig {
	t.Helper()
	uid, gid, err := cfg.UserIDs(kernel.DefaultUserGroupPolicy)
	if err != nil {
		t.Fatalf("UserIDs: %v", err)
	}
	if !CanChownTo(int(uid), int(gid)) {
		cfg.User = ""
	}
	return cfg
}

// TreeSnapshot lists every path under dir, relative to it, sorted. It is the
// evidence for "nothing was left behind": an absent dir and an empty dir are the
// same answer.
func TreeSnapshot(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			return relErr
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("walk %q: %v", dir, err)
	}
	return out
}

// EqualStringSlices compares two snapshots element-wise; both are sorted by
// filepath.Walk's lexical order.
func EqualStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The subtrees, so a test names the directory it means rather than a literal.
// ImageTreeRoot and SandboxTreeRoot take the root rather than a store, because
// the root package's Store is not importable from here (that would be a cycle).
func ImageTreeRoot(root string) string   { return layout.ImageRoot(root) }
func SandboxTreeRoot(root string) string { return layout.SandboxRoot(root) }

// Escapes reports whether a filepath.Rel result leaves its parent: it is ".." or
// starts with "../". Testing for a ".." PREFIX instead would reject a legal
// filename that merely begins with dots, such as "...x".
func Escapes(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// AssertInside fails unless child is strictly inside parent.
func AssertInside(t *testing.T, child, parent, what string) {
	t.Helper()
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("%s = %q is not inside %q (rel=%q, err=%v)", what, child, parent, rel, err)
	}
}

// ArtifactPath is the packed image's path inside a cache directory.
func ArtifactPath(dir string) string { return filepath.Join(dir, "rootfs.ext4") }

// Artifact is re-exported so a test names one type for the boot paths.
type Artifact = sandbox.Artifact
