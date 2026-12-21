package tests

import (
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/shared/image"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The materialisation tests drive the store through package-private helpers
// (newTestStore, newFixtureSource, layerBlob, applyLayers) and assert the exact
// on-disk layout, including the mknod/chown paths that cannot be reached from
// an exported API.
// They are grouped by behaviour, not by source file.

// ==== from artifacts_test.go ====
// ---------------------------------------------------------------------------
// Fixtures
//
// Layers are built in-process with archive/tar, so no test needs a registry or
// the network. The demo drives the same pipeline from a directory of tars
// (demo/cmd/ingest/main.go:103-104, applyFromDir :169-222); these fixtures are
// that shape: an ordered list of layer tars applied in sequence.
// ---------------------------------------------------------------------------

// Every ImageRef shape resolves to the registry, repository and identifier go-containerregistry would request.

// ==== from pull_ref_test.go ====
// TestPullResolvesDockerHubShortNamesToLibrary is the regression pin for the
// first real microVM boot: name.NewTag("alpine:3.20", name.WithDefaultRegistry(
// "registry-1.docker.io")) makes hasImplicitNamespace
// (go-containerregistry@v0.22.1/pkg/name/repository.go:42-44) FALSE, because it
// compares the effective registry against name.DefaultRegistry ("index.docker.io",
// options.go:20). RepositoryStr() then returns "alpine", the pull requests
// /v2/alpine/manifests/3.20 — a repository that does not exist — and Docker Hub
// answers 401 for unknown repositories. Restore that option and this test fails
// with "alpine" where "library/alpine" is expected.
func TestPullResolvesDockerHubShortNamesToLibrary(t *testing.T) {
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	got, err := registry.NewTag(ref)
	if err != nil {
		t.Fatalf("registry.NewTag(%q): %v", ref, err)
	}
	repo := got.Context()
	if got, want := repo.RegistryStr(), "index.docker.io"; got != want {
		t.Errorf("RegistryStr() = %q, want %q", got, want)
	}
	if rr, want := repo.RepositoryStr(), "library/alpine"; rr != want {
		t.Errorf("RepositoryStr() = %q, want %q (a Docker Hub short name is a library/ image)",
			rr, want)
	}
	if got, want := got.Identifier(), "3.20"; got != want {
		t.Errorf("Identifier() = %q, want %q", got, want)
	}
}

// TestNewTagResolvesEveryRefShape pins the other shapes an ImageRef can carry,
// so the fix above cannot be bought by breaking one of them.
func TestNewTagResolvesEveryRefShape(t *testing.T) {
	const digestHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	tests := []struct {
		name      string
		ref       string
		wantReg   string
		wantRepo  string
		wantIdent string
	}{
		{
			name:      "docker hub short name gets the library namespace",
			ref:       "alpine:3.20",
			wantReg:   "index.docker.io",
			wantRepo:  "library/alpine",
			wantIdent: "3.20",
		},
		{
			name:      "explicit registry is left alone",
			ref:       "ghcr.io/org/img:tag",
			wantReg:   "ghcr.io",
			wantRepo:  "org/img",
			wantIdent: "tag",
		},
		{
			name:      "digest ref on a short name",
			ref:       "alpine@sha256:" + digestHex,
			wantReg:   "index.docker.io",
			wantRepo:  "library/alpine",
			wantIdent: "sha256:" + digestHex,
		},
		{
			name:      "docker hub name with its own namespace is not double-prefixed",
			ref:       "bitnami/nginx:1.27",
			wantReg:   "index.docker.io",
			wantRepo:  "bitnami/nginx",
			wantIdent: "1.27",
		},
		{
			name:      "explicit registry with a digest",
			ref:       "ghcr.io/org/img@sha256:" + digestHex,
			wantReg:   "ghcr.io",
			wantRepo:  "org/img",
			wantIdent: "sha256:" + digestHex,
		},
		{
			name:      "registry host with a port",
			ref:       "localhost:5000/app:v1",
			wantReg:   "localhost:5000",
			wantRepo:  "app",
			wantIdent: "v1",
		},
		{
			// NewRegistry rewrites the "docker.io" alias to "index.docker.io"
			// (pkg/name/registry.go:134-138) BEFORE hasImplicitNamespace runs,
			// so an explicit docker.io short name does get the library
			// namespace. Pinned because it is the one place the alias could
			// silently diverge from the bare short name.
			name:      "docker.io short name is normalized and namespaced",
			ref:       "docker.io/alpine:3.20",
			wantReg:   "index.docker.io",
			wantRepo:  "library/alpine",
			wantIdent: "3.20",
		},
		{
			name:      "docker.io with a namespace keeps it",
			ref:       "docker.io/library/alpine:3.20",
			wantReg:   "index.docker.io",
			wantRepo:  "library/alpine",
			wantIdent: "3.20",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, err := image.ParseImageRef(tt.ref)
			if err != nil {
				t.Fatalf("ParseImageRef(%q): %v", tt.ref, err)
			}
			resolved, err := registry.NewTag(ref)
			if err != nil {
				t.Fatalf("registry.NewTag(%q): %v", ref, err)
			}
			if got := resolved.Context().RegistryStr(); got != tt.wantReg {
				t.Errorf("RegistryStr() = %q, want %q", got, tt.wantReg)
			}
			if got := resolved.Context().RepositoryStr(); got != tt.wantRepo {
				t.Errorf("RepositoryStr() = %q, want %q", got, tt.wantRepo)
			}
			if got := resolved.Identifier(); got != tt.wantIdent {
				t.Errorf("Identifier() = %q, want %q", got, tt.wantIdent)
			}
		})
	}
}
