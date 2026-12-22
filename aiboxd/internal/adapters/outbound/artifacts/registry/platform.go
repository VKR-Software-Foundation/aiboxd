package registry

import (
	"fmt"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// PlatformFor maps a Go GOOS/GOARCH pair to the OCI platform a manifest list
// lookup must select. Only linux is accepted: the daemon boots Linux guests.
//
// arm64 leaves Variant empty so both "arm64" and "arm64/v8" descriptors match:
// go-containerregistry compares a required Variant only when it is non-empty
// (pkg/v1/remote/index.go:252-275), so asking for "v8" would reject descriptors
// that omit the variant.
func PlatformFor(goos, goarch string) (v1.Platform, error) {
	if goos != "linux" {
		return v1.Platform{}, fmt.Errorf("unsupported platform %s/%s: only linux is supported", goos, goarch)
	}
	switch goarch {
	case "amd64", "arm64":
		return v1.Platform{OS: goos, Architecture: goarch}, nil
	case "arm":
		return v1.Platform{OS: goos, Architecture: goarch, Variant: "v7"}, nil
	default:
		return v1.Platform{}, fmt.Errorf("unsupported platform %s/%s", goos, goarch)
	}
}

// HostPlatform returns the OCI platform this process is running on.
func HostPlatform() (v1.Platform, error) {
	return PlatformFor(hostGOOS, hostGOARCH)
}
