package tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/state"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/image"
)

func testImage(t *testing.T, s string) image.ImageRef {
	t.Helper()
	ref, err := image.ParseImageRef(s)
	if err != nil {
		t.Fatalf("ParseImageRef(%q): %v", s, err)
	}
	return ref
}

func testTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("time.Parse(%q): %v", s, err)
	}
	return at
}

func sampleSandboxRecord(t *testing.T) sandbox.Record {
	t.Helper()
	return sandbox.Record{
		ID:           "sb-1",
		Image:        testImage(t, "alpine:3.20"),
		MemoryMiB:    sandbox.MemoryMiB(512),
		VCPUs:        sandbox.VCPUs(2),
		State:        sandbox.StateStopped,
		MachineRef:   sandbox.MachineRef(4242),
		SessionEpoch: 3,
		Attachment: &sandbox.AttachmentSpec{
			NetworkID:  "netns-sb-1",
			TAP:        "tap-sb-1",
			IP:         "10.0.0.2",
			PrefixLen:  30,
			MAC:        "aa:fc:00:00:00:01",
			HostPeer:   "vh-sb-1",
			HostPeerIP: "10.0.1.2",
			Uplink:     "eth0",
		},
		CurrentSnapshotID: "snap-1",
		WritablePreserved: true,
		SnapshottedAt:     testTime(t, "2026-12-20T10:11:12Z"),
		StopReason:        sandbox.StopReasonSnapshot,
		Ports:             []int{3000},
		Env:               map[string]string{"FOO": "bar"},
	}
}

func sampleSnapshots(t *testing.T) []snapshot.Snapshot {
	t.Helper()
	created := testTime(t, "2026-12-20T10:11:12Z")
	updated := testTime(t, "2026-12-20T10:12:13Z")
	expires := testTime(t, "2027-01-20T10:11:12Z")
	return []snapshot.Snapshot{
		{
			ID:              "snap-1",
			SourceSessionID: "sess_sb-1",
			SourceSandboxID: "sb-1",
			Region:          "local",
			Image:           "alpine:3.20",
			SizeBytes:       4096,
			CreatedAt:       created,
			UpdatedAt:       updated,
			ExpiresAt:       expires,
			CreationMethod:  "snapshot",
			ParentID:        "snap-0",
			Status:          snapshot.SnapshotStatusCreated,
		},
		{
			ID:        "snap-2",
			CreatedAt: created,
			UpdatedAt: updated,
			Status:    snapshot.SnapshotStatusDeleted,
		},
	}
}

func TestSaveLoadRoundTripPreservesRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := state.NewStore(dir)

	wantSandboxes := []sandbox.Record{sampleSandboxRecord(t)}
	if err := store.SaveSandboxes(wantSandboxes); err != nil {
		t.Fatalf("SaveSandboxes: %v", err)
	}
	wantSnapshots := sampleSnapshots(t)
	if err := store.SaveSnapshots(wantSnapshots); err != nil {
		t.Fatalf("SaveSnapshots: %v", err)
	}

	// No temp file is left behind and both manifests are present.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	if !names["sandboxes.json"] || !names["snapshots.json"] || len(names) != 2 {
		t.Fatalf("state dir entries = %v, want exactly sandboxes.json and snapshots.json", names)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(loaded.Sandboxes, wantSandboxes) {
		t.Fatalf("loaded sandboxes = %+v, want %+v", loaded.Sandboxes, wantSandboxes)
	}
	if !reflect.DeepEqual(loaded.Snapshots, wantSnapshots) {
		t.Fatalf("loaded snapshots = %+v, want %+v", loaded.Snapshots, wantSnapshots)
	}
}

// TestManifestPermissionsArePrivate: state manifests carry cwd/projectId and
// must not be readable by other users on a shared host.
func TestManifestPermissionsArePrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := state.NewStore(dir)
	if err := store.SaveSandboxes([]sandbox.Record{sampleSandboxRecord(t)}); err != nil {
		t.Fatalf("SaveSandboxes: %v", err)
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat state dir: %v", err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Errorf("state dir mode = %04o, want 0700", got)
	}
	fi, err := os.Stat(filepath.Join(dir, "sandboxes.json"))
	if err != nil {
		t.Fatalf("stat manifest: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("manifest mode = %04o, want 0600", got)
	}
}

func TestManifestHasVersionAndRecords(t *testing.T) {
	dir := t.TempDir()
	store := state.NewStore(dir)
	if err := store.SaveSandboxes([]sandbox.Record{sampleSandboxRecord(t)}); err != nil {
		t.Fatalf("SaveSandboxes: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sandboxes.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var doc struct {
		Version int               `json:"version"`
		Records []json.RawMessage `json:"records"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	if doc.Version != 1 {
		t.Fatalf("version = %d, want 1", doc.Version)
	}
	if len(doc.Records) != 1 {
		t.Fatalf("records len = %d, want 1", len(doc.Records))
	}
}

func TestLoadMissingManifestsIsEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "does-not-exist")
	loaded, err := state.NewStore(dir).Load()
	if err != nil {
		t.Fatalf("Load on a missing dir: %v", err)
	}
	if len(loaded.Sandboxes) != 0 || len(loaded.Snapshots) != 0 {
		t.Fatalf("Load on missing manifests = %+v, want empty", loaded)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Load created the state dir: stat err = %v", err)
	}
}

func TestLoadRejectsCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sandboxes.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := state.NewStore(dir).Load(); err == nil {
		t.Fatal("Load of corrupt sandboxes.json = nil, want error")
	}

	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "snapshots.json"), []byte("["), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := state.NewStore(dir2).Load(); err == nil {
		t.Fatal("Load of corrupt snapshots.json = nil, want error")
	}
}

func TestLoadRejectsUnknownVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sandboxes.json"),
		[]byte(`{"version":99,"records":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := state.NewStore(dir).Load(); err == nil {
		t.Fatal("Load of version 99 = nil, want error")
	}

	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "snapshots.json"),
		[]byte(`{"version":0,"records":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := state.NewStore(dir2).Load(); err == nil {
		t.Fatal("Load of version 0 = nil, want error")
	}
}

func TestLoadRejectsInvalidRecordID(t *testing.T) {
	dir := t.TempDir()
	bad := `{"version":1,"records":[{"id":"../escape","image":"alpine:3.20","memoryMiB":256,"vcpus":1,"state":"stopped","sessionEpoch":1}]}`
	if err := os.WriteFile(filepath.Join(dir, "sandboxes.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := state.NewStore(dir).Load()
	if err == nil {
		t.Fatal("Load with sandbox id ../escape = nil, want error")
	}
	if !strings.Contains(err.Error(), "../escape") {
		t.Errorf("error %q does not name the invalid record id", err)
	}

	dir2 := t.TempDir()
	badSnap := `{"version":1,"records":[{"id":"../escape","status":"created"}]}`
	if err := os.WriteFile(filepath.Join(dir2, "snapshots.json"), []byte(badSnap), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = state.NewStore(dir2).Load()
	if err == nil {
		t.Fatal("Load with snapshot id ../escape = nil, want error")
	}
	if !strings.Contains(err.Error(), "../escape") {
		t.Errorf("error %q does not name the invalid record id", err)
	}
}

func TestLoadRejectsUnknownStateAndStatus(t *testing.T) {
	dir := t.TempDir()
	bad := `{"version":1,"records":[{"id":"sb-1","image":"alpine:3.20","memoryMiB":256,"vcpus":1,"state":"bogus","sessionEpoch":1}]}`
	if err := os.WriteFile(filepath.Join(dir, "sandboxes.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := state.NewStore(dir).Load(); err == nil {
		t.Fatal("Load with unknown state = nil, want error")
	}

	dir2 := t.TempDir()
	badSnap := `{"version":1,"records":[{"id":"snap-1","status":"bogus"}]}`
	if err := os.WriteFile(filepath.Join(dir2, "snapshots.json"), []byte(badSnap), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := state.NewStore(dir2).Load(); err == nil {
		t.Fatal("Load with unknown snapshot status = nil, want error")
	}
}

func TestConcurrentSavesAreRaceSafeAndLeaveValidJSON(t *testing.T) {
	dir := t.TempDir()
	store := state.NewStore(dir)
	const writers = 8
	const iterations = 10
	var wg sync.WaitGroup
	errs := make(chan error, writers*iterations)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rec := sampleSandboxRecord(t)
			rec.ID = "sb-" + string(rune('a'+w))
			for i := 0; i < iterations; i++ {
				if err := store.SaveSandboxes([]sandbox.Record{rec}); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent SaveSandboxes: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sandboxes.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var doc struct {
		Version int               `json:"version"`
		Records []json.RawMessage `json:"records"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("manifest after concurrent saves is not valid JSON: %v", err)
	}
	if doc.Version != 1 || len(doc.Records) != 1 {
		t.Fatalf("manifest after concurrent saves = version %d, %d records", doc.Version, len(doc.Records))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temp file %q survived concurrent saves", e.Name())
		}
	}
}

func TestWirePersistsRepoAndRegistryChanges(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := state.NewStore(dir)
	var saveErrs []error
	store.SetOnError(func(err error) { saveErrs = append(saveErrs, err) })

	repo := sandbox.NewRepo()
	reg := snapshot.NewSnapshotRegistry()
	store.Wire(repo, reg)

	rec := sampleSandboxRecord(t)
	sb, err := sandbox.NewSandboxFromRecord(rec)
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	repo.Put(sb)
	reg.Put(snapshot.Snapshot{ID: "snap-a", Status: snapshot.SnapshotStatusCreated})

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Sandboxes) != 1 || loaded.Sandboxes[0].ID != "sb-1" {
		t.Fatalf("persisted sandboxes = %+v, want sb-1", loaded.Sandboxes)
	}
	if len(loaded.Snapshots) != 1 || loaded.Snapshots[0].ID != "snap-a" {
		t.Fatalf("persisted snapshots = %+v, want snap-a", loaded.Snapshots)
	}

	// Aggregate mutation triggers persistence of the new state.
	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	loaded, err = store.Load()
	if err != nil {
		t.Fatalf("Load after NewSession: %v", err)
	}
	if loaded.Sandboxes[0].State != sandbox.StateBooting || loaded.Sandboxes[0].SessionEpoch != rec.SessionEpoch+1 {
		t.Fatalf("persisted sandbox after NewSession = %+v, want Booting epoch %d", loaded.Sandboxes[0], rec.SessionEpoch+1)
	}

	// Registry MarkDeleted triggers persistence of the deleted status.
	if _, err := reg.MarkDeleted("snap-a"); err != nil {
		t.Fatalf("MarkDeleted: %v", err)
	}
	loaded, err = store.Load()
	if err != nil {
		t.Fatalf("Load after MarkDeleted: %v", err)
	}
	if loaded.Snapshots[0].Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("persisted snapshot status = %q, want deleted", loaded.Snapshots[0].Status)
	}
	if len(saveErrs) != 0 {
		t.Fatalf("unexpected save errors: %v", saveErrs)
	}
}

func TestLoadRejectsDuplicateSnapshotID(t *testing.T) {
	dir := t.TempDir()
	dup := `{"version":1,"records":[{"id":"snap-dup","status":"created"},{"id":"snap-dup","status":"deleted"}]}`
	if err := os.WriteFile(filepath.Join(dir, "snapshots.json"), []byte(dup), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := state.NewStore(dir).Load()
	if err == nil {
		t.Fatal("Load with duplicate snapshot id = nil, want error")
	}
	if !strings.Contains(err.Error(), "snap-dup") {
		t.Errorf("error %q does not name the duplicate snapshot id", err)
	}
}

func TestLoadRejectsInvalidSnapshotReferenceIDs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		record  string
		wantSub string
	}{
		{
			name:    "source sandbox id",
			record:  `{"id":"snap-1","sourceSandboxId":"../escape","status":"created"}`,
			wantSub: "../escape",
		},
		{
			name:    "parent snapshot id",
			record:  `{"id":"snap-1","parentId":"../escape","status":"created"}`,
			wantSub: "../escape",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			doc := `{"version":1,"records":[` + tc.record + `]}`
			if err := os.WriteFile(filepath.Join(dir, "snapshots.json"), []byte(doc), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := state.NewStore(dir).Load()
			if err == nil {
				t.Fatalf("Load with invalid %s = nil, want error", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not name the invalid %s %q", err, tc.name, tc.wantSub)
			}
		})
	}
}

// TestTimestampsRoundTripInUTC pins that timePtr serializes the same instant in
// UTC: the instant is preserved, the original location is not.
func TestTimestampsRoundTripInUTC(t *testing.T) {
	dir := t.TempDir()
	store := state.NewStore(dir)
	zone := time.FixedZone("UTC+2", 2*60*60)
	want := time.Date(2026, 12, 20, 12, 11, 12, 0, zone)
	rec := sampleSandboxRecord(t)
	rec.SnapshottedAt = want
	if err := store.SaveSandboxes([]sandbox.Record{rec}); err != nil {
		t.Fatalf("SaveSandboxes: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := loaded.Sandboxes[0].SnapshottedAt
	if !got.Equal(want) {
		t.Fatalf("SnapshottedAt = %v, want same instant %v", got, want)
	}
	if got.Location() != time.UTC {
		t.Fatalf("SnapshottedAt location = %v, want UTC", got.Location())
	}
}

func TestSaveErrorIsReportedToOnError(t *testing.T) {
	parent := t.TempDir()
	// A regular file where the state directory should be makes MkdirAll fail.
	blocked := filepath.Join(parent, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := state.NewStore(blocked)
	var got []error
	store.SetOnError(func(err error) { got = append(got, err) })

	repo := sandbox.NewRepo()
	reg := snapshot.NewSnapshotRegistry()
	store.Wire(repo, reg)
	reg.Put(snapshot.Snapshot{ID: "snap-1", Status: snapshot.SnapshotStatusCreated})
	if len(got) == 0 {
		t.Fatal("a save failure was not reported to the error handler")
	}
}

func persistTestRecord(t *testing.T, id string) sandbox.Record {
	t.Helper()
	return sandbox.Record{
		ID:           id,
		Image:        testImage(t, "alpine:3.20"),
		MemoryMiB:    sandbox.MemoryMiB(256),
		VCPUs:        sandbox.VCPUs(1),
		State:        sandbox.StateStopped,
		SessionEpoch: 1,
	}
}

// TestPersistSerializesCollectionAndWrite pins that snapshot collection happens
// inside the persist lock: an older save that is still collecting must finish
// writing before a newer save collects and writes, so an older snapshot can
// never overwrite a newer manifest.
func TestPersistSerializesCollectionAndWrite(t *testing.T) {
	store := state.NewStore(t.TempDir())
	oldRec := persistTestRecord(t, "sb-old")
	newRec := persistTestRecord(t, "sb-new")

	collecting := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	var oldErr, newErr error

	wg.Add(1)
	go func() {
		defer wg.Done()
		oldErr = store.SaveSandboxesFrom(func() []sandbox.Record {
			close(collecting)
			<-release
			return []sandbox.Record{oldRec}
		})
	}()
	<-collecting // the older save holds the persist lock while collecting

	wg.Add(1)
	go func() {
		defer wg.Done()
		newErr = store.SaveSandboxesFrom(func() []sandbox.Record {
			return []sandbox.Record{newRec}
		})
	}()
	close(release)
	wg.Wait()
	if oldErr != nil || newErr != nil {
		t.Fatalf("persist errors = old %v, new %v", oldErr, newErr)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Sandboxes) != 1 || loaded.Sandboxes[0].ID != "sb-new" {
		t.Fatalf("persisted sandboxes = %+v, want the newer record sb-new", loaded.Sandboxes)
	}
}
