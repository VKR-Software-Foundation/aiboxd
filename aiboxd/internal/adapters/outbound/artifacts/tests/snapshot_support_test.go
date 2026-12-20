package tests

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/artifacts/layout"
	"aiboxd/internal/adapters/outbound/artifacts/runner"
)

// ==== from snapshot_test.go ====
// snapshotTestStore wires a store whose cp is EMULATED (regular files at the
// destination), so the layout assertions run on any filesystem: Preserve is a
// rename and DiscardWritable is one unlink, while Reopen is the only part that
// needs the cloner seam.
//
// The emulated cp is also the seam that proves Reopen goes through the Cloner: a
// Reopen that copied by hand would leave cpCalls at zero.

// Shared fixtures for the snapshot, sweep and privileged-metadata suites: a store whose cp is emulated, and the seeding helpers.

type snapshotTestStore struct {
	store *artifacts.Store
	root  string
	// cpCalls records each cp argv, so the reflink claim is asserted rather
	// than inferred from a file's existence.
	cpCalls [][]string
}

func newSnapshotTestStore(t *testing.T) *snapshotTestStore {
	t.Helper()
	root := reflinkTempDir(t)
	h := &snapshotTestStore{root: root}
	store, err := artifacts.New(artifacts.Config{
		Root:            root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig())),
		Run: func(_ context.Context, name string, args ...string) error {
			if name != "cp" {
				return nil // mkfs is not under test
			}
			h.cpCalls = append(h.cpCalls, append([]string{name}, args...))
			dst := args[len(args)-1]
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			return os.WriteFile(dst, []byte("clone"), 0o644)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.store = store
	return h
}

// setRun rebuilds the store over the SAME root with run as its Config.Run. New
// derives the cloner from Run, so this swaps the reflink seam while preserving
// the files already seeded under the root.
func (h *snapshotTestStore) setRun(t *testing.T, run runner.Runner) {
	t.Helper()
	store, err := artifacts.New(artifacts.Config{
		Root:            h.root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig())),
		Run:             run,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.store = store
}

// sandboxDir is sandboxID's subtree under the same root the store uses.
func (h *snapshotTestStore) sandboxDir(sandboxID string) string {
	return layout.SandboxDir(h.root, sandboxID)
}

// snapshotDir is snapshotID's subtree under the same root the store uses.
func (h *snapshotTestStore) snapshotDir(snapshotID string) string {
	return layout.SnapshotDir(h.root, snapshotID)
}

// seedWritable writes a sandbox's artifact.ext4 and returns its path.
func (h *snapshotTestStore) seedWritable(t *testing.T, sandboxID, content string) string {
	t.Helper()
	p := filepath.Join(h.sandboxDir(sandboxID), "artifact.ext4")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

func fileExists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Stat(p)
	if err == nil {
		return true
	}
	if !os.IsNotExist(err) {
		t.Fatalf("stat %s: %v", p, err)
	}
	return false
}

func readPreservedFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

// seedSnapshotTree writes snapshots/<id>/rootfs.ext4 as Create would leave it.
func (h *snapshotTestStore) seedSnapshotTree(t *testing.T, snapshotID, content string) string {
	t.Helper()
	dir := h.snapshotDir(snapshotID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("seed snapshot dir %s: %v", dir, err)
	}
	p := filepath.Join(dir, "rootfs.ext4")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

// seedRawEntry creates <root>/<tree>/<name> as a bare directory, for a name no
// writer would produce and no id generator would validate.
func (h *snapshotTestStore) seedRawEntry(t *testing.T, tree, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(h.root, tree, name), 0o755); err != nil {
		t.Fatalf("seed %s/%q: %v", tree, name, err)
	}
}
