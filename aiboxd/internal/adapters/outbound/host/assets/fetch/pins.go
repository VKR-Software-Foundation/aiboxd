package fetch

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// archPins is the checksum set pinned for one host architecture. The archive
// digests and the extracted member digests differ per architecture, while the
// member names and the installed layout are shared.
type archPins struct {
	FirecrackerTarball string
	Firecracker        string
	Jailer             string
	KataTarball        string
	KataVmlinux        string
	KataErofs          string
}

var pinsByGOARCH = map[string]archPins{
	"amd64": {
		FirecrackerTarball: FirecrackerTarballSHA256,
		Firecracker:        FirecrackerSHA256,
		Jailer:             JailerSHA256,
		KataTarball:        KataTarballSHA256,
		KataVmlinux:        KataVmlinuxSHA256,
		KataErofs:          KataErofsSHA256,
	},
	"arm64": {
		// Firecracker v1.17.0 aarch64 tarball digest (published alongside the
		// release) and the SHA256SUMS entries for its two binaries.
		FirecrackerTarball: "e351ebe4f7a16b5873bbd51005d2e6767103cff4d5ebc829df2d3f95a93e2256",
		Firecracker:        "fe726e0b43c04363ac07e358be4dee982c3947c65ed3ae10c770fef5e1cd756c",
		Jailer:             "4d8d2dd4dfc1d47932b2bd261479181dd0c54f0a2f32714421a7e7f9f07ddec8",
		// Kata 4.4.0 arm64 publishes no checksum file: TOFU observed 2026-12-22
		// for the tarball, the extracted vmlinux member and the carved erofs.
		KataTarball: "9dd4407d4b756858fe9ce33322a605f5a932743839a8ec47108e8513dcc3aaa3",
		KataVmlinux: "daa09cde28472ee6afad203a20c94a6ce1c96c9d8dffafdd4c0e87c59262d64a",
		KataErofs:   "c5aae377288c35892ef83a47f495bd2de109dfc25b584905181531c06fa48ffc",
	},
}

func pinsFor(arch Arch) (archPins, error) {
	p, ok := pinsByGOARCH[arch.GOARCH]
	if !ok {
		return archPins{}, fmt.Errorf("no pinned checksums for host architecture %q", arch.GOARCH)
	}
	return p, nil
}

// FirecrackerDirName is the firecracker-<major.minor> series directory under
// the asset root, derived from the pinned FirecrackerVersion.
func FirecrackerDirName() string {
	parts := strings.Split(FirecrackerVersion, ".")
	if len(parts) < 2 {
		return "firecracker-" + FirecrackerVersion
	}
	return "firecracker-" + parts[0] + "." + parts[1]
}

// DefaultRels is the four asset paths the daemon, installer and resume spike
// default to, relative to the asset root, for the selected GOARCH. An empty
// goarch means the host architecture. The paths are slash-separated so they
// can be joined with filepath.FromSlash or emitted verbatim.
func DefaultRels(goarch string) (firecracker, jailer, kernel, rootfs string, err error) {
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	arch, err := ArchFor(goarch)
	if err != nil {
		return "", "", "", "", err
	}
	suffix := "-" + arch.Firecracker
	release := filepath.Join(FirecrackerDirName(), "release-v"+FirecrackerVersion+suffix)
	firecracker = filepath.ToSlash(filepath.Join(release, "firecracker-v"+FirecrackerVersion+suffix))
	jailer = filepath.ToSlash(filepath.Join(release, "jailer-v"+FirecrackerVersion+suffix))
	kernel = filepath.ToSlash(filepath.Join("kata", "root", filepath.FromSlash(KataMembersDir), KataKernelLink))
	rootfs = filepath.ToSlash(filepath.Join("kata", "p1.erofs"))
	return firecracker, jailer, kernel, rootfs, nil
}
