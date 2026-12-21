package tests

import (
	"context"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/shared/image"
)

// TestArtifactStoreMintsAPerSandboxWritable pins the double's contract, because
// the double is what every app and HTTP test boots against.
//
// An earlier version of this fake returned a WritablePath from Materialize, and
// that is exactly why no test caught break 3: the app's shape was exercised
// against a store that supplied a per-sandbox path from a per-ref, cached call.
// The fake must model the split the real store has — Materialize reports no
// writable, Writable mints one — or it hides the same defect again.
func TestArtifactStoreMintsAPerSandboxWritable(t *testing.T) {
	s := fake.NewArtifactStore(fake.NewRecorder())
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	art, err := s.Materialize(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if art.WritablePath != "" {
		t.Fatalf("Materialize returned WritablePath %q: Materialize is cached per ref, "+
			"so a path in it would be one path for every sandbox", art.WritablePath)
	}
	if art.ImagePath == "" {
		t.Fatal("Materialize returned no ImagePath: it is the clone source for the writable")
	}
	if art.ImagePath == art.RootFSPath {
		t.Fatalf("ImagePath == RootFSPath (%q): the image must not be the guest rootfs", art.ImagePath)
	}

	first, err := s.Writable(ctx, art, "sb-1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Writable(ctx, art, "sb-2")
	if err != nil {
		t.Fatal(err)
	}
	if first.WritablePath == "" || second.WritablePath == "" {
		t.Fatalf("writable paths = %q / %q, want both non-empty", first.WritablePath, second.WritablePath)
	}
	if first.WritablePath == second.WritablePath {
		t.Fatalf("both sandboxes got %q, want a distinct path per sandbox", first.WritablePath)
	}
	// Deterministic, like the rest of the fake: same sandbox, same path.
	again, err := s.Writable(ctx, art, "sb-1")
	if err != nil {
		t.Fatal(err)
	}
	if again.WritablePath != first.WritablePath {
		t.Fatalf("Writable(sb-1) twice = %q then %q, want the same path", first.WritablePath, again.WritablePath)
	}
	// The minted path is the sandbox's, not the image's: it must not be the
	// image the guest uses as its rootfs.
	if first.WritablePath == art.ImagePath {
		t.Fatalf("writable %q is the shared image", first.WritablePath)
	}
	if got := filepath.Dir(first.WritablePath); got != filepath.Join("/fake/artifacts/writables", "sb-1") {
		t.Errorf("writable dir = %q, want one directory per sandbox", got)
	}

	// Discard is a no-op on the double but must record, so a stop-path test can
	// assert it was called.
	if err := s.Discard(ctx, "sb-1"); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if got := s.Discarded(); len(got) != 1 || got[0] != "sb-1" {
		t.Fatalf("Discarded() = %v, want [sb-1]", got)
	}
}
