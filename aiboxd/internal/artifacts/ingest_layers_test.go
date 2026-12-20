package artifacts

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The materialisation tests drive the store through package-private helpers
// (newTestStore, newFixtureSource, layerBlob, applyLayers) and assert the exact
// on-disk layout, including the mknod/chown paths that cannot be reached from
// an exported API.
// They are grouped by behaviour, not by source file.

// ==== from artifacts_test.go ====
// ---------------------------------------------------------------------------
// Fixtures
//
// Layers are built in-process with archive/tar, so no test needs a registry or
// the network. The demo drives the same pipeline from a directory of tars
// (demo/cmd/ingest/main.go:103-104, applyFromDir :169-222); these fixtures are
// that shape: an ordered list of layer tars applied in sequence.
// ---------------------------------------------------------------------------

// Applying an image's layers in manifest order produces one raw ext4, cached by ref.

func TestIngestAppliesLayersInOrder(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)
	tree := t.TempDir()

	// Pull through the source so the ordered layer list is the one the store
	// actually applies, then apply it.
	_, layers, err := store.source.pull(context.Background(), mustRef(t, "fixture.test/ordered:1"))
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if err := store.applyLayers(context.Background(), tree, layers); err != nil {
		t.Fatalf("applyLayers: %v", err)
	}

	if got := readFile(t, filepath.Join(tree, "shared.txt")); got != "03" {
		t.Errorf("shared.txt = %q, want %q: layers were not applied in manifest order", got, "03")
	}
	for _, want := range []string{"layer1/only.txt", "layer2/only.txt", "layer3/only.txt"} {
		if _, err := os.Lstat(filepath.Join(tree, want)); err != nil {
			t.Errorf("%s missing after apply: %v", want, err)
		}
	}
	if got, want := src.applyOrder(), "1,2,3"; got != want {
		t.Errorf("layer apply order = %s, want %s", got, want)
	}
	if n := src.layerFetchCount(); n != 3 {
		t.Errorf("layers applied = %d, want 3", n)
	}
}

// ---------------------------------------------------------------------------
// TestIngestProducesARawExt4Image
// ---------------------------------------------------------------------------

func TestIngestProducesARawExt4Image(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)

	art, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/raw:1"))
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if art.ImagePath == "" {
		t.Fatal("ImagePath is empty: no ext4 artifact was produced")
	}

	f, err := os.Open(art.ImagePath)
	if err != nil {
		t.Fatalf("open artifact: %v", err)
	}
	defer f.Close()

	// ext4 magic 0xEF53 lives at offset 0x38 of the superblock, which begins at
	// byte 1024.
	sb := make([]byte, 1024)
	if _, err := f.ReadAt(sb, 1024); err != nil {
		t.Fatalf("read superblock: %v", err)
	}
	if got := uint16(sb[0x38]) | uint16(sb[0x39])<<8; got != 0xEF53 {
		t.Errorf("ext4 magic = %#04x at 1024+0x38, want 0xEF53: not an ext4 filesystem", got)
	}

	// The partitioned-image guard: a raw filesystem must not carry an MBR
	// (0x55 0xAA at offsets 510/511). A partitioned image boots to a prompt and
	// mounts nothing, because the kernel's root= points at the disk, not p1.
	mbr := make([]byte, 512)
	if _, err := f.ReadAt(mbr, 0); err != nil {
		t.Fatalf("read first sector: %v", err)
	}
	if mbr[510] == 0x55 && mbr[511] == 0xAA {
		t.Error("artifact carries an MBR signature (0x55AA at offset 510): it is a partitioned " +
			"image, not a raw filesystem")
	}
}

// ---------------------------------------------------------------------------
// TestIngestCachesByRef
// ---------------------------------------------------------------------------

func TestIngestCachesByRef(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)
	ref := mustRef(t, "fixture.test/cached:1")

	first, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("first Materialize: %v", err)
	}
	pulls, applies := src.pullCount(), src.layerFetchCount()
	if pulls == 0 || applies == 0 {
		t.Fatalf("first Materialize did nothing (pulls=%d applies=%d); the cache test would prove nothing", pulls, applies)
	}

	second, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("second Materialize: %v", err)
	}
	if got := src.pullCount(); got != pulls {
		t.Errorf("pull count = %d after repeat, want %d: the second call re-pulled", got, pulls)
	}
	if got := src.layerFetchCount(); got != applies {
		t.Errorf("layer apply count = %d after repeat, want %d: the second call re-applied layers", got, applies)
	}
	if second.ImagePath != first.ImagePath {
		t.Errorf("second artifact = %q, want cached %q", second.ImagePath, first.ImagePath)
	}

	// A different ref must NOT be served from the first entry: this is what
	// separates "cached by ref" from "cached, full stop".
	if _, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/cached:2")); err != nil {
		t.Fatalf("Materialize(other): %v", err)
	}
	if got := src.pullCount(); got <= pulls {
		t.Errorf("pull count = %d after a different ref, want > %d: the cache is not keyed by ref", got, pulls)
	}
}

// ---------------------------------------------------------------------------
// TestCloneUsesReflink
// ---------------------------------------------------------------------------
