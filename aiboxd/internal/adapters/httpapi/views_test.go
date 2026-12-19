package httpapi

import (
	"sync"
	"testing"

	"aiboxd/internal/domain"
)

// TestViewStoreIsAdapterLocal: the store holds the wire-only session fields the
// domain deliberately does not carry (decision #1972), and it is safe for
// concurrent use because one HTTP server serves many requests.
func TestViewStoreIsAdapterLocal(t *testing.T) {
	v := newViewStore()

	const created = 1700000000000
	v.put("sb-1", view{
		Region: "iad1", Timeout: 60000, Cwd: "/vercel/sandbox",
		RequestedAt: created, CreatedAt: created, UpdatedAt: created,
		TeamID: "t", ProjectID: "prj_x", Env: map[string]string{"FOO": "bar"},
	})

	got, ok := v.get("sb-1")
	if !ok {
		t.Fatal("view for sb-1 is missing after put")
	}
	if got.Region != "iad1" || got.Timeout != 60000 || got.Cwd != "/vercel/sandbox" {
		t.Errorf("view = %+v, want the values put", got)
	}
	if got.Env["FOO"] != "bar" {
		t.Errorf("env = %v, want FOO=bar recorded", got.Env)
	}
	if _, ok := v.get("sb-2"); ok {
		t.Error("sb-2 has a view; get must not invent one")
	}

	// put must not alias the caller's map: the request body's map is still
	// owned by the caller, so a later mutation must not change what is stored.
	put := view{CreatedAt: created, Env: map[string]string{"A": "1"}}
	v.put("sb-2", put)
	put.Env["A"] = "mutated"
	if got, _ := v.get("sb-2"); got.Env["A"] != "1" {
		t.Errorf("stored env = %q after the caller mutated its map; the store must copy", got.Env["A"])
	}

	// get must not hand out the stored map either.
	got, _ = v.get("sb-1")
	got.Env["FOO"] = "changed"
	if again, _ := v.get("sb-1"); again.Env["FOO"] != "bar" {
		t.Error("a get result aliases the stored env map; a caller could mutate the store")
	}

	// Concurrency: the race detector must see no unsynchronised access.
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := "c" + string(rune('a'+i%26))
			v.put(id, view{CreatedAt: created})
			_, _ = v.get(id)
		}()
	}
	wg.Wait()
}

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
		if got := domain.SessionID(tc.id, tc.epoch); got != tc.want {
			t.Errorf("SessionID(%q, %d) = %q, want %q", tc.id, tc.epoch, got, tc.want)
		}
		gotID, gotEpoch, ok := domain.ParseSessionID(tc.want)
		if !ok || gotID != tc.id || gotEpoch != tc.epoch {
			t.Errorf("ParseSessionID(%q) = (%q, %d, %v), want (%q, %d, true)",
				tc.want, gotID, gotEpoch, ok, tc.id, tc.epoch)
		}
	}
	// A name that is not a session id names no sandbox: it is refused rather
	// than read as one, which is what makes the strict parse the only way an
	// id reaches the repo.
	for _, bad := range []string{"golden-sandbox", "sess_", "sess_x_1", "sess__2", "sess_x_02"} {
		if _, _, ok := domain.ParseSessionID(bad); ok {
			t.Errorf("ParseSessionID(%q) accepted a value SessionID never emits", bad)
		}
	}
}

// mustSandbox builds a fresh aggregate for a DTO test.
func mustSandbox(t *testing.T, id string) *domain.Sandbox {
	t.Helper()
	ref, err := domain.ParseImageRef("vercel/sandbox/universal:latest")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	sb, err := domain.NewSandbox(id, ref, 256, 1)
	if err != nil {
		t.Fatalf("NewSandbox(%q): %v", id, err)
	}
	return sb
}

// TestViewStoreIsNotTheDomain: the store is adapter-local. The domain has no
// region, timeout, cwd or team field, and this test states the reason the
// store exists at all rather than asserting it is large.
func TestViewStoreIsNotTheDomain(t *testing.T) {
	// DTOs render the id from the AGGREGATE, not from a helper that could
	// drift from the epoch: sandboxDTO and sessionDTO both call
	// sb.CurrentSessionID(), which is the one place the id is derived.
	if got, want := sessionDTO(mustSandbox(t, "x"), view{}).ID, "sess_x"; got != want {
		t.Errorf("sessionDTO(...).ID = %q, want %q", got, want)
	}
}
