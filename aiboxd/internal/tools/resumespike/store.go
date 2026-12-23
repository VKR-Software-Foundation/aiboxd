package resumespike

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"aiboxd/internal/shared/image"
)

// fakeStore is ArtifactStore on a real temporary directory, so the writable is an
// actual file that can be observed to survive the stop.
//
// A real directory rather than a ledger: the claim "the disk was kept" is only
// meaningful if there was a file, and a test that asserts on a recorded string
// would pass for a store that never created one. It is NOT internal/adapters/outbound/fake's
// ArtifactStore, whose Writable returns a fabricated path with no file behind it.
type FakeStore struct {
	dir string

	mu       sync.Mutex
	discards []string
	// materials counts Materialize calls, so a test can prove the probe refused
	// before it touched the store.
	materials int
}

func NewFakeStore() *FakeStore {
	dir, err := os.MkdirTemp("", "resume-spike-")
	if err != nil {
		// A fake backend that cannot write a temp dir cannot demonstrate the
		// one thing it demonstrates, so this is fatal rather than tolerated.
		panic("resume-spike: temp dir: " + err.Error())
	}
	return &FakeStore{dir: dir}
}

// Dir returns the temporary directory the store writes into.
func (s *FakeStore) Dir() string { return s.dir }

func (s *FakeStore) Materialize(_ context.Context, ref image.ImageRef) (Artifact, error) {
	s.mu.Lock()
	s.materials++
	s.mu.Unlock()
	// The image's "ext4" is a file so Writable's copy has something to copy.
	img := s.dir + "/image.ext4"
	if err := os.WriteFile(img, []byte("image"), 0o644); err != nil {
		return Artifact{}, err
	}
	return Artifact{Ref: ref, ImagePath: img, KernelPath: "fake-kernel", RootFSPath: "fake-rootfs"}, nil
}

func (s *FakeStore) Writable(_ context.Context, art Artifact, id string) (Artifact, error) {
	dir := s.dir + "/sandboxes/" + id
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Artifact{}, err
	}
	art.WritablePath = dir + "/artifact.ext4"
	if err := os.WriteFile(art.WritablePath, []byte("image"), 0o644); err != nil {
		return Artifact{}, err
	}
	return art, nil
}

func (s *FakeStore) Discard(_ context.Context, id string) error {
	s.mu.Lock()
	s.discards = append(s.discards, id)
	s.mu.Unlock()
	return os.RemoveAll(s.dir + "/sandboxes/" + id)
}

// Purge is the delete-sandbox cleanup: it removes the whole sandbox directory,
// including a preserved snapshot.ext4, and is distinct from Discard (the
// create-failure verb).
func (s *FakeStore) Purge(_ context.Context, id string) error {
	return os.RemoveAll(s.dir + "/sandboxes/" + id)
}

func (s *FakeStore) Release(context.Context, image.ImageRef) error { return nil }

// Preserve renames artifact.ext4 to snapshot.ext4 in the sandbox directory, the
// same rename the real store performs. The spike never calls it (it stops
// WITHOUT preserving, deliberately, so the writable can be read back), but the
// method is here because the port requires it and because a double that panics on
// a legitimate call would be a trap for the next reader.
func (s *FakeStore) Preserve(_ context.Context, id string) (int64, error) {
	dir := s.dir + "/sandboxes/" + id
	from, to := dir+"/artifact.ext4", dir+"/snapshot.ext4"
	fi, err := os.Stat(from)
	if err != nil {
		return 0, fmt.Errorf("no writable at %s: %w", from, err)
	}
	_ = os.Remove(to)
	if err := os.Rename(from, to); err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// Reopen copies snapshot.ext4 back to artifact.ext4 and returns the writable
// path. The real store REFLINKS; the fake copies, because the fake's "ext4" is a
// few bytes and the spike asserts on path and content, not on clone sharing.
//
// Like the real one it does NOT consume the snapshot.
func (s *FakeStore) Reopen(_ context.Context, art Artifact, id string) (Artifact, error) {
	dir := s.dir + "/sandboxes/" + id
	data, err := os.ReadFile(dir + "/snapshot.ext4")
	if err != nil {
		return Artifact{}, fmt.Errorf("no preserved disk at %s: %w", dir+"/snapshot.ext4", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Artifact{}, err
	}
	art.WritablePath = dir + "/artifact.ext4"
	if err := os.WriteFile(art.WritablePath, data, 0o644); err != nil {
		return Artifact{}, err
	}
	return art, nil
}

// ClonePreserved copies sourceID's snapshot.ext4 to destID's artifact.ext4,
// leaving the source untouched. Like Reopen it copies rather than reflinks: the
// spike asserts on path and content, not on clone sharing.
func (s *FakeStore) ClonePreserved(_ context.Context, art Artifact, sourceID, destID string) (Artifact, error) {
	src := s.dir + "/sandboxes/" + sourceID + "/snapshot.ext4"
	data, err := os.ReadFile(src)
	if err != nil {
		return Artifact{}, fmt.Errorf("no preserved disk at %s: %w", src, err)
	}
	dstDir := s.dir + "/sandboxes/" + destID
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return Artifact{}, err
	}
	art.WritablePath = dstDir + "/artifact.ext4"
	if err := os.WriteFile(art.WritablePath, data, 0o644); err != nil {
		return Artifact{}, err
	}
	return art, nil
}

// DiscardWritable removes ONLY artifact.ext4. It must not be Discard under
// another name: Discard removes the whole sandbox directory, which on a preserved
// sandbox holds the snapshot the next resume depends on. A missing writable is
// success.
func (s *FakeStore) DiscardWritable(_ context.Context, id string) error {
	err := os.Remove(s.dir + "/sandboxes/" + id + "/artifact.ext4")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// SweepTransient removes entries under sandboxes/ whose names are in neither
// live set, and returns how many it removed.
//
// It mirrors the real store's keep-set exactly: a preserved snapshot lives at
// sandboxes/<id>/snapshot.ext4, so a sandbox that is no longer LIVE but still has
// a SNAPSHOT must be kept. The union is the point — dropping liveSnapshots from
// the keep set would delete every preserved sandbox on a restart.
func (s *FakeStore) SweepTransient(_ context.Context, liveSandboxes, liveSnapshots []string) (int, error) {
	keep := map[string]bool{}
	for _, id := range liveSandboxes {
		keep[id] = true
	}
	for _, id := range liveSnapshots {
		keep[id] = true
	}
	entries, err := os.ReadDir(s.dir + "/sandboxes")
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		if err := os.RemoveAll(s.dir + "/sandboxes/" + e.Name()); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// Discarded returns a copy of the ids Discard was called for.
func (s *FakeStore) Discarded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.discards...)
}

// Materialized returns how many times Materialize was called.
func (s *FakeStore) Materialized() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.materials
}

var _ ArtifactStore = (*FakeStore)(nil)
