package tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/state"
	"aiboxd/internal/domain/session"
)

func sampleSessionRecords() []session.Record {
	return []session.Record{
		{
			ID:               "sess_sb-1",
			SandboxID:        "sb-1",
			ProjectID:        "prj_a",
			Memory:           256,
			VCPUs:            1,
			Region:           "iad1",
			Timeout:          60000,
			Cwd:              "/vercel/sandbox",
			Status:           session.StatusStopped,
			RequestedAt:      1000,
			CreatedAt:        1000,
			UpdatedAt:        2000,
			StoppedAt:        2000,
			StopReason:       "snapshot",
			SourceSnapshotID: "snap-0",
			SnapshottedAt:    1500,
		},
		{
			ID:          "sess_sb-2",
			SandboxID:   "sb-2",
			ProjectID:   "prj_b",
			Memory:      512,
			VCPUs:       2,
			Region:      "iad1",
			Timeout:     60000,
			Cwd:         "/vercel/sandbox",
			Status:      session.StatusStopped,
			RequestedAt: 3000,
			CreatedAt:   3000,
			UpdatedAt:   4000,
		},
	}
}

// TestSaveLoadRoundTripPreservesSessionRecords pins the third manifest: its own
// file sessions.json under the state dir, version 1, records round-tripping
// through Load().Sessions.
func TestSaveLoadRoundTripPreservesSessionRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := state.NewStore(dir)
	want := sampleSessionRecords()
	if err := store.SaveSessions(want); err != nil {
		t.Fatalf("SaveSessions: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sessions.json"))
	if err != nil {
		t.Fatalf("read sessions.json: %v", err)
	}
	var doc struct {
		Version int               `json:"version"`
		Records []json.RawMessage `json:"records"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("sessions.json is not valid JSON: %v", err)
	}
	if doc.Version != 1 || len(doc.Records) != len(want) {
		t.Fatalf("manifest = version %d, %d records; want version 1, %d records",
			doc.Version, len(doc.Records), len(want))
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(loaded.Sessions, want) {
		t.Fatalf("loaded sessions = %+v, want %+v", loaded.Sessions, want)
	}
}

// TestWireSessionsPersistsCatalogueAppends pins that WireSessions installs the
// catalogue's on-change hook so an Append writes sessions.json.
func TestWireSessionsPersistsCatalogueAppends(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := state.NewStore(dir)
	cat := session.NewCatalogue()
	store.WireSessions(cat)

	rec := sampleSessionRecords()[0]
	if err := cat.Append(rec); err != nil {
		t.Fatalf("Append: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Sessions) != 1 || !reflect.DeepEqual(loaded.Sessions[0], rec) {
		t.Fatalf("persisted sessions = %+v, want [%+v]", loaded.Sessions, rec)
	}
}

// TestLoadRejectsInvalidSessionManifest pins the fail-closed rules: malformed
// JSON, unknown status, duplicate ids and invalid sandbox ids are startup errors
// naming sessions.json and the offending record.
func TestLoadRejectsInvalidSessionManifest(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantSub string
	}{
		{"malformed", `{"version":1,"records":[`, "sessions.json"},
		{"unknown version", `{"version":2,"records":[]}`, "sessions.json"},
		{
			"unknown status",
			`{"version":1,"records":[{"id":"sess_sb-1","sandboxId":"sb-1","status":"bogus"}]}`,
			"sess_sb-1",
		},
		{
			"duplicate id",
			`{"version":1,"records":[{"id":"sess_sb-1","sandboxId":"sb-1","status":"stopped"},` +
				`{"id":"sess_sb-1","sandboxId":"sb-1","status":"stopped"}]}`,
			"sess_sb-1",
		},
		{
			"empty id",
			`{"version":1,"records":[{"id":"","sandboxId":"sb-1","status":"stopped"}]}`,
			"sessions.json",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "sessions.json"), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := state.NewStore(dir).Load()
			if err == nil {
				t.Fatalf("Load with %s sessions.json = nil, want error", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err, tc.wantSub)
			}
		})
	}
}
