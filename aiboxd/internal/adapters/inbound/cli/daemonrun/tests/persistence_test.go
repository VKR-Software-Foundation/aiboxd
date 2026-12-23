package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/adapters/outbound/state"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/image"
)

func persistedOptions(t *testing.T, backendName, cacheDir string) *options.Options {
	t.Helper()
	o := &options.Options{}
	o.Options.Backend = backendName
	o.Options.CacheDir = cacheDir
	return o
}

func persistedImage(t *testing.T) image.ImageRef {
	t.Helper()
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	return ref
}

func seedPersistedState(t *testing.T, cacheDir string, sandboxes []sandbox.Record, snapshots []snapshot.Snapshot) {
	t.Helper()
	store := state.NewStore(filepath.Join(cacheDir, "state"))
	if err := store.SaveSandboxes(sandboxes); err != nil {
		t.Fatalf("SaveSandboxes: %v", err)
	}
	if err := store.SaveSnapshots(snapshots); err != nil {
		t.Fatalf("SaveSnapshots: %v", err)
	}
}

// TestRestoreAndSweepPassesLoadedRecordsAsLiveSets pins that startup restores
// the persisted sandbox and snapshot records BEFORE the artifact sweep, and
// hands the restored ids to the sweep as its live keep sets.
func TestRestoreAndSweepPassesLoadedRecordsAsLiveSets(t *testing.T) {
	cacheDir := t.TempDir()
	img := persistedImage(t)
	now := time.Now().UTC()
	sandboxes := []sandbox.Record{
		{
			ID:           "sb-run",
			Image:        img,
			MemoryMiB:    sandbox.MemoryMiB(256),
			VCPUs:        sandbox.VCPUs(1),
			State:        sandbox.StateReady,
			MachineRef:   sandbox.MachineRef(4242),
			SessionEpoch: 1,
			Attachment: &sandbox.AttachmentSpec{
				NetworkID:  "netns-sb-run",
				TAP:        "tap-sb-run",
				IP:         "10.0.0.2",
				PrefixLen:  30,
				MAC:        "aa:fc:00:00:00:01",
				HostPeer:   "vh-sb-run",
				HostPeerIP: "10.0.1.2",
			},
		},
		{
			ID:           "sb-stopped",
			Image:        img,
			MemoryMiB:    sandbox.MemoryMiB(256),
			VCPUs:        sandbox.VCPUs(1),
			State:        sandbox.StateStopped,
			SessionEpoch: 2,
			Attachment: &sandbox.AttachmentSpec{
				IP:        "10.0.0.3",
				PrefixLen: 30,
				MAC:       "aa:fc:00:00:00:02",
			},
		},
	}
	snapshots := []snapshot.Snapshot{
		{ID: "snap-live", Status: snapshot.SnapshotStatusCreated, CreatedAt: now, UpdatedAt: now},
		{ID: "snap-deleted", Status: snapshot.SnapshotStatusDeleted, CreatedAt: now, UpdatedAt: now},
	}
	seedPersistedState(t, cacheDir, sandboxes, snapshots)

	repo := sandbox.NewRepo()
	reg := snapshot.NewSnapshotRegistry()
	artifacts := fake.NewArtifactStore(fake.NewRecorder())
	if err := daemonrun.RestoreAndSweep(context.Background(), persistedOptions(t, options.BackendReal, cacheDir), repo, reg, nil, artifacts, nil); err != nil {
		t.Fatalf("restoreAndSweep: %v", err)
	}

	sweeps := artifacts.Sweeps()
	if len(sweeps) != 1 {
		t.Fatalf("SweepTransient called %d time(s), want 1", len(sweeps))
	}
	if want := []string{"sb-run", "sb-stopped"}; !reflect.DeepEqual(sweeps[0].Sandboxes, want) {
		t.Fatalf("sweep live sandboxes = %v, want %v", sweeps[0].Sandboxes, want)
	}
	if want := []string{"snap-live"}; !reflect.DeepEqual(sweeps[0].Snapshots, want) {
		t.Fatalf("sweep live snapshots = %v, want %v", sweeps[0].Snapshots, want)
	}

	// The running record is reconciled: state Failed, machine ref 0, live
	// network handles gone, address metadata kept.
	run, err := repo.Get("sb-run")
	if err != nil {
		t.Fatalf("Get(sb-run): %v", err)
	}
	if run.State() != sandbox.StateFailed {
		t.Fatalf("sb-run state = %v, want Failed", run.State())
	}
	if run.MachineRef() != 0 {
		t.Fatalf("sb-run machine ref = %d, want 0", run.MachineRef())
	}
	att := run.Attachment()
	if att == nil {
		t.Fatal("sb-run attachment = nil, want address metadata kept")
	}
	if att.NetworkID() != "" || att.TAP() != "" {
		t.Fatalf("sb-run live handles survived: network=%q tap=%q", att.NetworkID(), att.TAP())
	}
	if att.IP() != "10.0.0.2" || att.PrefixLen() != 30 || att.MAC() != "aa:fc:00:00:00:01" {
		t.Fatalf("sb-run address metadata dropped: %+v", att)
	}

	// The stopped record is untouched apart from clearing any machine ref.
	stopped, err := repo.Get("sb-stopped")
	if err != nil {
		t.Fatalf("Get(sb-stopped): %v", err)
	}
	if stopped.State() != sandbox.StateStopped {
		t.Fatalf("sb-stopped state = %v, want Stopped", stopped.State())
	}
	if stopped.Attachment() == nil || stopped.Attachment().IP() != "10.0.0.3" {
		t.Fatalf("sb-stopped attachment = %+v, want address kept", stopped.Attachment())
	}

	// Deleted snapshots are restored but are not live.
	if _, err := reg.Get("snap-live"); err != nil {
		t.Fatalf("Get(snap-live): %v", err)
	}
	if _, err := reg.Get("snap-deleted"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("Get(snap-deleted) = %v, want ErrSnapshotNotFound", err)
	}
	if got, err := reg.GetIncludingDeleted("snap-deleted"); err != nil || got.Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("GetIncludingDeleted(snap-deleted) = %+v, %v", got, err)
	}
}

// TestRestoreAndSweepFailsClosedOnCorruptManifest pins the startup failure rule:
// a manifest that cannot be loaded stops startup with the path and reason, and
// the artifact sweep is NEVER called (so no disk is reclaimed on a partial view).
func TestRestoreAndSweepFailsClosedOnCorruptManifest(t *testing.T) {
	for _, name := range []string{"sandboxes.json", "snapshots.json", "sessions.json"} {
		t.Run(name, func(t *testing.T) {
			cacheDir := t.TempDir()
			stateDir := filepath.Join(cacheDir, "state")
			if err := os.MkdirAll(stateDir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(stateDir, name)
			if err := os.WriteFile(path, []byte(`{"version":1,"records":[`), 0o644); err != nil {
				t.Fatal(err)
			}
			repo := sandbox.NewRepo()
			reg := snapshot.NewSnapshotRegistry()
			artifacts := fake.NewArtifactStore(fake.NewRecorder())
			err := daemonrun.RestoreAndSweep(context.Background(), persistedOptions(t, options.BackendReal, cacheDir), repo, reg, nil, artifacts, nil)
			if err == nil {
				t.Fatalf("restoreAndSweep with corrupt %s = nil, want startup error", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("startup error %q does not name the corrupt manifest %s", err, name)
			}
			if got := artifacts.Sweeps(); len(got) != 0 {
				t.Fatalf("artifact sweep ran %d time(s) after a corrupt manifest: %+v", len(got), got)
			}
		})
	}
}

// TestRestoreAndSweepRealBackendNilRegistryFailsClosed pins that a nil snapshot
// registry is a startup error, not a panic, and that the sweep never runs on
// that partial view.
func TestRestoreAndSweepRealBackendNilRegistryFailsClosed(t *testing.T) {
	cacheDir := t.TempDir()
	repo := sandbox.NewRepo()
	artifacts := fake.NewArtifactStore(fake.NewRecorder())
	err := daemonrun.RestoreAndSweep(context.Background(), persistedOptions(t, options.BackendReal, cacheDir), repo, nil, nil, artifacts, nil)
	if err == nil {
		t.Fatal("restoreAndSweep with a nil registry = nil, want startup error")
	}
	if !strings.Contains(err.Error(), "registry") {
		t.Errorf("startup error %q does not mention the nil snapshot registry", err)
	}
	if got := artifacts.Sweeps(); len(got) != 0 {
		t.Fatalf("artifact sweep ran %d time(s) after a nil registry: %+v", len(got), got)
	}
}

// TestRestoreAndSweepRestoresSessionHistory pins that startup restores the
// persisted session history into the catalogue, so GET /v2/sandboxes/sessions
// still answers for epochs the previous process ended.
func TestRestoreAndSweepRestoresSessionHistory(t *testing.T) {
	cacheDir := t.TempDir()
	want := []session.Record{
		{
			ID:            "sess_sb-old",
			SandboxID:     "sb-old",
			ProjectID:     "prj_a",
			Memory:        256,
			VCPUs:         1,
			Region:        "iad1",
			Timeout:       60000,
			Cwd:           "/vercel/sandbox",
			Status:        session.StatusStopped,
			RequestedAt:   1000,
			CreatedAt:     1000,
			UpdatedAt:     2000,
			StoppedAt:     2000,
			StopReason:    sandbox.StopReasonSnapshot,
			SnapshottedAt: 1500,
		},
	}
	store := state.NewStore(filepath.Join(cacheDir, "state"))
	if err := store.SaveSessions(want); err != nil {
		t.Fatalf("SaveSessions: %v", err)
	}
	repo := sandbox.NewRepo()
	reg := snapshot.NewSnapshotRegistry()
	cat := session.NewCatalogue()
	artifacts := fake.NewArtifactStore(fake.NewRecorder())
	if err := daemonrun.RestoreAndSweep(context.Background(), persistedOptions(t, options.BackendReal, cacheDir), repo, reg, cat, artifacts, nil); err != nil {
		t.Fatalf("restoreAndSweep: %v", err)
	}
	if got := cat.Records(); !reflect.DeepEqual(got, want) {
		t.Fatalf("restored session history = %+v, want %+v", got, want)
	}
}

// TestRestoreAndSweepFakeBackendIsEphemeral pins that the fake backend never
// reads or writes the persisted state directory; it sweeps with empty live sets.
func TestRestoreAndSweepFakeBackendIsEphemeral(t *testing.T) {
	cacheDir := t.TempDir()
	stateDir := filepath.Join(cacheDir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(stateDir, "sandboxes.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := sandbox.NewRepo()
	reg := snapshot.NewSnapshotRegistry()
	artifacts := fake.NewArtifactStore(fake.NewRecorder())
	if err := daemonrun.RestoreAndSweep(context.Background(), persistedOptions(t, options.BackendFake, cacheDir), repo, reg, nil, artifacts, nil); err != nil {
		t.Fatalf("fake backend restoreAndSweep: %v (the fake backend must stay ephemeral)", err)
	}
	sweeps := artifacts.Sweeps()
	if len(sweeps) != 1 {
		t.Fatalf("SweepTransient called %d time(s), want 1", len(sweeps))
	}
	if len(sweeps[0].Sandboxes) != 0 || len(sweeps[0].Snapshots) != 0 {
		t.Fatalf("fake backend sweep live sets = %+v, want empty", sweeps[0])
	}
	if got, err := os.ReadFile(corrupt); err != nil || string(got) != "{not json" {
		t.Fatalf("fake backend touched the state manifest: %q, %v", got, err)
	}
}
