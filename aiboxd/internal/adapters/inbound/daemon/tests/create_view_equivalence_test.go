package tests

import (
	"net/http"
	"reflect"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/views"
)

// TestCreateRoutesBuildTheSameView drives the image create and the snapshot
// create with the same request fields and compares the views they record: the
// two routes describe ONE thing ("the view for a sandbox created right now"),
// so every field must match except SourceSnapshotID, which the snapshot route
// sets and the image route leaves empty.
//
// MUTATION: drop the timeout default from the shared constructor → both routes
// still agree with each other but record Timeout 0, so the wantTimeout assertion
// here goes red for the omitted-timeout case.
func TestCreateRoutesBuildTheSameView(t *testing.T) {
	const (
		teamID    = "team_7"
		projectID = "prj_7"
	)
	for _, tc := range []struct {
		name        string
		timeoutJSON string
		wantTimeout int64
	}{
		{"omitted timeout gets the default", "", handlers.DefaultTimeoutMS},
		{"explicit timeout is preserved", `,"timeout":120000`, 120000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSnapshotHarness(t)
			snap := h.mustSnapshot(t, "view-origin").Snapshot

			imageBody := []byte(`{"projectId":"` + projectID + `","name":"view-image",` +
				`"image":"vercel/sandbox/universal:latest","env":{"A":"1"}` + tc.timeoutJSON + `}`)
			rec := h.post(t, "/v3/sandboxes?teamId="+teamID, imageBody)
			if rec.Code != http.StatusOK {
				t.Fatalf("image create: status = %d; body %s", rec.Code, rec.Body.String())
			}

			snapBody := []byte(`{"projectId":"` + projectID + `","name":"view-snap",` +
				`"source":{"type":"snapshot","snapshotId":"` + snap.ID + `"},` +
				`"env":{"A":"1"}` + tc.timeoutJSON + `}`)
			rec = h.post(t, "/v3/sandboxes?teamId="+teamID, snapBody)
			if rec.Code != http.StatusOK {
				t.Fatalf("snapshot create: status = %d; body %s", rec.Code, rec.Body.String())
			}

			imageView, ok := h.srv.Views.Get("view-image")
			if !ok {
				t.Fatal("image create recorded no view")
			}
			snapView, ok := h.srv.Views.Get("view-snap")
			if !ok {
				t.Fatal("snapshot create recorded no view")
			}

			if imageView.SourceSnapshotID != "" {
				t.Errorf("image create SourceSnapshotID = %q, want empty", imageView.SourceSnapshotID)
			}
			if snapView.SourceSnapshotID != snap.ID {
				t.Errorf("snapshot create SourceSnapshotID = %q, want %q", snapView.SourceSnapshotID, snap.ID)
			}

			// Both routes stamp the same instant on all three timestamps. The
			// instants come from the wall clock on two separate requests, so
			// compare the rule inside each view rather than across views.
			for name, v := range map[string]views.View{"image": imageView, "snapshot": snapView} {
				if v.RequestedAt == 0 || v.CreatedAt == 0 || v.UpdatedAt == 0 {
					t.Errorf("%s view has a zero timestamp: %+v", name, v)
				}
				if v.RequestedAt != v.CreatedAt || v.CreatedAt != v.UpdatedAt {
					t.Errorf("%s view timestamps differ: requested=%d created=%d updated=%d",
						name, v.RequestedAt, v.CreatedAt, v.UpdatedAt)
				}
				if v.Timeout != tc.wantTimeout {
					t.Errorf("%s view Timeout = %d, want %d", name, v.Timeout, tc.wantTimeout)
				}
			}

			want := views.View{
				Region:    handlers.DefaultRegion,
				Timeout:   tc.wantTimeout,
				Cwd:       handlers.DefaultCwd,
				TeamID:    teamID,
				ProjectID: projectID,
				Env:       map[string]string{"A": "1"},
			}
			norm := func(v views.View) views.View {
				v.SandboxID = ""
				v.RequestedAt, v.CreatedAt, v.UpdatedAt = 0, 0, 0
				v.SourceSnapshotID = ""
				v.Seq = 0
				return v
			}
			if got := norm(imageView); !reflect.DeepEqual(got, want) {
				t.Errorf("image create view = %+v, want %+v", got, want)
			}
			if got := norm(snapView); !reflect.DeepEqual(got, want) {
				t.Errorf("snapshot create view = %+v, want %+v", got, want)
			}
		})
	}
}
