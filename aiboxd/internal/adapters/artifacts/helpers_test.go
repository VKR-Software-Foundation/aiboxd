package artifacts

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/domain"
)

// newTestStore builds a Store over a fresh root with the fixture source, the
// real exec runner (so mkfs.ext4 actually runs — that is the point of the
// ext4 test) and the fixture's ordering hook.
func newTestStore(t *testing.T, src *fixtureSource) *Store {
	t.Helper()
	return newTestStoreWithPolicy(t, src, domain.DefaultUserGroupPolicy)
}

// newTestStoreWithPolicy builds a Store over a fresh root with the fixture
// source, the real exec runner (so mkfs.ext4 actually runs — that is the point
// of the ext4 test) and the fixture's ordering hook.
func newTestStoreWithPolicy(t *testing.T, src *fixtureSource, policy domain.UserGroupPolicy) *Store {
	t.Helper()
	root := reflinkTempDir(t)
	store, err := New(Config{
		Root:            root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          &recordingSource{fixtureSource: src},
		UserGroupPolicy: policy,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return store
}

// recordingSource wraps the fixture so layer applications are counted as they
// happen (layerBlob.read is called immediately before Apply).
type recordingSource struct {
	*fixtureSource
}

func (r *recordingSource) pull(ctx context.Context, ref domain.ImageRef) (domain.ImageConfig, []layerBlob, error) {
	cfg, blobs, err := r.fixtureSource.pull(ctx, ref)
	if err != nil {
		return cfg, nil, err
	}
	wrapped := make([]layerBlob, len(blobs))
	for i, b := range blobs {
		b := b
		wrapped[i] = layerBlob{index: b.index, read: func() ([]byte, error) {
			r.fixtureSource.recordLayerApply(b.index)
			return b.read()
		}}
	}
	return cfg, wrapped, nil
}

// parseDebugfsOwner reads the "User:  N   Group:  N" line of `debugfs stat`.
func parseDebugfsOwner(t *testing.T, out string) (uint32, uint32) {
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

// canChownTo reports whether this process can chown a file it owns to uid:gid.
// It is the honest probe for "does the user namespace map this id", which
// decides whether an ownership assertion is about the pipeline or about the
// sandbox we happen to run in.
func canChownTo(uid, gid int) bool {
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

// requireApplyCapable skips t when this process cannot chown to arbitrary uids,
// which archive.Apply needs to preserve a layer's ownership. Mirrors
// demo/internal/layers/apply_test.go:13-28: run `unshare -r go test ./...`
// when not root.
func requireApplyCapable(t *testing.T) {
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

// errFakeExit1 stands in for cp's exit status in the failure-path test.
var errFakeExit1 = errors.New("exit status 1")

func errorsIsReflink(err error) bool { return errors.Is(err, ErrReflinkUnsupported) }

// reflinkTempDir returns a temp directory under the repository home tree.
//
// It deliberately does NOT use t.TempDir() blindly: /tmp is tmpfs in this
// environment and tmpfs cannot reflink. The home tree is btrfs here. Override
// with AIBOXD_REFLINK_TMPDIR when the layout differs.
func reflinkTempDir(t *testing.T) string {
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

// requireReflink skips t when dir's filesystem cannot satisfy
// `cp --reflink=always`. The probe is the very command the pipeline runs, so
// the skip condition cannot drift from the thing under test.
func requireReflink(t *testing.T, dir string) {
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
