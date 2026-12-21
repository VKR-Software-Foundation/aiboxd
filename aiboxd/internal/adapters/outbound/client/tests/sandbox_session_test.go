package tests

import (
	"aiboxd/internal/adapters/outbound/client"
	"context"
	"io"
	"net/http"
	"testing"
)

// This file pins the ONE wire fact a sandbox read's snapshot fields depend on:
// daemon.SandboxAndSessionResponse (internal/adapters/inbound/daemon/dto/dto.go:48-53) answers
//
//	{"sandbox": {...}, "session": {...}, "routes": []}
//
// — the session is a SIBLING of the sandbox, not nested inside it. A client that
// decoded `sandbox.session` would read nothing from the real daemon while every
// body it invented itself looked fine, which is precisely the defect this file
// exists to make impossible to reintroduce: client.Sandbox.Session is filled by the
// CLIENT from the sibling, so a body that nests the session (the old, wrong
// shape) must NOT populate it.

// siblingSandboxJSON is the sandbox half a snapshot stop leaves behind.
const siblingSandboxJSON = `{"name":"sb-7","persistent":false,` +
	`"createdAt":1700000000000,"updatedAt":1700000000002,` +
	`"currentSessionId":"sess_sb-7","currentSnapshotId":"snap_7","status":"stopped"}`

// siblingSessionJSON is the current session after a snapshot stop: the four
// optional fields are all present.
const siblingSessionJSON = `{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1",` +
	`"timeout":60000,"status":"stopped","requestedAt":1700000000000,` +
	`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000002,` +
	`"stopReason":"snapshot","stoppedAt":1700000000002,` +
	`"snapshottedAt":1700000000003,"sourceSnapshotId":"snap_prev"}`

// siblingGetBody is GET /v2/sandboxes/sb-7 with a snapshotted current session.
const siblingGetBody = `{"sandbox":` + siblingSandboxJSON + `,` +
	`"session":` + siblingSessionJSON + `,"routes":[]}`

// siblingCreateBody is POST /v3/sandboxes for a create-from-snapshot: the new
// sandbox is running and its session reports the snapshot it booted from.
const siblingCreateBody = `{"sandbox":{"name":"sb-9","persistent":false,` +
	`"createdAt":1700000000000,"updatedAt":1700000000001,` +
	`"currentSessionId":"sess_sb-9","currentSnapshotId":"snap_7","status":"running"},` +
	`"session":{"id":"sess_sb-9","memory":256,"vcpus":1,"region":"iad1","timeout":60000,` +
	`"status":"running","requestedAt":1700000000000,"createdAt":1700000000000,` +
	`"cwd":"/vercel/sandbox","updatedAt":1700000000001,"sourceSnapshotId":"snap_7"},` +
	`"routes":[]}`

// siblingResumeBody is GET /v2/sandboxes/sb-7?resume=true: the NEW epoch, whose
// session is the only place the epoch's identity lives.
const siblingResumeBody = `{"sandbox":{"name":"sb-7","persistent":false,` +
	`"createdAt":1700000000000,"updatedAt":1700000000050,` +
	`"currentSessionId":"sess_sb-7_2","currentSnapshotId":"snap_7","status":"running"},` +
	`"session":{"id":"sess_sb-7_2","memory":256,"vcpus":1,"region":"iad1","timeout":60000,` +
	`"status":"running","requestedAt":1700000000000,"createdAt":1700000000000,` +
	`"cwd":"/vercel/sandbox","updatedAt":1700000000050,` +
	`"stopReason":"","stoppedAt":null,"sourceSnapshotId":"snap_7"},` +
	`"routes":[],"resumed":true}`

// assertSnapshottedSession checks the four fields decoded as the fixture wrote
// them: strings compare, and the timestamps are compared as VALUES through the
// pointers so a dropped field and a zero value are told apart.
func assertSnapshottedSession(t *testing.T, s client.SandboxSession) {
	t.Helper()
	if s.StopReason != "snapshot" {
		t.Errorf("StopReason = %q, want snapshot: the sibling session was not merged", s.StopReason)
	}
	if s.StoppedAt == nil {
		t.Errorf("StoppedAt is nil; the sibling session's stoppedAt was dropped")
	} else if *s.StoppedAt != 1700000000002 {
		t.Errorf("StoppedAt = %d, want 1700000000002", *s.StoppedAt)
	}
	if s.SnapshottedAt == nil {
		t.Errorf("SnapshottedAt is nil; the sibling session's snapshottedAt was dropped")
	} else if *s.SnapshottedAt != 1700000000003 {
		t.Errorf("SnapshottedAt = %d, want 1700000000003", *s.SnapshottedAt)
	}
	if s.SourceSnapshotID != "snap_prev" {
		t.Errorf("SourceSnapshotID = %q, want snap_prev", s.SourceSnapshotID)
	}
}

// TestGetMergesTheSiblingSession: GET answers the sandbox and the session side
// by side, and client.Get returns ONE value, so the client must copy the session's
// four optional fields across. Without the copy the daemon's report is decoded
// and then thrown away.
//
// MUTATION: return out.Sandbox without attachSession → red on every field.
func TestGetMergesTheSiblingSession(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, siblingGetBody)
	})

	sb, err := c.Get(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	assertSnapshottedSession(t, sb.Session)
	if sb.CurrentSnapshotID != "snap_7" || sb.Status != "stopped" {
		t.Errorf("the sandbox half decoded as %+v, want the stopped sandbox", sb)
	}
}

// TestGetWithoutSnapshotFieldsLeavesThemAbsent: a running session's body omits
// the four keys, and the merged value must stay the zero one — not inherit a
// stale value and not invent a timestamp.
func TestGetWithoutSnapshotFieldsLeavesThemAbsent(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"sandbox":`+siblingSandboxJSON+`,`+
			`"session":{"id":"sess_sb-7","status":"running"},"routes":[]}`)
	})

	sb, err := c.Get(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if sb.Session.StopReason != "" || sb.Session.StoppedAt != nil ||
		sb.Session.SnapshottedAt != nil || sb.Session.SourceSnapshotID != "" {
		t.Errorf("a session that reported no snapshot fields decoded as %+v",
			sb.Session)
	}
}

// TestCreateMergesTheSiblingSession: POST /v3/sandboxes answers the same pair,
// and a create-from-snapshot reports sourceSnapshotId on the session — the one
// place a caller learns which snapshot the new sandbox booted from.
//
// MUTATION: return out.Sandbox without attachSession → red on SourceSnapshotID.
func TestCreateMergesTheSiblingSession(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, siblingCreateBody)
	})

	sb, err := c.Create(context.Background(), client.CreateRequest{
		ProjectID: "prj_1",
		Source:    &client.CreateSource{Type: "snapshot", SnapshotID: "snap_7"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if sb.Name != "sb-9" || sb.CurrentSnapshotID != "snap_7" {
		t.Errorf("the sandbox half decoded as %+v", sb)
	}
	if sb.Session.SourceSnapshotID != "snap_7" {
		t.Errorf("SourceSnapshotID = %q, want snap_7: the sibling session was not merged",
			sb.Session.SourceSnapshotID)
	}
}

// TestResumeMergesTheSiblingSession: the resumed body's session is the new
// epoch, and it is where a resume reports where the sandbox booted FROM.
//
// MUTATION: return out.Sandbox without attachSession → red on SourceSnapshotID.
func TestResumeMergesTheSiblingSession(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, siblingResumeBody)
	})

	sb, resumed, err := c.Resume(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if !resumed {
		t.Fatalf("Resume reported not resumed; the body says resumed:true")
	}
	if sb.CurrentSessionID != "sess_sb-7_2" {
		t.Errorf("CurrentSessionID = %q, want the new epoch", sb.CurrentSessionID)
	}
	if sb.Session.SourceSnapshotID != "snap_7" {
		t.Errorf("SourceSnapshotID = %q, want snap_7: the sibling session was not merged",
			sb.Session.SourceSnapshotID)
	}
	// A resumed RUNNING session reports no stop, and the wire says so with
	// stoppedAt:null — the pointer must stay nil rather than point at 0.
	if sb.Session.StoppedAt != nil {
		t.Errorf("StoppedAt = %d, want nil for a running session", *sb.Session.StoppedAt)
	}
}

// TestANestedSessionDoesNotPopulateTheSandboxSession is the regression guard on
// the WRONG shape. The daemon never nests the session inside `sandbox`, so a
// body that does must leave client.Sandbox.Session zero: filling it would mean the
// client is reading a key the daemon does not send, and its own fixtures would
// keep passing while the real `get` printed nothing.
//
// MUTATION: tag client.Sandbox.Session `json:"session"` again → red, because the nested
// object then decodes and this assertion fails.
func TestANestedSessionDoesNotPopulateTheSandboxSession(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"sandbox":{"name":"sb-7","persistent":false,`+
			`"createdAt":1,"updatedAt":2,"currentSessionId":"sess_sb-7",`+
			`"status":"stopped","session":`+siblingSessionJSON+`},"routes":[]}`)
	})

	sb, err := c.Get(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if sb.Session.StopReason != "" || sb.Session.StoppedAt != nil ||
		sb.Session.SnapshottedAt != nil || sb.Session.SourceSnapshotID != "" {
		t.Errorf("a session NESTED inside sandbox populated client.Sandbox.Session (%+v); "+
			"the daemon sends it as a SIBLING, so this can only be a decode of a "+
			"key that does not exist on the wire", sb.Session)
	}
}

// TestListCarriesNoSession: the list DTO has no session sibling (dto.go:246-250), so
// every listed sandbox's client.Session is the zero value. The type makes that the
// honest answer rather than an error.
func TestListCarriesNoSession(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, listBody)
	})

	sbs, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, sb := range sbs {
		if sb.Session.StopReason != "" || sb.Session.StoppedAt != nil ||
			sb.Session.SnapshottedAt != nil || sb.Session.SourceSnapshotID != "" {
			t.Errorf("List decoded a session for %s: %+v", sb.Name, sb.Session)
		}
	}
}
