package daemon

import (
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/image"
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fsWrite posts a tar.gz to the session's fs/write route.
func (h *harness) fsWrite(t *testing.T, sessionID, cwd string, entries []tarEntry) *httptest.ResponseRecorder {
	t.Helper()
	body := buildTarGz(t, entries)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(body))
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Content-Type", "application/gzip")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

// tarEntry is the minimal tar fixture this file needs. The external test
// package has an equivalent (fs_write_unwired_test.go:70), but it is in
// package tests and not visible here, and this test is internal on
// purpose: it reads h.srv.deps.Fs to prove the unset state before asserting 501.
type tarEntry struct {
	name string
	typ  byte
	mode int64
	data []byte
}

// buildTarGz produces a gzipped tar of the entries.
func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     e.name,
			Mode:     e.mode,
			Typeflag: e.typ,
			Size:     int64(len(e.data)),
		}); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatalf("tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func (h *harness) fsWriteRaw(t *testing.T, sessionID, cwd string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(body))
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Content-Type", "application/gzip")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

// fsWriteTrigger is a minimal VALID gzipped tar, so an fs/write request reaches
// sessionLookup rather than answering 400 on the archive first.
func fsWriteTrigger(t *testing.T) []byte {
	t.Helper()
	return buildTarGz(t, []tarEntry{{name: "f.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")}})
}

// fsRead issues POST .../fs/read with the body the SDK sends.
func (h *harness) fsRead(t *testing.T, sessionID, path, cwd string) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/fs/read", fsPathBody(t, path, cwd))
}

// fsMkdir issues POST .../fs/mkdir with the body the SDK sends.
func (h *harness) fsMkdir(t *testing.T, sessionID, path, cwd string) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/fs/mkdir", fsPathBody(t, path, cwd))
}

// fsPathBody marshals {path, cwd}. An empty cwd is OMITTED: JSON.stringify
// drops an undefined property (api-client.js:343-344, :415-416), so a request
// carrying `"cwd":""` is not one the SDK can produce and must not be the
// fixture a test relies on.
func fsPathBody(t *testing.T, path, cwd string) []byte {
	t.Helper()
	body := map[string]string{"path": path}
	if cwd != "" {
		body["cwd"] = cwd
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal fs body: %v", err)
	}
	return b
}

// agentExecs counts the commands the fake agent has run, which is how "no guest
// call was issued" is observed on the harness's own agent.
func (h *harness) agentExecs() int {
	return len(h.agent.Execs())
}

// snapshotSession POSTs the snapshot route for sessionID, optionally with a
// body.
func (h *harness) snapshotSession(t *testing.T, sessionID string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/snapshot", body)
}

// reqBody is a create body. ports is always sent, as the driver does
// (capture.jsonl:1), so every create incidentally proves it is accepted.
type reqBody struct {
	ProjectID  string            `json:"projectId"`
	Image      string            `json:"image"`
	Name       string            `json:"name,omitempty"`
	Ports      []int             `json:"ports"`
	Timeout    int64             `json:"timeout,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Persistent *bool             `json:"persistent,omitempty"`
}

func (c reqBody) raw(t *testing.T) []byte {
	if t != nil {
		t.Helper()
	}
	raw, err := json.Marshal(c)
	if err != nil {
		if t != nil {
			t.Fatalf("marshal create request: %v", err)
		}
		panic(err)
	}
	return raw
}

// TestCommandEmitsExitCodeUnchanged: the wire exit code is ports.ExecResult's,
// unmasked.
//
// A >>8 here would turn 1 into 0 and 137 into 0 — every failure into success.

func createBody(name string) []byte {
	return reqBody{
		ProjectID: "prj_x",
		Image:     "vercel/sandbox/universal:latest",
		Name:      name,
		Ports:     []int{3000},
		Timeout:   60000,
		Env:       map[string]string{"FOO": "bar"},
	}.raw(nil)
}

func ptr[T any](v T) *T { return &v }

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

// newSandbox builds an aggregate in Pending with no side effects.
func newSandbox(t *testing.T, name string) *sandbox.Sandbox {
	t.Helper()
	ref, err := image.ParseImageRef("vercel/sandbox/universal:latest")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	sb, err := sandbox.NewSandbox(name, ref, 256, 1)
	if err != nil {
		t.Fatalf("NewSandbox(%q): %v", name, err)
	}
	return sb
}

// parkAt walks sb along the transition table to st, so an illegal placement
// fails loudly instead of silently leaving the aggregate somewhere else.
func parkAt(sb *sandbox.Sandbox, st sandbox.State) error {
	if sb.State() == st {
		return nil
	}
	switch st {
	case sandbox.StatePending:
		return nil
	case sandbox.StateBooting:
		return sb.Advance(sandbox.StateBooting)
	case sandbox.StateReady:
		if err := sb.Advance(sandbox.StateBooting); err != nil {
			return err
		}
		return sb.Advance(sandbox.StateReady)
	case sandbox.StateFailed:
		return sb.Advance(sandbox.StateFailed)
	case sandbox.StateStopping, sandbox.StateSnapshotting:
		if err := sb.Advance(sandbox.StateBooting); err != nil {
			return err
		}
		if err := sb.Advance(sandbox.StateReady); err != nil {
			return err
		}
		return sb.Advance(st)
	}
	return nil
}

// parkedSandbox installs a sandbox in st, without booting anything, and puts it
// in the repo so a route can address it.
//
// Stopping, Snapshotting and Failed are unreachable through create/stop: a real
// stop passes straight through the first two, and a create that fails does not
// leave an aggregate. They are the states a CONCURRENT request observes, and the
// one honest way to produce them is to place the aggregate there.
//
// It starts from a FRESH aggregate (Pending) rather than reusing whatever
// h.create left behind, so each call owns its own name and cannot collide with
// an existing sandbox in the repo.
func parkedSandbox(t *testing.T, h *harness, name string, st sandbox.State) *sandbox.Sandbox {
	t.Helper()
	sb := newSandbox(t, name)
	if err := parkAt(sb, st); err != nil {
		t.Fatalf("park %q at %v: %v", name, st, err)
	}
	h.repo.Put(sb)
	return sb
}

func newSnapshotHarness(t *testing.T) *snapshotHarness {
	t.Helper()
	h := wiredHarness(t)
	// One lifecycle Deps value backs every slice, so the store the snapshot
	// service writes into is the store the harness's create use case already
	// holds, and a create-from-snapshot resolves the same registry.
	sbDeps := sandbox.Deps{
		Runtime:    h.runtime,
		Network:    h.net,
		GuestAgent: h.agent,
		Artifacts:  h.artifacts,
		IDs:        fake.NewIDs(),
		Machines:   h.machines,
		Locks:      h.locks,
		Sandboxes:  h.repo,
	}
	deps := snapshot.Deps{
		Deps:      sbDeps,
		Snapshots: fake.NewSnapshotStore(h.rec),
		Registry:  snapshot.NewSnapshotRegistry(),
	}
	store := deps.Snapshots.(*fake.SnapshotStore)
	// The service is built against THIS Deps (the harness's own create use
	// case has a different registry), so a snapshot taken through the route is
	// the snapshot a create-from-snapshot can name only if the create use case
	// shares the registry. Rebuild create against the same Deps to model the
	// binary's single wiring — through the slice constructor, which is what
	// joins the create-from-snapshot seam to this registry and this store.
	h.createUC = snapshot.NewCreateSandbox(deps)
	h.srv = NewSandboxServer(h.createUC, h.repo, h.imageMap, ServerOptions{AuthToken: testToken})
	h.srv.SetCommandRunner(h.runUC)
	h.srv.SetStopRunner(h.stopUC)
	h.srv.SetResumeRunner(h.resumeUC)
	h.srv.SetDNS([]string{"203.0.113.9"})
	svc := snapshot.NewSnapshotService(deps, h.repo)
	h.srv.SetSnapshots(svc)
	return &snapshotHarness{harness: h, snapshots: svc, store: store}
}

// snapshotHarness is the wired harness with the snapshot service installed, as
// the composition root installs it, plus handles on the fake ports the snapshot
// path records into.
type snapshotHarness struct {
	*harness
	snapshots *snapshot.SnapshotService
	store     *fake.SnapshotStore
}
