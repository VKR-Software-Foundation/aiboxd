package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/state"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
)

// blockedStateDir creates a state dir whose manifest path is a directory, so
// the atomic rename onto it fails with an error naming that manifest.
func blockedStateDir(t *testing.T, manifest string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(filepath.Join(dir, manifest), 0o755); err != nil {
		t.Fatalf("create blocking manifest dir %s: %v", manifest, err)
	}
	return dir
}

// TestWireReportsSandboxManifestSaveFailure: with the store wired, a failed
// sandboxes.json save must reach the installed error hook and name the manifest,
// and the daemon must not panic.
func TestWireReportsSandboxManifestSaveFailure(t *testing.T) {
	store := state.NewStore(blockedStateDir(t, "sandboxes.json"))
	var got []error
	store.SetOnError(func(err error) { got = append(got, err) })

	repo := sandbox.NewRepo()
	reg := snapshot.NewSnapshotRegistry()
	store.Wire(repo, reg)

	sb, err := sandbox.NewSandboxFromRecord(sampleSandboxRecord(t))
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	repo.Put(sb)

	if len(got) == 0 {
		t.Fatal("a failed sandboxes.json save was not reported to the error hook")
	}
	if !strings.Contains(got[0].Error(), "sandboxes.json") {
		t.Errorf("reported error = %q, want it to name sandboxes.json", got[0])
	}
}

// TestWireSessionsReportsSessionManifestSaveFailure: the session catalogue's
// append hook has the same contract: a failed sessions.json save is reported
// with the manifest name, not discarded.
func TestWireSessionsReportsSessionManifestSaveFailure(t *testing.T) {
	store := state.NewStore(blockedStateDir(t, "sessions.json"))
	var got []error
	store.SetOnError(func(err error) { got = append(got, err) })

	cat := session.NewCatalogue()
	store.WireSessions(cat)
	if err := cat.Append(sampleSessionRecords()[0]); err != nil {
		t.Fatalf("Append: %v", err)
	}

	if len(got) == 0 {
		t.Fatal("a failed sessions.json save was not reported to the error hook")
	}
	if !strings.Contains(got[0].Error(), "sessions.json") {
		t.Errorf("reported error = %q, want it to name sessions.json", got[0])
	}
}

// TestSaveFailureWithNilOnErrorDoesNotPanic: no error hook installed is not an
// error; the failed save must leave it at returning normally.
func TestSaveFailureWithNilOnErrorDoesNotPanic(t *testing.T) {
	store := state.NewStore(blockedStateDir(t, "sandboxes.json"))
	repo := sandbox.NewRepo()
	reg := snapshot.NewSnapshotRegistry()
	store.Wire(repo, reg)

	sb, err := sandbox.NewSandboxFromRecord(sampleSandboxRecord(t))
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	repo.Put(sb)
}
