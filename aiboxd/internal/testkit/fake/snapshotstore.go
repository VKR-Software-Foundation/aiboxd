package fake

import (
	"context"
	"fmt"
	"sync"

	"aiboxd/internal/contexts/snapshot"
)

// SnapshotStore fakes the explicit-snapshot port.
//
// It keeps an IN-MEMORY TREE rather than only a call log, because the facts an
// app test asserts about an explicit snapshot are about state: that the snapshot
// holds the manifest the service wrote, that Create-from-snapshot restored THAT
// snapshot's disk into the new sandbox, and that a delete removed the disk. A
// recorder of method names cannot answer any of those.
//
// The tree is guarded: a snapshot create and a create-from-snapshot may run
// concurrently, and both touch it.
type SnapshotStore struct {
	Rec *Recorder

	// Injected failures, one per verb.
	CreateErr  error
	RestoreErr error
	DeleteErr  error

	mu sync.Mutex
	// snapshots is snapshotID -> its manifest bytes and disk content.
	snapshots map[string]snapshotEntry
	// writables is sandboxID -> the path Restore minted for it.
	writables map[string]string

	created  []CreateCall
	restores []RestoreCall
	deleted  []string
}

type snapshotEntry struct {
	meta    []byte
	content string
}

// CreateCall is one recorded Create.
type CreateCall struct {
	SnapshotID string
	SandboxID  string
}

// RestoreCall is one recorded Restore, carrying BOTH names so a test can prove
// the sandbox was created from the snapshot it named.
type RestoreCall struct {
	SnapshotID string
	SandboxID  string
}

// fakeSnapshotDisk is the content a snapshot carries. It is derived from the
// snapshot id so two snapshots are distinguishable in a test that restores both.
func fakeSnapshotDisk(snapshotID string) string { return "snapshot-disk:" + snapshotID }

func NewSnapshotStore(rec *Recorder) *SnapshotStore {
	return &SnapshotStore{
		Rec:       rec,
		snapshots: map[string]snapshotEntry{},
		writables: map[string]string{},
	}
}

// Seed puts a snapshot in the tree as if a Create had succeeded, so an app test
// about create-from-snapshot does not have to run a snapshot session first.
func (s *SnapshotStore) Seed(snapshotID string, meta []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshots[snapshotID] = snapshotEntry{meta: append([]byte(nil), meta...), content: fakeSnapshotDisk(snapshotID)}
}

func (s *SnapshotStore) Create(_ context.Context, snapshotID, sandboxID string, meta []byte) (int64, error) {
	s.Rec.Record("snapshot.Create")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, CreateCall{SnapshotID: snapshotID, SandboxID: sandboxID})
	if s.CreateErr != nil {
		// The real store removes the partial snapshot; so does the fake, so a
		// test that read one after a failed create would not be asserting a
		// state production cannot reach.
		delete(s.snapshots, snapshotID)
		return 0, s.CreateErr
	}
	s.snapshots[snapshotID] = snapshotEntry{meta: append([]byte(nil), meta...), content: fakeSnapshotDisk(snapshotID)}
	return int64(len(fakeSnapshotDisk(snapshotID))), nil
}

// Restore mints sandboxID's writable from the snapshot's disk, like the real
// store: it does NOT consume the snapshot, so a second create from the same
// snapshot works.
func (s *SnapshotStore) Restore(_ context.Context, snapshotID, sandboxID string) (string, error) {
	s.Rec.Record("snapshot.Restore")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restores = append(s.restores, RestoreCall{SnapshotID: snapshotID, SandboxID: sandboxID})
	if s.RestoreErr != nil {
		return "", s.RestoreErr
	}
	if _, ok := s.snapshots[snapshotID]; !ok {
		return "", fmt.Errorf("fake: restore %q: no such snapshot", snapshotID)
	}
	p := fmt.Sprintf("/fake/snapshots/%s/writables/%s/artifact.ext4", snapshotID, sandboxID)
	s.writables[sandboxID] = p
	return p, nil
}

func (s *SnapshotStore) Delete(_ context.Context, snapshotID string) error {
	s.Rec.Record("snapshot.Delete")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleted = append(s.deleted, snapshotID)
	if s.DeleteErr != nil {
		return s.DeleteErr
	}
	delete(s.snapshots, snapshotID)
	return nil
}

// HasSnapshot reports whether the tree holds snapshotID.
func (s *SnapshotStore) HasSnapshot(snapshotID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.snapshots[snapshotID]
	return ok
}

// SnapshotMeta returns the manifest Restore-able snapshot holds, or nil.
func (s *SnapshotStore) SnapshotMeta(snapshotID string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.snapshots[snapshotID]
	if !ok {
		return nil
	}
	return append([]byte(nil), e.meta...)
}

// RestoredWritable returns the writable path Restore minted for sandboxID, or "".
func (s *SnapshotStore) RestoredWritable(sandboxID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writables[sandboxID]
}

// Created returns the Create calls, in order.
func (s *SnapshotStore) Created() []CreateCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CreateCall, len(s.created))
	copy(out, s.created)
	return out
}

// Restores returns the Restore calls, in order.
func (s *SnapshotStore) Restores() []RestoreCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RestoreCall, len(s.restores))
	copy(out, s.restores)
	return out
}

// Deleted returns the snapshot ids Delete was given, in order.
func (s *SnapshotStore) Deleted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.deleted))
	copy(out, s.deleted)
	return out
}

var _ snapshot.SnapshotStore = (*SnapshotStore)(nil)
