package tests

import (
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/registry"
)

// TestPlatformForSelectsHostPlatform pins the OCI platform each Go
// GOOS/GOARCH maps to. go-containerregistry defaults to linux/amd64
// (pkg/v1/remote/options.go:61-64), so pulling on arm64 needs an explicit
// platform; arm64 leaves Variant empty because a required variant is only
// matched when non-empty (pkg/v1/remote/index.go:252-275), letting both
// arm64 and arm64/v8 descriptors satisfy the request.
func TestPlatformForSelectsHostPlatform(t *testing.T) {
	tests := []struct {
		name   string
		goos   string
		goarch string
		want   string
	}{
		{"linux amd64", "linux", "amd64", "linux/amd64"},
		{"linux arm64", "linux", "arm64", "linux/arm64"},
		{"linux arm selects armv7", "linux", "arm", "linux/arm/v7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := registry.PlatformFor(tt.goos, tt.goarch)
			if err != nil {
				t.Fatalf("PlatformFor(%q, %q): %v", tt.goos, tt.goarch, err)
			}
			if got := p.String(); got != tt.want {
				t.Errorf("PlatformFor(%q, %q) = %q, want %q", tt.goos, tt.goarch, got, tt.want)
			}
			if tt.goarch == "arm64" && p.Variant != "" {
				t.Errorf("arm64 platform variant = %q, want empty so arm64 and arm64/v8 both match", p.Variant)
			}
		})
	}
}

// TestPlatformForRefusesUnsupportedPlatforms: a host the daemon cannot boot
// must fail the pull with an error rather than silently selecting the
// go-containerregistry default linux/amd64 image.
func TestPlatformForRefusesUnsupportedPlatforms(t *testing.T) {
	tests := []struct {
		goos   string
		goarch string
	}{
		{"windows", "amd64"},
		{"darwin", "arm64"},
		{"linux", "riscv64"},
		{"", ""},
	}
	for _, tt := range tests {
		if p, err := registry.PlatformFor(tt.goos, tt.goarch); err == nil {
			t.Errorf("PlatformFor(%q, %q) = %q, nil error; want a refusal", tt.goos, tt.goarch, p.String())
		}
	}
}

// TestHostPlatformDescribesThisHost: HostPlatform must derive the platform
// from the build's own GOOS/GOARCH rather than returning the library default.
func TestHostPlatformDescribesThisHost(t *testing.T) {
	p, err := registry.HostPlatform()
	if err != nil {
		t.Fatalf("HostPlatform(): %v", err)
	}
	if p.OS != "linux" {
		t.Errorf("HostPlatform().OS = %q, want linux", p.OS)
	}
	switch p.Architecture {
	case "amd64", "arm64", "arm":
	default:
		t.Errorf("HostPlatform().Architecture = %q, want one of amd64, arm64, arm", p.Architecture)
	}
}
