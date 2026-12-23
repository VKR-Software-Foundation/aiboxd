package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
)

// TestSessionListRouteNotShadowedByNameRoute walks the table the way the
// dispatcher does: GET /v2/sandboxes/sessions is three segments, the same as
// GET /v2/sandboxes/{name}, so it must be registered ABOVE the name route or a
// literal list request resolves to the name route and 404s.
func TestSessionListRouteNotShadowedByNameRoute(t *testing.T) {
	h := newHarness(t)
	p, rt, err := h.srv.Lookup(httptest.NewRequest(http.MethodGet, "/v2/sandboxes/sessions", nil))
	if err != nil {
		t.Fatalf("GET /v2/sandboxes/sessions: lookup: %v", err)
	}
	if rt.Pattern != "/v2/sandboxes/sessions" || rt.Method != http.MethodGet {
		t.Fatalf("GET /v2/sandboxes/sessions resolved to %s %s, want GET /v2/sandboxes/sessions",
			rt.Method, rt.Pattern)
	}
	if len(p) != 0 {
		t.Errorf("GET /v2/sandboxes/sessions params = %v, want none", p)
	}
	// There is no POST list route: a POST of the literal path must not resolve
	// to the name route or to anything else.
	if _, rt, err := h.srv.Lookup(httptest.NewRequest(http.MethodPost, "/v2/sandboxes/sessions", nil)); err == nil {
		t.Errorf("POST /v2/sandboxes/sessions resolved to %s %s; there is no such route", rt.Method, rt.Pattern)
	}
}

// TestListSessionsEmptyIs200WithEmptyArray pins the empty answer: sessions is
// the JSON array [] (null fails the SDK's zod validator), and pagination carries
// both required keys with count 0 and next null.
func TestListSessionsEmptyIs200WithEmptyArray(t *testing.T) {
	h := newHarness(t)
	rec := h.get(t, "/v2/sandboxes/sessions?project=prj_x")
	wantStatus(t, rec, http.StatusOK)

	var body struct {
		Sessions   json.RawMessage            `json:"sessions"`
		Pagination map[string]json.RawMessage `json:"pagination"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s is not JSON: %v", rec.Body.String(), err)
	}
	if got := string(body.Sessions); got != "[]" {
		t.Errorf("sessions = %s, want [] (a null array fails the SDK validator)", got)
	}
	if got := string(body.Pagination["count"]); got != "0" {
		t.Errorf("pagination.count = %s, want 0", got)
	}
	next, ok := body.Pagination["next"]
	if !ok {
		t.Fatal("pagination.next is absent; the key is required by the SDK validator")
	}
	if got := string(next); got != "null" {
		t.Errorf("pagination.next = %s, want null", got)
	}
}

// TestListSessionsPaginationNextIsPresentAndNull pins the pagination contract:
// next is emitted as the literal null, never omitted, and this backend returns
// the whole matching catalogue in one page even when limit is supplied.
func TestListSessionsPaginationNextIsPresentAndNull(t *testing.T) {
	h := newHarness(t)
	h.create(t, "one")
	h.create(t, "two")

	rec := h.get(t, "/v2/sandboxes/sessions?limit=1")
	wantStatus(t, rec, http.StatusOK)

	var body struct {
		Sessions   []daemon.SessionDTO        `json:"sessions"`
		Pagination map[string]json.RawMessage `json:"pagination"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v; body %s", err, rec.Body.String())
	}
	if len(body.Sessions) != 2 {
		t.Errorf("sessions = %d, want 2 (one complete page, limit not paged)", len(body.Sessions))
	}
	if got := string(body.Pagination["count"]); got != "2" {
		t.Errorf("pagination.count = %s, want 2", got)
	}
	next, ok := body.Pagination["next"]
	if !ok {
		t.Fatal("pagination.next is absent; the SDK requires the key to exist")
	}
	if got := string(next); got != "null" {
		t.Errorf("pagination.next = %s, want null", got)
	}
}

// TestListSessionsReturnsHistoryAfterResume pins the catalogue: after a stop
// and a resume, the list carries BOTH the ended session (from history) and the
// current one (rendered live), and sortOrder orders them deterministically.
func TestListSessionsReturnsHistoryAfterResume(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "hist")
	firstID := created.Session.ID
	h.stopSession(t, firstID)

	res := h.get(t, "/v2/sandboxes/hist?resume=true")
	wantStatus(t, res, http.StatusOK)
	var resumed daemon.SandboxAndSessionResponse
	if err := json.Unmarshal(res.Body.Bytes(), &resumed); err != nil {
		t.Fatalf("unmarshal resume: %v", err)
	}
	secondID := resumed.Session.ID
	if want := sandbox.SessionID("hist", 2); secondID != want {
		t.Fatalf("resumed session id = %q, want %q", secondID, want)
	}

	rec := h.get(t, "/v2/sandboxes/sessions?name=hist")
	wantStatus(t, rec, http.StatusOK)
	var body daemon.SessionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal sessions: %v; body %s", err, rec.Body.String())
	}
	if len(body.Sessions) != 2 {
		t.Fatalf("sessions = %+v, want the ended epoch and the current one", body.Sessions)
	}
	if body.Pagination.Count != 2 || body.Pagination.Next != nil {
		t.Errorf("pagination = %+v, want count 2 and next null", body.Pagination)
	}
	byID := map[string]daemon.SessionDTO{}
	for _, s := range body.Sessions {
		byID[s.ID] = s
	}
	ended, ok := byID[firstID]
	if !ok {
		t.Fatalf("history lacks the ended session %q: %+v", firstID, body.Sessions)
	}
	if ended.Status != wireStopped {
		t.Errorf("ended session status = %q, want %q", ended.Status, wireStopped)
	}
	if ended.Memory != created.Session.Memory || ended.VCPUs != created.Session.VCPUs ||
		ended.Region != created.Session.Region || ended.Timeout != created.Session.Timeout ||
		ended.Cwd != created.Session.Cwd || ended.RequestedAt != created.Session.RequestedAt ||
		ended.CreatedAt != created.Session.CreatedAt {
		t.Errorf("ended session %+v does not carry the created session's wire fields %+v", ended, created.Session)
	}
	current, ok := byID[secondID]
	if !ok {
		t.Fatalf("list lacks the current session %q: %+v", secondID, body.Sessions)
	}
	if current.Status != wireRunning {
		t.Errorf("current session status = %q, want %q", current.Status, wireRunning)
	}

	// sortOrder is honoured on createdAt with the session id as the tie-break,
	// so two sessions created in the same millisecond still have a stable order.
	rec = h.get(t, "/v2/sandboxes/sessions?name=hist&sortOrder=asc")
	wantStatus(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal asc: %v", err)
	}
	if body.Sessions[0].ID != firstID {
		t.Errorf("asc order first id = %q, want the ended session %q", body.Sessions[0].ID, firstID)
	}
	rec = h.get(t, "/v2/sandboxes/sessions?name=hist&sortOrder=desc")
	wantStatus(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal desc: %v", err)
	}
	if body.Sessions[0].ID != secondID {
		t.Errorf("desc order first id = %q, want the current session %q", body.Sessions[0].ID, secondID)
	}
}

// TestListSessionsFiltersByNameAndProject pins the two query filters: name
// matches the sandbox name, project matches the recorded project, and both
// apply to history records and live sessions alike.
func TestListSessionsFiltersByNameAndProject(t *testing.T) {
	h := newHarness(t)
	alpha := h.createIn(t, "alpha", "prj_a")
	h.stopSession(t, alpha.Session.ID)
	if rec := h.get(t, "/v2/sandboxes/alpha?resume=true"); rec.Code != http.StatusOK {
		t.Fatalf("resume alpha: status = %d; body %s", rec.Code, rec.Body.String())
	}
	beta := h.createIn(t, "beta", "prj_b")

	decode := func(target string) daemon.SessionsResponse {
		t.Helper()
		rec := h.get(t, target)
		wantStatus(t, rec, http.StatusOK)
		var body daemon.SessionsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: unmarshal: %v; body %s", target, err, rec.Body.String())
		}
		return body
	}

	byName := decode("/v2/sandboxes/sessions?name=alpha")
	if len(byName.Sessions) != 2 {
		t.Fatalf("name=alpha returned %d sessions, want 2: %+v", len(byName.Sessions), byName.Sessions)
	}
	for _, s := range byName.Sessions {
		sandboxID, _, ok := sandbox.ParseSessionID(s.ID)
		if !ok || sandboxID != "alpha" {
			t.Errorf("name=alpha returned session %q (sandbox %q), want alpha's", s.ID, sandboxID)
		}
	}

	byProject := decode("/v2/sandboxes/sessions?project=prj_b")
	if len(byProject.Sessions) != 1 || byProject.Sessions[0].ID != beta.Session.ID {
		t.Fatalf("project=prj_b returned %+v, want only %q", byProject.Sessions, beta.Session.ID)
	}

	none := decode("/v2/sandboxes/sessions?name=alpha&project=prj_b")
	if len(none.Sessions) != 0 {
		t.Fatalf("name=alpha&project=prj_b returned %+v, want none", none.Sessions)
	}
}

// TestListSessionsDedupesBySessionID pins the merge rule: a session id appears
// once even when the catalogue already holds its record and the sandbox repo
// still names that epoch as current (the crash where sandboxes.json lagged the
// history append). The recorded history is the authoritative source for that
// id, so the stale live entry is dropped and the history fields are kept.
func TestListSessionsDedupesBySessionID(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "dup")
	id := created.Session.ID

	rec := session.Record{
		ID:          id,
		SandboxID:   "dup",
		ProjectID:   "prj_x",
		Memory:      created.Session.Memory,
		VCPUs:       created.Session.VCPUs,
		Region:      created.Session.Region,
		Timeout:     created.Session.Timeout,
		Cwd:         created.Session.Cwd,
		Status:      session.StatusStopped,
		RequestedAt: 1000,
		CreatedAt:   1000,
		UpdatedAt:   2000,
	}
	if err := h.sessions.Append(rec); err != nil {
		t.Fatalf("Append: %v", err)
	}

	got := h.get(t, "/v2/sandboxes/sessions?name=dup")
	wantStatus(t, got, http.StatusOK)
	var body daemon.SessionsResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v; body %s", err, got.Body.String())
	}
	if len(body.Sessions) != 1 {
		t.Fatalf("sessions = %+v, want %q once", body.Sessions, id)
	}
	s := body.Sessions[0]
	if s.ID != id {
		t.Errorf("id = %q, want %q", s.ID, id)
	}
	if s.Status != wireStopped || s.CreatedAt != 1000 || s.RequestedAt != 1000 || s.UpdatedAt != 2000 {
		t.Errorf("kept session %+v, want the recorded history (stopped, 1000/1000/2000)", s)
	}
}

// TestListSessionsSortsByCreatedAtThenID pins both halves of the list
// comparator: createdAt orders sessions with distinct timestamps, and the
// session id breaks a createdAt tie. The records carry fixed timestamps so
// neither branch depends on whether two creates land in the same wall-clock
// millisecond.
func TestListSessionsSortsByCreatedAtThenID(t *testing.T) {
	seed := func(t *testing.T, h *harness, rec session.Record) {
		t.Helper()
		rec.Status = session.StatusStopped
		if err := h.sessions.Append(rec); err != nil {
			t.Fatalf("Append %q: %v", rec.ID, err)
		}
	}
	listIDs := func(t *testing.T, h *harness, target string) []string {
		t.Helper()
		rec := h.get(t, target)
		wantStatus(t, rec, http.StatusOK)
		var body daemon.SessionsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: unmarshal: %v; body %s", target, err, rec.Body.String())
		}
		ids := make([]string, 0, len(body.Sessions))
		for _, s := range body.Sessions {
			ids = append(ids, s.ID)
		}
		return ids
	}

	t.Run("distinct createdAt orders by timestamp", func(t *testing.T) {
		h := newHarness(t)
		// The ids are deliberately in the opposite order to createdAt, so an
		// id-ordered result cannot pass for a createdAt-ordered one.
		seed(t, h, session.Record{ID: "sess_zeta_1", SandboxID: "zeta", CreatedAt: 1000})
		seed(t, h, session.Record{ID: "sess_alpha_1", SandboxID: "alpha", CreatedAt: 2000})

		if got, want := listIDs(t, h, "/v2/sandboxes/sessions?sortOrder=asc"), []string{"sess_zeta_1", "sess_alpha_1"}; !slices.Equal(got, want) {
			t.Errorf("asc ids = %v, want %v", got, want)
		}
		if got, want := listIDs(t, h, "/v2/sandboxes/sessions?sortOrder=desc"), []string{"sess_alpha_1", "sess_zeta_1"}; !slices.Equal(got, want) {
			t.Errorf("desc ids = %v, want %v", got, want)
		}
	})

	t.Run("equal createdAt breaks tie by id", func(t *testing.T) {
		h := newHarness(t)
		seed(t, h, session.Record{ID: "sess_beta_1", SandboxID: "beta", CreatedAt: 3000})
		seed(t, h, session.Record{ID: "sess_alpha_1", SandboxID: "alpha", CreatedAt: 3000})

		if got, want := listIDs(t, h, "/v2/sandboxes/sessions?sortOrder=asc"), []string{"sess_alpha_1", "sess_beta_1"}; !slices.Equal(got, want) {
			t.Errorf("asc ids = %v, want %v", got, want)
		}
		if got, want := listIDs(t, h, "/v2/sandboxes/sessions?sortOrder=desc"), []string{"sess_beta_1", "sess_alpha_1"}; !slices.Equal(got, want) {
			t.Errorf("desc ids = %v, want %v", got, want)
		}
	})
}
