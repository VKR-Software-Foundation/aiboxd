//go:build !linux || (!amd64 && !arm64 && !arm)

package registry

// An unsupported build target leaves HostPlatform returning PlatformFor's
// unsupported-platform error rather than pulling the go-containerregistry
// default linux/amd64 image.
const (
	hostGOOS   = "unknown"
	hostGOARCH = "unknown"
)
