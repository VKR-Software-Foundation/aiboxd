package tests

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/domain/sandbox"
)

func decodeCreate(t *testing.T, raw []byte) daemon.CreateSandboxResponse {
	t.Helper()
	var out daemon.CreateSandboxResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("create response %s: %v", raw, err)
	}
	return out
}

// specEnv returns the Env of the recorded guest spec for sandbox id.
func specEnv(t *testing.T, where string, specs []sandbox.GuestSpec, id string) map[string]string {
	t.Helper()
	for _, s := range specs {
		if s.SandboxID == id {
			return s.Env
		}
	}
	t.Fatalf("%s: no guest spec recorded for %q; recorded %d spec(s)", where, id, len(specs))
	return nil
}

// TestCreateEnvReachesGuestProvisionSpec: the create-time env is no longer just
// echoed on the view — it reaches the guest provisioning spec, which is where
// the container's environment is built from.
func TestCreateEnvReachesGuestProvisionSpec(t *testing.T) {
	h := newHarness(t)
	body := `{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"env-sb",` +
		`"env":{"FOO":"bar","BAZ":"qux"}}`
	rec := h.post(t, "/v3/sandboxes", []byte(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	got := specEnv(t, "create", h.agent.Specs(), "env-sb")
	want := map[string]string{"FOO": "bar", "BAZ": "qux"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("guest spec env = %v, want %v", got, want)
	}
}

// TestCreateRejectsInvalidEnvKey: the daemon validates the incoming env map
// itself, so an API or SDK caller cannot inject an invalid KEY (empty, '=',
// whitespace, control characters, or outside [A-Za-z_][A-Za-z0-9_]*) into the
// OCI spec. The refusal is 400 before anything is provisioned.
func TestCreateRejectsInvalidEnvKey(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"empty key", ""},
		{"space in key", "A B"},
		{"tab in key", "A\tB"},
		{"newline in key", "A\nB"},
		{"NUL in key", "A\x00B"},
		{"equals in key", "A=B"},
		{"dash in key", "A-B"},
		{"leading digit", "1A"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			body, err := json.Marshal(map[string]any{
				"projectId": "prj_x",
				"image":     "vercel/sandbox/universal:latest",
				"name":      "bad-env",
				"env":       map[string]string{tc.key: "v"},
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			rec := h.post(t, "/v3/sandboxes", body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
			if got := errorCode(t, rec); got != "bad_request" {
				t.Errorf("error.code = %q, want bad_request", got)
			}
			if ids := h.repo.IDs(); len(ids) != 0 {
				t.Errorf("repo ids = %v after a refused create, want none", ids)
			}
			if specs := h.agent.Specs(); len(specs) != 0 {
				t.Errorf("guest specs = %d after a refused create, want 0", len(specs))
			}
		})
	}
}

// TestCreateAcceptsEnvValuesWithEqualsSpacesAndNewlines: only the key is
// validated; a value may contain '=', spaces and newlines.
func TestCreateAcceptsEnvValuesWithEqualsSpacesAndNewlines(t *testing.T) {
	h := newHarness(t)
	body, err := json.Marshal(map[string]any{
		"projectId": "prj_x",
		"image":     "vercel/sandbox/universal:latest",
		"name":      "good-env",
		"env": map[string]string{
			"A":      "B=C",
			"SPACED": "hello world",
			"MULTI":  "line1\nline2",
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	got := specEnv(t, "create", h.agent.Specs(), "good-env")
	want := map[string]string{"A": "B=C", "SPACED": "hello world", "MULTI": "line1\nline2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("guest spec env = %v, want %v", got, want)
	}
}

// TestForkInheritsAndOverridesEnv: a fork with no env override inherits the
// source's env; an explicit env replaces it.
func TestForkInheritsAndOverridesEnv(t *testing.T) {
	h := newHarness(t)
	body := `{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"env-src",` +
		`"env":{"FOO":"bar","OLD":"1"}}`
	rec := h.post(t, "/v3/sandboxes", []byte(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("create source: status = %d; body %s", rec.Code, rec.Body.String())
	}
	created := decodeCreate(t, rec.Body.Bytes())
	h.stopSession(t, created.Session.ID)

	forkSandbox(t, h, "env-src", `{"name":"env-inherit"}`)
	got := specEnv(t, "fork inherit", h.agent.ResumeSpecs(), "env-inherit")
	want := map[string]string{"FOO": "bar", "OLD": "1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inherited fork env = %v, want %v", got, want)
	}

	forkSandbox(t, h, "env-src", `{"name":"env-override","env":{"FOO":"override"}}`)
	got = specEnv(t, "fork override", h.agent.ResumeSpecs(), "env-override")
	want = map[string]string{"FOO": "override"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("overridden fork env = %v, want %v", got, want)
	}
}

// TestCommandMergesSandboxEnvWithRequestEnv: a command sees the sandbox's
// create-time env, and a per-request env value wins over it.
func TestCommandMergesSandboxEnvWithRequestEnv(t *testing.T) {
	h := newHarness(t)
	body := `{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"env-cmd",` +
		`"env":{"FOO":"bar","BAZ":"base"}}`
	rec := h.post(t, "/v3/sandboxes", []byte(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("create: status = %d; body %s", rec.Code, rec.Body.String())
	}
	created := decodeCreate(t, rec.Body.Bytes())

	rec = h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/cmd",
		[]byte(`{"command":"true","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("cmd 1: status = %d; body %s", rec.Code, rec.Body.String())
	}
	rec = h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/cmd",
		[]byte(`{"command":"true","args":[],"env":{"BAZ":"req","EXTRA":"1"}}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("cmd 2: status = %d; body %s", rec.Code, rec.Body.String())
	}

	starts := h.stream.Starts()
	if len(starts) != 2 {
		t.Fatalf("streamer starts = %d, want 2", len(starts))
	}
	want := []string{"BAZ=base", "FOO=bar"}
	if !reflect.DeepEqual(starts[0].Env, want) {
		t.Errorf("cmd 1 env = %v, want the sandbox env %v", starts[0].Env, want)
	}
	want = []string{"BAZ=req", "EXTRA=1", "FOO=bar"}
	if !reflect.DeepEqual(starts[1].Env, want) {
		t.Errorf("cmd 2 env = %v, want %v (request wins)", starts[1].Env, want)
	}
}
