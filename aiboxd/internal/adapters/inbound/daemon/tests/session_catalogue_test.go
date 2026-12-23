package tests

import (
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/shared/image"
)

// TestCatalogueDoesNotFabricateTimesForRestoredSessions pins that history
// recorded for a restored sandbox does not claim the session was requested,
// created or updated at the instant its epoch advanced. The view store is
// in-process only, so a restored sandbox has no view; the catalogue must leave
// the times it cannot know at zero (omitted from the manifest) rather than
// copying the observation instant into them.
func TestCatalogueDoesNotFabricateTimesForRestoredSessions(t *testing.T) {
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	restored, err := sandbox.NewSandboxFromRecord(sandbox.Record{
		ID:           "sb-restored",
		Image:        ref,
		MemoryMiB:    sandbox.MemoryMiB(256),
		VCPUs:        sandbox.VCPUs(1),
		State:        sandbox.StateStopped,
		SessionEpoch: 1,
	})
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	repo := sandbox.NewRepo()
	repo.Put(restored)

	cat := session.NewCatalogue()
	deps := &handlers.Deps{Repo: repo, Views: views.NewStore()}
	deps.AttachSessions(cat)

	before := time.Now().UnixMilli()
	if err := restored.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	after := time.Now().UnixMilli()

	got := cat.Records()
	if len(got) != 1 {
		t.Fatalf("epoch advance appended %d records, want 1: %+v", len(got), got)
	}
	rec := got[0]
	if rec.ID != "sess_sb-restored" {
		t.Fatalf("record id = %q, want sess_sb-restored", rec.ID)
	}
	for _, field := range []struct {
		name string
		at   int64
	}{
		{"requestedAt", rec.RequestedAt},
		{"createdAt", rec.CreatedAt},
		{"updatedAt", rec.UpdatedAt},
	} {
		if field.at >= before && field.at <= after {
			t.Errorf("%s = %d is the advance instant [%d, %d]; the view store never saw this sandbox, so the time is unknown",
				field.name, field.at, before, after)
		}
		if field.at != 0 {
			t.Errorf("%s = %d, want 0 (unknown, omitted from the manifest)", field.name, field.at)
		}
	}
	if rec.ProjectID != "" {
		t.Errorf("ProjectID = %q, want empty: the project is recorded only in the in-process view and is not durable", rec.ProjectID)
	}
}
