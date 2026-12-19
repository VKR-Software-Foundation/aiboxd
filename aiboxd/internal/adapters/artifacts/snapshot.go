package artifacts

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"aiboxd/internal/ports"
)

// The two per-sandbox file names. They are NOT interchangeable: artifact.ext4 is
// the transient writable the VMM boots as vdb, and snapshot.ext4 is the
// preserved copy a later resume reflinks back into artifact.ext4.
const (
	writableFileName = "artifact.ext4"
	snapshotFileName = "snapshot.ext4"
)

// snapshotTreeName is the third subtree under Root: the per-SNAPSHOT disks.
//
// It is separate from sandboxTreeName for the same structural reason
// imageTreeName is (see the imageTreeName comment): a sandbox id and a snapshot
// id are both client-supplied strings, and a snapshot outlives the sandbox that
// made it. Keeping "a running sandbox's writable" and "a retained snapshot" in
// different trees is what lets the sweep remove a sandbox directory on the
// strength of the sandbox live set without ever being asked about snapshots.
const snapshotTreeName = "snapshots"

// snapshotRoot is the ONLY directory a snapshot lives under.
func (s *Store) snapshotRoot() string { return filepath.Join(s.root, snapshotTreeName) }

// snapshotDir is one snapshot's own subtree. The sweep removes exactly this for a
// snapshot no live set names.
func (s *Store) snapshotDir(snapshotID string) string {
	return filepath.Join(s.snapshotRoot(), snapshotID)
}

// snapshotPath returns one snapshot's directory after REFUSING an id that would
// not stay inside the snapshot tree.
//
// It is the call site of validateSnapshotDirName, on purpose: a validator with no
// caller is a comment, and the tree it protects is the one a sweep deletes by
// listing it. Every current snapshot comes from the id generator, so this refuses
// nothing today — it makes the next caller (a restore of a client-supplied id)
// safe by construction.
func (s *Store) snapshotPath(snapshotID string) (string, error) {
	if err := validateSnapshotDirName(snapshotID); err != nil {
		return "", err
	}
	return s.snapshotDir(snapshotID), nil
}

// writablePath is sandboxID's mutable disk, in the SANDBOX subtree.
func (s *Store) writablePath(sandboxID string) string {
	return filepath.Join(s.sandboxDir(sandboxID), writableFileName)
}

// preservedPath is sandboxID's preserved disk, also in the sandbox subtree: a
// preserve is the sandbox's own transition (writable -> preserved), not yet a
// retained snapshot.
func (s *Store) preservedPath(sandboxID string) string {
	return filepath.Join(s.sandboxDir(sandboxID), snapshotFileName)
}

// Preserve renames sandboxID's writable to its preserved disk and returns the
// preserved size.
//
// The rename is within one directory, so it is atomic: a crash mid-way leaves
// either the writable or the preserved disk, never a truncated one. An existing
// snapshot.ext4 is removed first so "the newest preserve wins" holds explicitly
// rather than relying on os.Rename's replace semantics.
//
// The size is read AFTER the rename, so it describes the file a resume will
// actually boot.
func (s *Store) Preserve(_ context.Context, sandboxID string) (int64, error) {
	if err := validateSandboxDirName(sandboxID); err != nil {
		return 0, err
	}
	src := s.writablePath(sandboxID)
	dst := s.preservedPath(sandboxID)
	// A missing writable is refused by the rename itself below (ENOENT), naming
	// the source; the explicit check here is for the message: it must say that
	// nothing was preserved, because the caller has just stopped a sandbox.
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("artifacts: preserve %s: no writable at %s", sandboxID, src)
		}
		return 0, fmt.Errorf("artifacts: preserve %s: %w", sandboxID, err)
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("artifacts: replace preserved disk for %s: %w", sandboxID, err)
	}
	if err := os.Rename(src, dst); err != nil {
		return 0, fmt.Errorf("artifacts: preserve writable for %s: %w", sandboxID, err)
	}
	info, err := os.Stat(dst)
	if err != nil {
		return 0, fmt.Errorf("artifacts: size the preserved disk for %s: %w", sandboxID, err)
	}
	return info.Size(), nil
}

// Reopen reflinks sandboxID's preserved disk back to a fresh writable.
//
// It goes through the same Cloner Writable uses, so a filesystem that cannot
// reflink is refused with ErrReflinkUnsupported rather than quietly copied, and
// the preserved disk is the SOURCE: it is left in place, because a resume that
// consumed it would make the next resume of the same disk a missing-file error.
//
// The source is the preserved disk, never art.ImagePath: the image is what a NEW
// sandbox starts from, and resuming restores the sandbox's own accumulated
// writes. art is echoed back with WritablePath set, so the caller keeps the boot
// paths a resumed VM needs.
func (s *Store) Reopen(ctx context.Context, art ports.Artifact, sandboxID string) (ports.Artifact, error) {
	if err := validateSandboxDirName(sandboxID); err != nil {
		return ports.Artifact{}, err
	}
	src := s.preservedPath(sandboxID)
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ports.Artifact{}, fmt.Errorf("artifacts: reopen %s: no preserved disk at %s", sandboxID, src)
		}
		return ports.Artifact{}, fmt.Errorf("artifacts: reopen %s: %w", sandboxID, err)
	}
	dst := s.writablePath(sandboxID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return ports.Artifact{}, fmt.Errorf("artifacts: create %s: %w", filepath.Dir(dst), err)
	}
	if err := s.cloner.Clone(ctx, src, dst); err != nil {
		return ports.Artifact{}, fmt.Errorf("artifacts: reopen %s: %w", sandboxID, err)
	}
	art.WritablePath = dst
	return art, nil
}

// DiscardWritable removes ONLY sandboxID's writable. A missing writable is
// success; a preserved snapshot.ext4 in the same directory is untouched.
//
// It is the RESUME-FAILURE cleanup: a resume mints a writable and may fail
// before the guest is provisioned, and that unwind must not be Discard — Discard
// removes the whole sandbox directory, which is where the preserved disk lives.
func (s *Store) DiscardWritable(_ context.Context, sandboxID string) error {
	if err := validateSandboxDirName(sandboxID); err != nil {
		return err
	}
	if err := os.Remove(s.writablePath(sandboxID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("artifacts: discard writable for %s: %w", sandboxID, err)
	}
	return nil
}

// SweepTransient removes sandbox- and snapshot-tree entries no live set owns.
//
// What it sweeps, and what it must NOT:
//
//   - sandboxes/<name>: removed unless name is in liveSandboxes. This is a NEW
//     sandbox id space. A stopped sandbox is not live — its PRESERVED disk is
//     owned by the sandbox record, and the record outlives the run — so the
//     caller's live-sandbox set is what names it, not the snapshot set: a
//     snapshot id and a sandbox id are different id spaces that may spell the
//     same string, and consulting one for the other kept a directory the reclaim
//     was asked to remove.
//   - snapshots/<name>: removed unless name is in liveSnapshots.
//   - images/: never enumerated. A cached image is keyed by ref and can be
//     shared by every future sandbox; the live sets cannot name it, so a sweep
//     that looked there would delete the cache on every start.
//
// Each tree is validated with its OWN alphabet: sandbox ids are the jailer's
// [A-Za-z0-9.-], snapshot ids also allow '_' because the snapshot generator mints
// them. One rule for both reported a forged name for an entry the other rule
// allows.
//
// A missing subtree is success: a fresh root has no sandboxes/ or snapshots/ yet,
// and the first start must not fail.
//
// The counted unit is one entry: one sandbox directory, or one snapshot
// directory. The sweep stops at the first failed removal and returns the count so
// far, so the count never claims state it did not remove.
func (s *Store) SweepTransient(_ context.Context, liveSandboxes, liveSnapshots []string) (int, error) {
	sandboxKeep := make(map[string]struct{}, len(liveSandboxes))
	for _, id := range liveSandboxes {
		sandboxKeep[id] = struct{}{}
	}
	snapshotKeep := make(map[string]struct{}, len(liveSnapshots))
	for _, id := range liveSnapshots {
		snapshotKeep[id] = struct{}{}
	}

	n, err := sweepEntries(s.sandboxRoot(), sandboxKeep, validateSandboxDirName)
	if err != nil {
		return n, err
	}
	m, err := sweepEntries(s.snapshotRoot(), snapshotKeep, validateSnapshotDirName)
	return n + m, err
}

// sweepEntries removes each entry of parent whose name is not in keep and
// returns how many it removed. A missing parent is success.
//
// Each name is re-validated before it is joined to parent, with the validator
// the CALLER's tree uses (see SweepTransient): the entries come from the
// filesystem rather than from a caller, so this is the only place a joined path
// could otherwise carry a name no writer would have produced.
func sweepEntries(parent string, keep map[string]struct{}, validate func(string) error) (int, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("artifacts: list %s: %w", parent, err)
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if _, ok := keep[name]; ok {
			continue
		}
		path := filepath.Join(parent, name)
		if err := validate(name); err != nil {
			return removed, fmt.Errorf("artifacts: sweep %s: %w", path, err)
		}
		if err := os.RemoveAll(path); err != nil {
			return removed, fmt.Errorf("artifacts: sweep %s: %w", path, err)
		}
		removed++
	}
	return removed, nil
}

// validateSnapshotDirName keeps a snapshot id usable as ONE path component under
// the snapshot subtree.
//
// It SHARES the sandbox validator rather than duplicating the separator and
// dot-entry rules: those are the rules that make a joined path stay put, and two
// copies would drift the day one gained a rule.
//
// The one addition is the same charset the domain allows for a snapshot id
// (SnapshotIDCharset = [A-Za-z0-9.-]), plus '_' for the ids the fake generator
// mints. A snapshot id becomes a directory the sweep keeps by name, so a name
// with a control byte or a space can never be produced by the generator and
// would only ever reach this function as a forged path.
func validateSnapshotDirName(id string) error {
	if err := validateSandboxDirName(id); err != nil {
		return err
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			continue
		default:
			return fmt.Errorf("artifacts: snapshot id %q contains %q, outside [A-Za-z0-9._-]", id, c)
		}
	}
	return nil
}
