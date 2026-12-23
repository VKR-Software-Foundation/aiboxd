package fake

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// ArtifactStore fakes image materialisation.
//
// It models the SPLIT the real store has: Materialize is cached per image ref
// and reports no writable, and Writable mints one per sandbox. An earlier
// version returned a WritablePath from Materialize, which is what let the real
// break through every app test: the use case's shape was exercised against a
// store that supplied a per-sandbox path from a per-ref call, so a real store
// that could not supply one still looked correct in tests.
type ArtifactStore struct {
	Rec *Recorder

	// mu guards configs, the only map a test writes while a use case reads it.
	mu sync.Mutex

	// The injected failures for the snapshot/resume verbs. Each is its own field so
	// a caller's branch can be driven one verb at a time.
	PreserveErr        error
	ReopenErr          error
	ClonePreservedErr  error
	DiscardWritableErr error
	SweepErr           error
	// PurgeErr is the injected delete failure: the disk cannot be removed, so the
	// delete path must keep the aggregate for a retry.
	PurgeErr error

	materializeErr error

	refs      []image.ImageRef
	writables []string
	discarded []string
	purged    []string
	released  []image.ImageRef

	preserved       []string
	reopened        []string
	clonedPreserved []ClonePreservedCall
	writablesC      []string
	sweeps          []SweepCall

	// configs overrides the ImageConfig a Materialize returns for a ref, so a
	// test can exercise the container identity a resume re-provisions with
	// without building a real image. Absent, Materialize reports the zero
	// config, which is a legal image.
	configs map[image.ImageRef]image.ImageConfig
}

// SweepCall is one recorded SweepTransient invocation.
type SweepCall struct {
	Sandboxes []string
	Snapshots []string
}

// ClonePreservedCall is one recorded ClonePreserved invocation: the source
// sandbox whose preserved disk was cloned and the destination that received the
// writable.
type ClonePreservedCall struct {
	Source string
	Dest   string
}

func NewArtifactStore(rec *Recorder) *ArtifactStore { return &ArtifactStore{Rec: rec} }

// FailMaterialize makes every subsequent Materialize return err.
func (s *ArtifactStore) FailMaterialize(err error) { s.materializeErr = err }

// WithImageConfig makes Materialize report cfg for ref, so the app's container
// spec and its UserIDs resolution can be exercised against a chosen image
// config. It is a SETTER rather than a constructor argument because every other
// test wants the zero config, which models an image with no config blob.
//
// The map is guarded: a create and a resume may Materialize concurrently, and the
// map is read on that path.
func (s *ArtifactStore) WithImageConfig(ref image.ImageRef, cfg image.ImageConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configs == nil {
		s.configs = map[image.ImageRef]image.ImageConfig{}
	}
	s.configs[ref] = cfg
}

// imageConfigFor reads the config for ref under the same guard.
func (s *ArtifactStore) imageConfigFor(ref image.ImageRef) image.ImageConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.configs[ref]
}

func (s *ArtifactStore) Materialize(_ context.Context, ref image.ImageRef) (sandbox.Artifact, error) {
	s.Rec.Record("artifact.Materialize")
	s.refs = append(s.refs, ref)
	if s.materializeErr != nil {
		return sandbox.Artifact{}, s.materializeErr
	}
	slug := ref.Repository()
	art := sandbox.Artifact{
		Ref:          ref,
		KernelPath:   fmt.Sprintf("/fake/artifacts/%s/vmlinux", slug),
		RootFSPath:   fmt.Sprintf("/fake/artifacts/%s/rootfs.erofs", slug),
		ImagePath:    fmt.Sprintf("/fake/artifacts/%s/image.ext4", slug),
		WritablePath: "", // per-sandbox: Writable mints it
		ImageConfig:  s.imageConfigFor(ref),
	}
	return art, nil
}

// Writable returns a path derived from the SANDBOX, not the ref, so two sandboxes
// from one image cannot collide.
func (s *ArtifactStore) Writable(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	s.Rec.Record("artifact.Writable")
	s.writables = append(s.writables, sandboxID)
	art.WritablePath = filepath.Join("/fake/artifacts/writables", sandboxID, "artifact.ext4")
	return art, nil
}

func (s *ArtifactStore) Discard(_ context.Context, sandboxID string) error {
	s.Rec.Record("artifact.Discard")
	s.discarded = append(s.discarded, sandboxID)
	return nil
}

// Purge records the delete-sandbox cleanup, including the preserved disk. It is
// deliberately separate from Discard so a test can prove the delete path never
// used the create-failure verb on a preserved sandbox.
func (s *ArtifactStore) Purge(_ context.Context, sandboxID string) error {
	s.Rec.Record("artifact.Purge")
	s.purged = append(s.purged, sandboxID)
	return s.PurgeErr
}

func (s *ArtifactStore) Release(_ context.Context, ref image.ImageRef) error {
	s.Rec.Record("artifact.Release")
	s.released = append(s.released, ref)
	return nil
}

// Preserve records the call and returns a deterministic non-zero size.
//
// The size is POSITIVE on purpose: a caller that sizes a snapshot from it must
// not be handed a zero that reads like an empty disk, and a real preserve always
// has a file to measure.
const fakePreservedSize int64 = 64 << 20

func (s *ArtifactStore) Preserve(_ context.Context, sandboxID string) (int64, error) {
	s.Rec.Record("artifact.Preserve")
	s.preserved = append(s.preserved, sandboxID)
	if s.PreserveErr != nil {
		return 0, s.PreserveErr
	}
	return fakePreservedSize, nil
}

// Reopen records the call and marks the artifact writable, like the real store:
// the caller boots from WritablePath, and a zero there would be a resumed sandbox
// with no vdb.
func (s *ArtifactStore) Reopen(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	s.Rec.Record("artifact.Reopen")
	s.reopened = append(s.reopened, sandboxID)
	if s.ReopenErr != nil {
		return sandbox.Artifact{}, s.ReopenErr
	}
	art.WritablePath = filepath.Join("/fake/artifacts/writables", sandboxID, "artifact.ext4")
	return art, nil
}

// ClonePreserved records the source/dest pair and marks the artifact writable
// for the DESTINATION sandbox, like the real store: the fork boots from
// WritablePath, so a zero there would be a forked sandbox with no vdb.
func (s *ArtifactStore) ClonePreserved(_ context.Context, art sandbox.Artifact, sourceSandboxID, destSandboxID string) (sandbox.Artifact, error) {
	s.Rec.Record("artifact.ClonePreserved")
	s.clonedPreserved = append(s.clonedPreserved, ClonePreservedCall{Source: sourceSandboxID, Dest: destSandboxID})
	if s.ClonePreservedErr != nil {
		return sandbox.Artifact{}, s.ClonePreservedErr
	}
	art.WritablePath = filepath.Join("/fake/artifacts/writables", destSandboxID, "artifact.ext4")
	return art, nil
}

func (s *ArtifactStore) DiscardWritable(_ context.Context, sandboxID string) error {
	s.Rec.Record("artifact.DiscardWritable")
	s.writablesC = append(s.writablesC, sandboxID)
	return s.DiscardWritableErr
}

// SweepTransient records the live sets and removes nothing: the fake has no
// tree, and a fake that pretended to remove state would let an app test assert a
// count that no real sweep produced.
func (s *ArtifactStore) SweepTransient(_ context.Context, liveSandboxes, liveSnapshots []string) (int, error) {
	s.Rec.Record("artifact.SweepTransient")
	s.sweeps = append(s.sweeps, SweepCall{
		Sandboxes: append([]string(nil), liveSandboxes...),
		Snapshots: append([]string(nil), liveSnapshots...),
	})
	if s.SweepErr != nil {
		return 0, s.SweepErr
	}
	return 0, nil
}

// Preserved returns the sandbox ids passed to Preserve, in order.
func (s *ArtifactStore) Preserved() []string {
	out := make([]string, len(s.preserved))
	copy(out, s.preserved)
	return out
}

// Reopened returns the sandbox ids passed to Reopen, in order.
func (s *ArtifactStore) Reopened() []string {
	out := make([]string, len(s.reopened))
	copy(out, s.reopened)
	return out
}

// ClonedPreserved returns the source/dest pairs passed to ClonePreserved, in
// order.
func (s *ArtifactStore) ClonedPreserved() []ClonePreservedCall {
	out := make([]ClonePreservedCall, len(s.clonedPreserved))
	copy(out, s.clonedPreserved)
	return out
}

// DiscardedWritables returns the sandbox ids passed to DiscardWritable, in order.
func (s *ArtifactStore) DiscardedWritables() []string {
	out := make([]string, len(s.writablesC))
	copy(out, s.writablesC)
	return out
}

// Sweeps returns the live sets passed to SweepTransient, in order.
func (s *ArtifactStore) Sweeps() []SweepCall {
	out := make([]SweepCall, len(s.sweeps))
	copy(out, s.sweeps)
	return out
}

// Materialized returns the refs passed to Materialize, in order.
func (s *ArtifactStore) Materialized() []image.ImageRef {
	out := make([]image.ImageRef, len(s.refs))
	copy(out, s.refs)
	return out
}

// Writables returns the sandbox ids passed to Writable, in order.
func (s *ArtifactStore) Writables() []string {
	out := make([]string, len(s.writables))
	copy(out, s.writables)
	return out
}

// Discarded returns the sandbox ids passed to Discard, in order.
func (s *ArtifactStore) Discarded() []string {
	out := make([]string, len(s.discarded))
	copy(out, s.discarded)
	return out
}

// Purged returns the sandbox ids passed to Purge, in order.
func (s *ArtifactStore) Purged() []string {
	out := make([]string, len(s.purged))
	copy(out, s.purged)
	return out
}

// Released returns the refs passed to Release, in order.
func (s *ArtifactStore) Released() []image.ImageRef {
	out := make([]image.ImageRef, len(s.released))
	copy(out, s.released)
	return out
}

var _ sandbox.ArtifactStore = (*ArtifactStore)(nil)
