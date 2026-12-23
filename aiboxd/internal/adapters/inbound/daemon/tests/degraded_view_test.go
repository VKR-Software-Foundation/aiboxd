package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/views"

	"reflect"
	"testing"
)

// DegradedView is the view a handler renders when the view store holds no record
// for the sandbox. It is an EXTRACTION of a literal four handlers each spelled
// out, so what has to be pinned is equivalence to that literal — not a new
// behaviour. A behavioural test would pass before and after the change and prove
// nothing about the extraction.
//
// # The literal it replaces
//
//	views.View{Region: shared.DefaultRegion, Timeout: shared.DefaultTimeoutMS,
//		Cwd: shared.DefaultCwd, RequestedAt: now, CreatedAt: now, UpdatedAt: now}
//
// # Why the field set matters more than it looks
//
// Everything NOT in that literal must stay zero. In particular ProjectID: the
// list route filters on it, and a degraded view that invented a project would
// make an unknown sandbox answer a `project` filter it has no right to match.
// Env nil must stay nil for the same reason — it is recorded create-time input.
//
// MUTATION per row: drop any one field from the helper and the corresponding
// assertion below fails; add ProjectID and the "everything else stays zero"
// check fails.
func TestDegradedViewIsTheLiteralItReplaced(t *testing.T) {
	const now = int64(1_766_000_000_123)

	cases := []struct {
		name  string
		now   int64
		check func(t *testing.T, v views.View)
	}{
		{
			name: "the defaults a create that omitted them is given",
			now:  now,
			check: func(t *testing.T, v views.View) {
				t.Helper()
				if v.Region != shared.DefaultRegion {
					t.Errorf("Region = %q, want %q", v.Region, shared.DefaultRegion)
				}
				if v.Timeout != shared.DefaultTimeoutMS {
					t.Errorf("Timeout = %d, want %d", v.Timeout, shared.DefaultTimeoutMS)
				}
				if v.Cwd != shared.DefaultCwd {
					t.Errorf("Cwd = %q, want %q", v.Cwd, shared.DefaultCwd)
				}
			},
		},
		{
			name: "the three timestamps are the observation instant, and agree",
			now:  now,
			check: func(t *testing.T, v views.View) {
				t.Helper()
				if v.RequestedAt != now {
					t.Errorf("RequestedAt = %d, want %d", v.RequestedAt, now)
				}
				if v.CreatedAt != now {
					t.Errorf("CreatedAt = %d, want %d", v.CreatedAt, now)
				}
				if v.UpdatedAt != now {
					t.Errorf("UpdatedAt = %d, want %d", v.UpdatedAt, now)
				}
			},
		},
		{
			name: "nothing else is invented",
			now:  now,
			check: func(t *testing.T, v views.View) {
				t.Helper()
				if v.ProjectID != "" {
					t.Errorf("ProjectID = %q, want empty: the list filters on it, and a lost view "+
						"does not name a project", v.ProjectID)
				}
				if v.TeamID != "" {
					t.Errorf("TeamID = %q, want empty", v.TeamID)
				}
				if v.Env != nil {
					t.Errorf("Env = %v, want nil: it is recorded create-time input, not a default", v.Env)
				}
				if v.SourceSnapshotID != "" {
					t.Errorf("SourceSnapshotID = %q, want empty", v.SourceSnapshotID)
				}
				if v.SandboxID != "" {
					t.Errorf("SandboxID = %q, want empty: the store assigns the key on Put", v.SandboxID)
				}
				if v.Seq != 0 {
					t.Errorf("Seq = %d, want 0: the store assigns the sequence on Put", v.Seq)
				}
			},
		},
		{
			name: "a zero timestamp is carried through, not replaced by a clock read",
			now:  0,
			check: func(t *testing.T, v views.View) {
				t.Helper()
				if v.RequestedAt != 0 || v.CreatedAt != 0 || v.UpdatedAt != 0 {
					t.Errorf("timestamps = %d/%d/%d, want the caller's 0: the helper is pure",
						v.RequestedAt, v.CreatedAt, v.UpdatedAt)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shared.DegradedView(tc.now)
			want := views.View{
				Region:      shared.DefaultRegion,
				Timeout:     shared.DefaultTimeoutMS,
				Cwd:         shared.DefaultCwd,
				RequestedAt: tc.now,
				CreatedAt:   tc.now,
				UpdatedAt:   tc.now,
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("DegradedView(%d) = %+v, want %+v", tc.now, got, want)
			}
			tc.check(t, got)
		})
	}
}
