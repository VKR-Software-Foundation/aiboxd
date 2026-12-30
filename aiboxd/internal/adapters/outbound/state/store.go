package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
)

const (
	manifestVersion = 1
	sandboxesFile   = "sandboxes.json"
	snapshotsFile   = "snapshots.json"
	sessionsFile    = "sessions.json"
)

// Loaded is what a daemon restores at startup.
type Loaded struct {
	Sandboxes []sandbox.Record
	Snapshots []snapshot.Snapshot
	Sessions  []session.Record
}

// Store owns the three state manifests under one directory.
//
// mu serializes every manifest operation, including the record collection a
// Wire hook performs. Collection has to happen under the same lock as the
// write: a hook fires after its mutation is already applied, so a collector
// run under the lock always sees the newest state, while a snapshot taken
// before the lock could be written after a newer one and revert the manifest.
type Store struct {
	dir   string
	mu    sync.Mutex
	onErr func(error)
}

// NewStore returns a store rooted at dir. The directory is created on the
// first save, not on construction.
func NewStore(dir string) *Store { return &Store{dir: dir} }

// SetOnError installs the handler notified when a hook-triggered save fails.
func (s *Store) SetOnError(fn func(error)) {
	s.mu.Lock()
	s.onErr = fn
	s.mu.Unlock()
}

func (s *Store) report(err error) {
	s.mu.Lock()
	fn := s.onErr
	s.mu.Unlock()
	if fn != nil {
		fn(err)
	}
}

// Load reads all three manifests. A missing manifest is an empty slice;
// malformed JSON, an unknown version, or an invalid record is an error.
func (s *Store) Load() (Loaded, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out Loaded
	sbRaw, err := readOptional(filepath.Join(s.dir, sandboxesFile))
	if err != nil {
		return Loaded{}, err
	}
	if sbRaw != nil {
		out.Sandboxes, err = decodeSandboxes(sandboxesFile, sbRaw)
		if err != nil {
			return Loaded{}, err
		}
	}
	snapRaw, err := readOptional(filepath.Join(s.dir, snapshotsFile))
	if err != nil {
		return Loaded{}, err
	}
	if snapRaw != nil {
		out.Snapshots, err = decodeSnapshots(snapshotsFile, snapRaw)
		if err != nil {
			return Loaded{}, err
		}
	}
	sessRaw, err := readOptional(filepath.Join(s.dir, sessionsFile))
	if err != nil {
		return Loaded{}, err
	}
	if sessRaw != nil {
		out.Sessions, err = decodeSessions(sessionsFile, sessRaw)
		if err != nil {
			return Loaded{}, err
		}
	}
	return out, nil
}

func readOptional(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

type manifestHeader struct {
	Version int               `json:"version"`
	Records []json.RawMessage `json:"records"`
}

func decodeHeader(name string, raw []byte) ([]json.RawMessage, error) {
	var h manifestHeader
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("%s: malformed manifest: %w", name, err)
	}
	if h.Version != manifestVersion {
		return nil, fmt.Errorf("%s: unsupported manifest version %d (want %d)", name, h.Version, manifestVersion)
	}
	return h.Records, nil
}

func encodeManifest(records any) ([]byte, error) {
	doc := struct {
		Version int `json:"version"`
		Records any `json:"records"`
	}{Version: manifestVersion, Records: records}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// persist runs collect, encode and the atomic write while holding s.mu.
//
// Lock order is store -> repo/registry: hooks fire outside the repo, sandbox
// and registry locks, and Records() never calls back into the store, so no
// path takes the repo or registry lock while holding the store lock in reverse.
func (s *Store) persist(name string, collect func() any) error {
	s.mu.Lock()
	data, err := encodeManifest(collect())
	if err == nil {
		err = s.writeManifestLocked(name, data)
	}
	s.mu.Unlock()
	if err != nil {
		s.report(err)
	}
	return err
}

// writeManifestLocked writes one manifest atomically. Callers hold s.mu.
func (s *Store) writeManifestLocked(name string, data []byte) error {
	// Records carry cwd and projectId, so keep the state dir and manifests
	// private to the daemon user on a shared host.
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create state dir %s: %w", s.dir, err)
	}
	tmp, err := os.CreateTemp(s.dir, name+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp manifest for %s: %w", name, err)
	}
	tmpName := tmp.Name()
	fail := func(cause error) error {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", name, cause)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close %s: %w", name, err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("chmod %s: %w", name, err)
	}
	if err := os.Rename(tmpName, filepath.Join(s.dir, name)); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename %s: %w", name, err)
	}
	d, err := os.Open(s.dir)
	if err != nil {
		return fmt.Errorf("open state dir %s: %w", s.dir, err)
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return fmt.Errorf("sync state dir %s: %w", s.dir, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close state dir %s: %w", s.dir, closeErr)
	}
	return nil
}

func encodeSandboxes(records []sandbox.Record) []sandboxJSON {
	encoded := make([]sandboxJSON, 0, len(records))
	for _, rec := range records {
		encoded = append(encoded, encodeSandbox(rec))
	}
	return encoded
}

func encodeSnapshots(records []snapshot.Snapshot) []snapshotJSON {
	encoded := make([]snapshotJSON, 0, len(records))
	for _, rec := range records {
		encoded = append(encoded, encodeSnapshot(rec))
	}
	return encoded
}

func encodeSessions(records []session.Record) []session.Record {
	out := make([]session.Record, len(records))
	copy(out, records)
	return out
}

func decodeSessions(name string, raw []byte) ([]session.Record, error) {
	items, err := decodeHeader(name, raw)
	if err != nil {
		return nil, err
	}
	out := make([]session.Record, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for i, item := range items {
		var rec session.Record
		if err := json.Unmarshal(item, &rec); err != nil {
			return nil, fmt.Errorf("%s: record %d: malformed record: %w", name, i, err)
		}
		if err := session.ValidateRecord(rec); err != nil {
			if rec.ID != "" {
				return nil, fmt.Errorf("%s: record %d %q: %w", name, i, rec.ID, err)
			}
			return nil, fmt.Errorf("%s: record %d: %w", name, i, err)
		}
		if _, dup := seen[rec.ID]; dup {
			return nil, fmt.Errorf("%s: record %d: duplicate session id %q", name, i, rec.ID)
		}
		seen[rec.ID] = struct{}{}
		out = append(out, rec)
	}
	return out, nil
}

// SaveSandboxes writes the sandbox manifest atomically.
func (s *Store) SaveSandboxes(records []sandbox.Record) error {
	return s.persist(sandboxesFile, func() any { return encodeSandboxes(records) })
}

// SaveSnapshots writes the snapshot manifest atomically.
func (s *Store) SaveSnapshots(records []snapshot.Snapshot) error {
	return s.persist(snapshotsFile, func() any { return encodeSnapshots(records) })
}

// SaveSessions writes the ended-session history manifest atomically.
func (s *Store) SaveSessions(records []session.Record) error {
	return s.persist(sessionsFile, func() any { return encodeSessions(records) })
}

// SaveSandboxesFrom collects and writes the sandbox manifest under one lock.
func (s *Store) SaveSandboxesFrom(records func() []sandbox.Record) error {
	return s.persist(sandboxesFile, func() any { return encodeSandboxes(records()) })
}

// SaveSnapshotsFrom collects and writes the snapshot manifest under one lock.
func (s *Store) SaveSnapshotsFrom(records func() []snapshot.Snapshot) error {
	return s.persist(snapshotsFile, func() any { return encodeSnapshots(records()) })
}

// SaveSessionsFrom collects and writes the session history manifest under one
// lock, for the catalogue's append hook.
func (s *Store) SaveSessionsFrom(records func() []session.Record) error {
	return s.persist(sessionsFile, func() any { return encodeSessions(records()) })
}

// Wire installs save hooks on repo and reg so every change is persisted. The
// record collection runs inside persist's lock, which is what keeps two
// concurrent hooks from writing their snapshots out of order.
func (s *Store) Wire(repo *sandbox.Repo, reg *snapshot.SnapshotRegistry) {
	repo.SetOnChange(func() {
		_ = s.SaveSandboxesFrom(repo.Records)
	})
	reg.SetOnChange(func() {
		_ = s.SaveSnapshotsFrom(reg.Records)
	})
}

// WireSessions installs the append hook on cat so every ended session is
// persisted. Restoring happens before this is called, so Load does not rewrite
// the manifest.
func (s *Store) WireSessions(cat *session.Catalogue) {
	cat.SetOnChange(func() {
		_ = s.SaveSessionsFrom(cat.Records)
	})
}
