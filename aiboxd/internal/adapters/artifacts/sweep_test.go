package artifacts

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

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

// seedSnapshotTree writes snapshots/<id>/rootfs.ext4 as Create would leave it.
func (h *snapshotTestStore) seedSnapshotTree(t *testing.T, snapshotID, content string) string {
	t.Helper()
	dir := h.store.snapshotDir(snapshotID)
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
	if err := os.MkdirAll(filepath.Join(h.store.root, tree, name), 0o755); err != nil {
		t.Fatalf("seed %s/%q: %v", tree, name, err)
	}
}

// TestSweepTransientKeepsTheIdSpacesApart is the keep-set defect: a name in one
// set must not protect the OTHER tree's entry of the same name.
func TestSweepTransientKeepsTheIdSpacesApart(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	// One name live as a SANDBOX, one live as a SNAPSHOT, each present in BOTH
	// trees. Only the tree its own id space names may keep it.
	shared := "sb-7f3a2c"
	sandboxLive := h.seedWritable(t, shared, "live sandbox")
	h.seedSnapshotTree(t, shared, "a snapshot id equal to a sandbox id")

	snapshotOnly := "snap-1"
	snapshotTreeKeep := h.seedSnapshotTree(t, snapshotOnly, "live snapshot")
	h.seedWritable(t, snapshotOnly, "a sandbox id equal to a snapshot id")

	removed, err := h.store.SweepTransient(ctx, []string{shared}, []string{snapshotOnly})
	if err != nil {
		t.Fatalf("SweepTransient: %v", err)
	}
	// Two entries go: the snapshot-directory copy of the sandbox name, and the
	// sandbox-directory copy of the snapshot name.
	if removed != 2 {
		t.Fatalf("SweepTransient removed %d entries, want 2 (each tree's foreign name): the keep "+
			"sets were conflated", removed)
	}
	if !fileExists(t, sandboxLive) {
		t.Errorf("%q was removed: %q is a LIVE sandbox id", sandboxLive, shared)
	}
	if fileExists(t, filepath.Join(h.store.snapshotDir(shared), "rootfs.ext4")) {
		t.Errorf("snapshots/%s survived because %q is a live SANDBOX id: a snapshot keep set does "+
			"not name sandboxes", shared, shared)
	}
	if !fileExists(t, snapshotTreeKeep) {
		t.Errorf("%q was removed: %q is a LIVE snapshot id", snapshotTreeKeep, snapshotOnly)
	}
	if fileExists(t, h.store.sandboxDir(snapshotOnly)) {
		t.Errorf("sandboxes/%s survived because %q is a live SNAPSHOT id", snapshotOnly, snapshotOnly)
	}
}

// TestSweepTransientValidatesEachTreeWithItsOwnRule: the snapshot tree accepts the
// ids a snapshot generator mints, which include '_' — the sandbox alphabet does
// not. A sweep that validated the snapshot tree with the sandbox rule reported an
// error (and stopped) on an id it should simply have removed, or — had the keep
// set named it — refused an entry it had just decided was live.
func TestSweepTransientValidatesEachTreeWithItsOwnRule(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	// An underscore id, DEAD in both trees: the sweep must remove it from the
	// snapshot tree. With the sandbox validator it reported
	// `snapshot_1 contains '_'` instead, which is a rule the snapshot tree does
	// not have.
	dead := "snapshot_1"
	if err := os.MkdirAll(h.store.snapshotDir(dead), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.store.sandboxDir(dead), 0o755); err != nil {
		t.Fatal(err)
	}

	removed, err := h.store.SweepTransient(ctx, nil, nil)
	if err != nil {
		t.Fatalf("SweepTransient over a snapshot id containing '_': %v — the snapshot tree was "+
			"validated with the sandbox alphabet", err)
	}
	if removed != 2 {
		t.Fatalf("removed %d entries, want 2", removed)
	}

	// The LIVE underscore snapshot is kept, unchanged.
	keep := "snapshot_keep"
	h.seedSnapshotTree(t, keep, "content")
	if _, err := h.store.SweepTransient(ctx, nil, []string{keep}); err != nil {
		t.Fatalf("SweepTransient keeping %q: %v", keep, err)
	}
	if !fileExists(t, filepath.Join(h.store.snapshotDir(keep), "rootfs.ext4")) {
		t.Fatalf("%q was removed although it is live", keep)
	}
}

// TestSweepTransientRefusesAForgedNameInEitherTree: the validators still guard the
// joined path. A name the tree's own rule rejects is refused with an error naming
// it, and the sweep stops rather than deleting something it could not check.
//
// The snapshot tree is where the rule MATTERS: its alphabet is wider (it allows
// '_' and everything the sandbox rule allows), so a forged name there is the one a
// sweep validated with the sandbox rule would have waved through.
func TestSweepTransientRefusesAForgedNameInEitherTree(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		tree string
		name string
	}{
		{snapshotTreeName, "snap one"},
		{snapshotTreeName, "snap:one"},
		{snapshotTreeName, "snap\tone"},
	} {
		h := newSnapshotTestStore(t)
		h.seedRawEntry(t, tc.tree, tc.name)
		n, err := h.store.SweepTransient(ctx, nil, nil)
		if err == nil {
			t.Errorf("SweepTransient with a forged entry %q under %s = nil error (removed %d), "+
				"want a refusal", tc.name, tc.tree, n)
		}
	}

	// A name that needs no filesystem entry to demonstrate: ".." cannot exist as
	// a directory (the kernel refuses it), so the rule is asserted directly on
	// both validators, and "../x" on the sandbox one — the tree whose entries are
	// joined under a client-chosen id.
	for _, name := range []string{"..", "../x", "a/b", `a\b`} {
		if err := validateSandboxDirName(name); err == nil {
			t.Errorf("validateSandboxDirName(%q) = nil, want a refusal", name)
		}
	}
	for _, name := range []string{"..", "../x", "a/b"} {
		if err := validateSnapshotDirName(name); err == nil {
			t.Errorf("validateSnapshotDirName(%q) = nil, want a refusal", name)
		}
	}
}
