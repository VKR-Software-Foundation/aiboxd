package artifacts

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/layout"
	"aiboxd/internal/adapters/outbound/artifacts/runner"
	"aiboxd/internal/adapters/outbound/artifacts/testkit"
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

// The snapshot store's Create/Restore/Delete/Meta contract, including the name validator every snapshot path is built through.

// seedPreserved writes sandboxID's preserved disk (snapshot.ext4), which is the
// source Create reflinks. It mirrors what StopSandbox's Preserve leaves behind.
// copyCloner emulates cp by copying the source BYTES to the destination, so a
// test can assert on the content of what was reflinked. It is NOT the default:
// the shared snapshotTestStore cloner writes a placeholder, which is enough for
// argv assertions and would silently pass a broken size claim.
func copyCloner(t *testing.T) *Cloner {
	t.Helper()
	return NewCloner(func(_ context.Context, name string, args ...string) error {
		if name != "cp" {
			return nil
		}
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		b, err := os.ReadFile(args[len(args)-2])
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
}

// recordingCopyCloner is copyCloner that also appends to calls, so the argv
// assertion and the content assertion can be made in one test without swapping
// the seam between them.
func recordingCopyCloner(t *testing.T, h *snapshotTestStore) *Cloner {
	t.Helper()
	inner := copyCloner(t)
	return NewCloner(func(ctx context.Context, name string, args ...string) error {
		if name == "cp" {
			h.cpCalls = append(h.cpCalls, append([]string{name}, args...))
		}
		return inner.Clone(ctx, args[len(args)-2], args[len(args)-1])
	})
}

func (h *snapshotTestStore) seedPreserved(t *testing.T, sandboxID, content string) string {
	t.Helper()
	p := filepath.Join(h.store.sandboxDir(sandboxID), "snapshot.ext4")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

// TestSnapshotStoreCreateReflinksWritesMetaLastAndCleansPartial pins Create's
// whole contract.
func TestSnapshotStoreCreateReflinksWritesMetaLastAndCleansPartial(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	src := h.seedPreserved(t, "sb-1", "sandbox one disk")
	meta := []byte(`{"sourceSessionId":"sess_sb-1"}`)

	// Copy-through cloner for this test: the SIZE and the content claims are
	// about the file a client will boot, so the emulated cp must reproduce the
	// source rather than write a placeholder.
	h.store.cloner = recordingCopyCloner(t, h)

	size, err := h.store.Create(ctx, "snap-1", "sb-1", meta)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if want := int64(len("sandbox one disk")); size != want {
		t.Errorf("Create size = %d, want %d: the size describes the snapshot rootfs", size, want)
	}

	rootfs := filepath.Join(h.store.snapshotDir("snap-1"), "rootfs.ext4")
	metaPath := filepath.Join(h.store.snapshotDir("snap-1"), "meta.json")

	if len(h.cpCalls) != 1 {
		t.Fatalf("cp invocations = %d (%v), want exactly one reflink through the Cloner",
			len(h.cpCalls), h.cpCalls)
	}
	argv := h.cpCalls[0]
	if len(argv) != 4 || argv[1] != "--reflink=always" || argv[2] != src || argv[3] != rootfs {
		t.Fatalf("cp argv = %q, want cp --reflink=always %s %s", argv, src, rootfs)
	}
	if !fileExists(t, rootfs) {
		t.Fatalf("snapshot rootfs %q was not created", rootfs)
	}
	// The sandbox's own preserved disk is the SOURCE and must survive: it is
	// what a resume of the sandbox boots from after the snapshot is deleted.
	if !fileExists(t, src) {
		t.Fatalf("%q is gone after Create: an explicit snapshot must not consume the sandbox's disk", src)
	}
	if got := readPreservedFile(t, metaPath); got != string(meta) {
		t.Errorf("meta.json = %q, want the caller's bytes %q", got, meta)
	}

	// ORDERING: the manifest must be written only once the rootfs is complete.
	// The reflink runs through Config.Run, so an emulated cp can look at the
	// snapshot directory AT THAT MOMENT: a meta.json present there means it was
	// written before the disk finished. It inspects snap-2's OWN directory,
	// because snap-1's manifest is already legitimately there.
	snap2Dir := h.store.snapshotDir("snap-2")
	var metaDuringClone bool
	h.store.cloner = NewCloner(func(_ context.Context, name string, args ...string) error {
		if name != "cp" {
			return nil
		}
		if _, err := os.Stat(filepath.Join(snap2Dir, "meta.json")); err == nil {
			metaDuringClone = true
		}
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, []byte("second snapshot"), 0o644)
	})
	if _, err := h.store.Create(ctx, "snap-2", "sb-1", meta); err != nil {
		t.Fatalf("Create(snap-2): %v", err)
	}
	if metaDuringClone {
		t.Error("meta.json existed while the rootfs was still being cloned: the manifest " +
			"must be renamed into place AFTER the disk is complete")
	}
	if !fileExists(t, filepath.Join(h.store.snapshotDir("snap-2"), "meta.json")) {
		t.Error("meta.json was not written after a successful clone")
	}

	// PARTIAL CLEANUP: a clone that fails must leave no snapshot directory at
	// all — not an empty one, and not a rootfs with no manifest. The clone here
	// writes part of the destination and THEN fails, which is the shape that
	// leaves a file behind if Create does not clean up.
	h.store.cloner = NewCloner(func(_ context.Context, name string, args ...string) error {
		if name != "cp" {
			return nil
		}
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte("half"), 0o644); err != nil {
			return err
		}
		return &runner.CommandError{Name: name, Stderr: "No space left on device", Err: testkit.ErrFakeExit1}
	})
	if _, err := h.store.Create(ctx, "snap-3", "sb-1", meta); err == nil {
		t.Fatal("Create with a failing clone = nil error, want the clone's failure")
	}
	if fileExists(t, h.store.snapshotDir("snap-3")) {
		t.Errorf("%q survived a failed Create: a partial snapshot is a directory a client "+
			"can name and a restore would boot", h.store.snapshotDir("snap-3"))
	}

	// A source that does not exist is refused, and leaves nothing behind.
	h.store.cloner = NewCloner(nil)
	h.store.cloner = NewCloner(func(_ context.Context, name string, args ...string) error {
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, []byte("x"), 0o644)
	})
	if _, err := h.store.Create(ctx, "snap-4", "sb-no-disk", meta); err == nil {
		t.Fatal("Create for a sandbox with no preserved disk = nil error, want a refusal")
	}
	if fileExists(t, h.store.snapshotDir("snap-4")) {
		t.Errorf("%q survived a Create whose source was missing", h.store.snapshotDir("snap-4"))
	}

	// The ids are path components: an escaping one is refused by name.
	if _, err := h.store.Create(ctx, "..", "sb-1", meta); err == nil {
		t.Error("Create with snapshot id \"..\" = nil error, want a refusal")
	}
}

// TestSnapshotStoreRestoreCreatesWritable pins Restore.
func TestSnapshotStoreRestoreCreatesWritable(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	h.seedPreserved(t, "sb-1", "captured disk")
	if _, err := h.store.Create(ctx, "snap-1", "sb-1", []byte(`{}`)); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// The content the placeholder cloner wrote, which the immutability assertion
	// below compares against.
	const snapshotContent = "clone"
	h.cpCalls = nil
	// A copy-through cloner, so the immutability claim is about CONTENT (a
	// Restore that rewrote the snapshot would change the bytes) and not only
	// about the file's existence.
	h.store.cloner = recordingCopyCloner(t, h)

	src := filepath.Join(h.store.snapshotDir("snap-1"), "rootfs.ext4")
	want := filepath.Join(h.store.sandboxDir("sb-2"), "artifact.ext4")

	if got := readPreservedFile(t, src); got != snapshotContent {
		t.Fatalf("setup: snapshot content = %q, want %q", got, snapshotContent)
	}
	got, err := h.store.Restore(ctx, "snap-1", "sb-2")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got != want {
		t.Fatalf("Restore returned %q, want sb-2's writable %q", got, want)
	}
	if len(h.cpCalls) != 1 {
		t.Fatalf("cp invocations = %d (%v), want exactly one reflink", len(h.cpCalls), h.cpCalls)
	}
	argv := h.cpCalls[0]
	if len(argv) != 4 || argv[1] != "--reflink=always" || argv[2] != src || argv[3] != want {
		t.Fatalf("cp argv = %q, want cp --reflink=always %s %s", argv, src, want)
	}
	if !fileExists(t, want) {
		t.Fatalf("writable %q was not created", want)
	}
	// The snapshot is IMMUTABLE: it is neither consumed nor changed, so two
	// sandboxes can be created from it and its bytes survive both.
	if !fileExists(t, src) {
		t.Fatal("snapshot rootfs is gone after Restore: it must never be consumed")
	}
	if got := readPreservedFile(t, want); got != snapshotContent {
		t.Errorf("restored writable = %q, want the snapshot's bytes %q", got, snapshotContent)
	}
	if _, err := h.store.Restore(ctx, "snap-1", "sb-3"); err != nil {
		t.Fatalf("second Restore of the same snapshot: %v", err)
	}
	if got := readPreservedFile(t, src); got != snapshotContent {
		t.Errorf("snapshot rootfs = %q after two restores, want it unchanged", got)
	}

	// Reflink-unsupported propagates through Restore unchanged: the app (and
	// the HTTP layer) must be able to see the cause.
	h.store.cloner = NewCloner(func(_ context.Context, _ string, _ ...string) error {
		return &runner.CommandError{Name: "cp", Stderr: "Operation not supported", Err: testkit.ErrFakeExit1}
	})
	if _, err := h.store.Restore(ctx, "snap-1", "sb-4"); !errorsIsReflink(err) {
		t.Fatalf("Restore on a non-reflink filesystem = %v, want ErrReflinkUnsupported", err)
	}

	// A missing snapshot is refused rather than cloning nothing.
	h.store.cloner = NewCloner(nil)
	if _, err := h.store.Restore(ctx, "snap-missing", "sb-5"); err == nil {
		t.Fatal("Restore of a missing snapshot = nil error, want a refusal")
	}
	// Neither id may escape its tree.
	if _, err := h.store.Restore(ctx, "..", "sb-5"); err == nil {
		t.Error("Restore with snapshot id \"..\" = nil error, want a refusal")
	}
	if _, err := h.store.Restore(ctx, "snap-1", "../sb-5"); err == nil {
		t.Error("Restore with sandbox id \"../sb-5\" = nil error, want a refusal")
	}
}

// TestSnapshotStoreDeleteRemovesTree pins Delete: the snapshot directory is
// removed, a missing one is success (the caller asked for it gone and it is),
// and NOTHING in the sandbox tree is touched — the sandbox's own preserved disk
// is what a resume of that sandbox boots from.
func TestSnapshotStoreDeleteRemovesTree(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	h.seedPreserved(t, "sb-1", "sandbox disk")
	if _, err := h.store.Create(ctx, "snap-1", "sb-1", []byte(`{}`)); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := h.store.Create(ctx, "snap-2", "sb-1", []byte(`{}`)); err != nil {
		t.Fatalf("Create(snap-2): %v", err)
	}
	dir := h.store.snapshotDir("snap-1")

	if err := h.store.Delete(ctx, "snap-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if fileExists(t, dir) {
		t.Errorf("%q survived Delete", dir)
	}
	if !fileExists(t, h.store.snapshotDir("snap-2")) {
		t.Error("Delete(snap-1) removed snap-2: a delete must name one snapshot")
	}
	if !fileExists(t, filepath.Join(h.store.sandboxDir("sb-1"), "snapshot.ext4")) {
		t.Error("Delete removed the sandbox's own preserved disk: deleting a snapshot must not " +
			"break a resume of the sandbox it came from")
	}

	// Missing is success: a delete is the removal of a name, and a name that is
	// already gone is removed.
	if err := h.store.Delete(ctx, "snap-1"); err != nil {
		t.Errorf("second Delete = %v, want nil", err)
	}
	if err := h.store.Delete(ctx, "snap-never"); err != nil {
		t.Errorf("Delete of a missing snapshot = %v, want nil", err)
	}
	// And the id is refused when it would escape the tree.
	if err := h.store.Delete(ctx, ".."); err == nil {
		t.Error("Delete with id \"..\" = nil error, want a refusal: it would remove the " +
			"whole snapshot tree")
	}
}

// TestSnapshotStoreMetaIsJSONDocumented keeps the port's decision visible: meta
// is opaque to the adapter and is stored BYTE FOR BYTE, so the app owns the
// schema and the store never parses it. A test with valid JSON proves the round
// trip a client reads.
func TestSnapshotStoreMetaIsJSONDocumented(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	h.seedPreserved(t, "sb-1", "disk")

	meta := []byte(`{"id":"snap-1","status":"created","sizeBytes":4}`)
	if _, err := h.store.Create(ctx, "snap-1", "sb-1", meta); err != nil {
		t.Fatalf("Create: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(h.store.snapshotDir("snap-1"), "meta.json"))
	if err != nil {
		t.Fatalf("read meta.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("meta.json is not the caller's JSON: %v (%q)", err, raw)
	}
	if doc["id"] != "snap-1" {
		t.Errorf("meta.json id = %v, want snap-1", doc["id"])
	}
}

// ==== from resolvconf_test.go ====
// LIMITATION AND THE DEFECT CLASS THIS FILE EXISTS FOR, together, because the
// defect survived four rounds of green tests the same way egress did.
//
// Every assertion here is about the CONTENT OF THE FILE ON DISK inside the
// assembled container rootfs — the artifact that becomes vdb, whose '/' is what
// the container reads as /etc/resolv.conf. None of them proves a name resolves.
//
// A green run means "the nameserver is in the file the container reads", and
// NOTHING MORE. Whether `wget httpbin.org` actually resolves needs a live boot
// with a real privileged host, a real guest, a real container and a real wget;
// until that is run, DNS is unverified. This is the same distinction
// egress_policy_test.go:10-31 draws for packets, and it is here for the same
// reason: argv/content assertions are what made the previous DNS failures
// invisible.
//
// THE DEFECT: CreateSandboxRequest.Dns reaches the kata agent
// (payload_sandbox.go's CreateSandboxRequest, via resolverEntries), and kata
// 4.4.0's setup_guest_dns writes /run/kata-containers/sandbox/resolv.conf and
// bind-mounts it onto the GUEST's /etc/resolv.conf — in the AGENT's mount
// namespace. rustjail's init_rootfs privatises '/' and binds only spec.Root.Path
// plus spec.mounts, and containerSpec declares /proc /sys /dev /dev/pts /dev/shm
// /dev/mqueue only (payload_spec.go). So the agent's bind is invisible to the
// container, which read whatever the image shipped — and alpine:3.20 ships NO
// /etc/resolv.conf at all (verified against
// alpine-minirootfs-3.20.10-x86_64.tar.gz: no such member, and no symlink
// either). Hence `wget: bad address`.

// TestSnapshotDirNameRefusesEscapingIDs: validateSnapshotDirName is what every
// snapshot-subtree path is built through, so it has to refuse the names that
// would make a joined path name something other than one snapshot.
//
// "." and ".." are the destructive pair — a snapshot directory of ".." resolves
// to the tree root, and removing it wholesale would take every snapshot with it —
// and a separator escapes the subtree entirely. The accepted control proves the
// validator is not refusing everything.
func TestSnapshotDirNameRefusesEscapingIDs(t *testing.T) {
	store, err := New(Config{
		Root:            reflinkTempDir(t),
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, id := range []string{"", ".", "..", "a/b", `a\b`, "snap one", "snap\x00x"} {
		if _, err := store.snapshotPath(id); err == nil {
			t.Errorf("snapshotPath(%q) = nil error, want a refusal", id)
		}
	}
	// The generator's own output must pass: the validator cannot be so strict
	// that the ids this store is handed are unusable.
	for _, id := range []string{"snap-1", "sb-a7f3c2", "snapshot_2.1"} {
		got, err := store.snapshotPath(id)
		if err != nil {
			t.Errorf("snapshotPath(%q) = %v, want the named snapshot", id, err)
			continue
		}
		if want := filepath.Join(store.root, layout.SnapshotTreeName, id); got != want {
			t.Errorf("snapshotPath(%q) = %q, want %q", id, got, want)
		}
	}
}
