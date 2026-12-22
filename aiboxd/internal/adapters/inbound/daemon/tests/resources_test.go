package tests

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"
)

// The API's resources object is no longer accepted-and-ignored: it sizes the
// sandbox and reaches the guest provisioning spec, and invalid values are a
// 400 before any side effect.

func TestCreateResourcesReachSandboxAndGuestSpec(t *testing.T) {
	h := newHarness(t)
	body := []byte(`{"projectId":"prj_x","name":"sized","image":"vercel/sandbox/universal:latest",` +
		`"resources":{"vcpus":2}}`)
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Session.VCPUs != 2 {
		t.Errorf("session.vcpus = %d, want 2", got.Session.VCPUs)
	}
	// The SDK's documented pairing is 2048 MB RAM per vCPU, so 2 vCPUs without
	// an explicit memory is 4096 MiB.
	if got.Session.Memory != 4096 {
		t.Errorf("session.memory = %d, want 4096 (2048 MiB per vCPU)", got.Session.Memory)
	}
	specs := h.agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("provision specs = %d, want 1", len(specs))
	}
	res := specs[0].Resources
	if res == nil {
		t.Fatal("guest spec.Resources = nil; the request's resources did not reach provisioning")
	}
	if res.MemoryMiB != sandbox.MemoryMiB(4096) || res.VCPUs != sandbox.VCPUs(2) {
		t.Errorf("guest spec.Resources = %+v, want 4096MiB/2vcpu", *res)
	}
}

func TestCreateResourcesExplicitMemoryOverride(t *testing.T) {
	h := newHarness(t)
	body := []byte(`{"projectId":"prj_x","name":"sized-mem","image":"vercel/sandbox/universal:latest",` +
		`"resources":{"vcpus":2,"memory":512}}`)
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Session.Memory != 512 || got.Session.VCPUs != 2 {
		t.Errorf("session memory/vcpus = %d/%d, want 512/2", got.Session.Memory, got.Session.VCPUs)
	}
	specs := h.agent.Specs()
	if len(specs) != 1 || specs[0].Resources == nil {
		t.Fatalf("provision specs = %+v, want one with Resources", specs)
	}
	if specs[0].Resources.MemoryMiB != sandbox.MemoryMiB(512) || specs[0].Resources.VCPUs != sandbox.VCPUs(2) {
		t.Errorf("guest spec.Resources = %+v, want 512MiB/2vcpu", *specs[0].Resources)
	}
}

func TestCreateResourcesInvalidIs400WithNoSideEffect(t *testing.T) {
	tests := []struct {
		name       string
		resources  string
		wantInBody string
	}{
		{name: "zero_vcpus", resources: `{"vcpus":0}`, wantInBody: "vcpu"},
		{name: "negative_vcpus", resources: `{"vcpus":-1}`, wantInBody: "vcpu"},
		{name: "missing_vcpus", resources: `{"memory":512}`, wantInBody: "vcpu"},
		{name: "memory_below_floor", resources: `{"vcpus":1,"memory":64}`, wantInBody: "memory"},
		{name: "negative_memory", resources: `{"vcpus":1,"memory":-1}`, wantInBody: "memory"},
		{name: "unknown_field", resources: `{"vcpus":1,"bogus":2}`, wantInBody: "bogus"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			body := []byte(`{"projectId":"prj_x","name":"bad-res","image":"vercel/sandbox/universal:latest","resources":` +
				tt.resources + `}`)
			rec := h.post(t, "/v3/sandboxes", body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != daemon.CodeBadRequest {
				t.Errorf("error.code = %q, want %q", code, daemon.CodeBadRequest)
			}
			if !strings.Contains(strings.ToLower(rec.Body.String()), tt.wantInBody) {
				t.Errorf("body %s does not name %q", rec.Body.String(), tt.wantInBody)
			}
			assertNoSideEffect(t, h, tt.name)
		})
	}
}

func TestCreateResourcesNullUsesDefaults(t *testing.T) {
	h := newHarness(t)
	body := []byte(`{"projectId":"prj_x","name":"null-res","image":"vercel/sandbox/universal:latest","resources":null}`)
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Session.Memory != int64(sandbox.MinMemoryMiB) || got.Session.VCPUs != 1 {
		t.Errorf("session memory/vcpus = %d/%d, want defaults %d/1", got.Session.Memory, got.Session.VCPUs, sandbox.MinMemoryMiB)
	}
}

func TestCreateErrorMapsInvalidResourcesTo400(t *testing.T) {
	err := handlers.CreateError("sb", sandbox.ErrInvalidResources)
	apiErr, ok := err.(*httpx.APIError)
	if !ok {
		t.Fatalf("CreateError(ErrInvalidResources) = %T, want *httpx.APIError", err)
	}
	if got := httpx.StatusForCode(apiErr.Err.Code); got != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for ErrInvalidResources", got)
	}
}

func TestCreateFromSnapshotCarriesResourcesToGuestSpec(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "res-src").Snapshot

	body := []byte(`{"projectId":"prj_x","name":"res-restored",` +
		`"source":{"type":"snapshot","snapshotId":"` + snap.ID + `"},` +
		`"resources":{"vcpus":2,"memory":512}}`)
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Session.Memory != 512 || got.Session.VCPUs != 2 {
		t.Errorf("session memory/vcpus = %d/%d, want 512/2", got.Session.Memory, got.Session.VCPUs)
	}
	specs := h.agent.ResumeSpecs()
	if len(specs) != 1 {
		t.Fatalf("resume specs = %d, want 1", len(specs))
	}
	res := specs[0].Resources
	if res == nil {
		t.Fatal("resume guest spec.Resources = nil; snapshot create lost the request's resources")
	}
	if res.MemoryMiB != sandbox.MemoryMiB(512) || res.VCPUs != sandbox.VCPUs(2) {
		t.Errorf("resume guest spec.Resources = %+v, want 512MiB/2vcpu", *res)
	}
}
