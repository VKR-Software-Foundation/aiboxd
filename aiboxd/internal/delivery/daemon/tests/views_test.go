package tests

import (
	"aiboxd/internal/contexts/sandbox"

	"testing"

	"aiboxd/internal/shared/image"
)

// TestSessionIDCarriesTheEpoch: the wire session id is a prefix, the sandbox id
// and — after a resume — the boot generation, and ParseSessionID inverts it
// STRICTLY. The old derivation (`sess_` + id) was sound only while StateStopped
// was terminal; resume makes Stopped → Booting legal, so one name now serves
// several epochs and the id has to name WHICH.
//
// MUTATION: strip the epoch (derive the id from the sandbox alone) → the
// round-trip here still passes but TestStaleSessionIDIs410OnEverySessionRoute
// goes red, because a client holding the previous boot's id then addresses the
// current one.
func TestSessionIDCarriesTheEpoch(t *testing.T) {
	for _, tc := range []struct {
		id    string
		epoch int
		want  string
	}{
		{"abc", 1, "sess_abc"},
		{"golden-sandbox", 1, "sess_golden-sandbox"},
		{"abc", 2, "sess_abc_2"},
		{"abc", 10, "sess_abc_10"},
	} {
		if got := sandbox.SessionID(tc.id, tc.epoch); got != tc.want {
			t.Errorf("SessionID(%q, %d) = %q, want %q", tc.id, tc.epoch, got, tc.want)
		}
		gotID, gotEpoch, ok := sandbox.ParseSessionID(tc.want)
		if !ok || gotID != tc.id || gotEpoch != tc.epoch {
			t.Errorf("ParseSessionID(%q) = (%q, %d, %v), want (%q, %d, true)",
				tc.want, gotID, gotEpoch, ok, tc.id, tc.epoch)
		}
	}
	// A name that is not a session id names no sandbox: it is refused rather
	// than read as one, which is what makes the strict parse the only way an
	// id reaches the repo.
	for _, bad := range []string{"golden-sandbox", "sess_", "sess_x_1", "sess__2", "sess_x_02"} {
		if _, _, ok := sandbox.ParseSessionID(bad); ok {
			t.Errorf("ParseSessionID(%q) accepted a value SessionID never emits", bad)
		}
	}
}

// mustSandbox builds a fresh aggregate for a DTO test.
func mustSandbox(t *testing.T, id string) *sandbox.Sandbox {
	t.Helper()
	ref, err := image.ParseImageRef("vercel/sandbox/universal:latest")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	sb, err := sandbox.NewSandbox(id, ref, 256, 1)
	if err != nil {
		t.Fatalf("NewSandbox(%q): %v", id, err)
	}
	return sb
}
