package fetch

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Pinned versions and sources. The URLs are the release assets themselves; the
// version is interpolated so a bump is one line and the URL cannot drift from
// the directory it installs into.
const (
	FirecrackerVersion = "1.17.0"
	KataVersion        = "4.4.0"
)

// Arch is the release-asset naming for one host architecture. Firecracker and
// Kata spell the same CPU differently, so the plan takes both tokens from one
// table instead of hardcoding them at each path.
type Arch struct {
	GOARCH      string
	Firecracker string
	Kata        string
}

// Deps is the explicit dependency set for the fetch pipeline. The zero value is
// the production configuration: the host's runtime.GOARCH, no pin or archive
// URL overrides, the default HTTP client and the real filesystem operations.
type Deps struct {
	// Arch is the host GOARCH token; empty means runtime.GOARCH.
	Arch string
	// Pins overrides an asset's or archive's expected sha256 by path.
	Pins map[string]string
	// ArchiveURLs overrides an archive's download URL by archive path.
	ArchiveURLs map[string]string
	// HTTPClient is used for archive downloads; nil means the default client.
	HTTPClient *http.Client
	// FS is the filesystem seam; nil means the real os operations.
	FS *AssetsFSFuncs
	// Progress configures transfer progress rendering; the zero value is inert.
	Progress ProgressConfig
}

// ArchFor maps a GOARCH token to the pinned release naming. An unsupported
// token is refused with both the observed and supported architectures named, so
// the operator does not get a wrong-architecture asset tree by accident.
func ArchFor(goarch string) (Arch, error) {
	switch goarch {
	case "amd64":
		return Arch{GOARCH: "amd64", Firecracker: "x86_64", Kata: "amd64"}, nil
	case "arm64":
		return Arch{GOARCH: "arm64", Firecracker: "aarch64", Kata: "arm64"}, nil
	}
	return Arch{}, fmt.Errorf("unsupported host architecture %q: the pinned VM assets support only amd64 (x86_64) and arm64 (aarch64)", goarch)
}

// arch resolves the host GOARCH this dependency set targets.
func (d Deps) arch() (Arch, error) {
	goarch := d.Arch
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return ArchFor(goarch)
}

// CheckArch refuses the host architecture when the pinned assets do not cover
// it. Commands call this before planning any paths.
func (d Deps) CheckArch() error {
	_, err := d.arch()
	return err
}

// CheckArch is CheckArch with the production dependencies.
func CheckArch() error { return Deps{}.CheckArch() }

func firecrackerURLFor(arch Arch) string {
	return "https://github.com/firecracker-microvm/firecracker/releases/download/v" +
		FirecrackerVersion + "/firecracker-v" + FirecrackerVersion + "-" + arch.Firecracker + ".tgz"
}

func kataURLFor(arch Arch) string {
	return "https://github.com/kata-containers/kata-containers/releases/download/" +
		KataVersion + "/kata-static-" + KataVersion + "-" + arch.Kata + ".tar.zst"
}

// Firecracker publishes SHA256SUMS alongside the v1.17.0 tarball; these two
// values are that file's entries for the binaries (not for the .tgz, which it
// does not list). Source: release-v1.17.0-x86_64/SHA256SUMS lines 12 and 15,
// confirmed by hashing the installed binaries.
const (
	FirecrackerSHA256 = "99ad0f5cd0514a88aad0e9ae8cfdb3cc3b4ab9d190e1194602406c786b5de7a5"
	JailerSHA256      = "65ef226e96f0ceda55ba643f445801ef2cc0ea667ef67cad8ac4f406c9c8434f"
)

// The tarball checksum is published as a separate release asset,
// firecracker-v1.17.0-x86_64.tgz.sha256.txt:
//
//	06094a1108ae9e82aa4c23a775aa92758f53f1175d422270d9d6162cb9ade558  firecracker-v1.17.0-x86_64.tgz
//
// It is a constant rather than a runtime/install-time fetch of that asset: the
// archive is verified offline against a known digest, and ensureArchive
// enforces it at fetch time before extraction.
const FirecrackerTarballSHA256 = "06094a1108ae9e82aa4c23a775aa92758f53f1175d422270d9d6162cb9ade558"

// TOFU — TRUST ON FIRST USE, not published.
//
// kata-containers publishes NO checksum file alongside
// kata-static-4.4.0-amd64.tar.zst. The two values below were therefore OBSERVED
// rather than announced: the archive was downloaded once and the observed
// sha256 is pinned here (observed 2026-12-18); the erofs is pinned from the
// image carved out of that archive, which is also what the README's p1.erofs
// is. A lone hash nobody can cross-check is still worth pinning, because it
// catches a corrupted download, a truncated file and a silently changed
// re-release — the failures that actually happen on a re-run. It does NOT
// prove provenance against a compromised upstream. If kata ever publishes a
// SHA256SUMS, replace these and say "published" here.
//
// Measured facts, so a future edit does not have to re-derive them:
//   - archive: 1046924760 bytes
//   - kata-containers.img is a SYMLINK to kata-ubuntu-resolute.image (101711872
//     bytes) inside the archive; the real disk image is the symlink target.
//   - that image is MBR (no GPT), partition 1 is type 0x83 at LBA 6144 for
//     190464 sectors = 97517568 bytes, and that window's 1024th byte is the
//     erofs magic. Its erofs is the carved output.
const (
	KataTarballSHA256 = "ccbc0cbc591089d0c57012b78da64b23ef43e0bac0f869dc7bfebe8588c33986" // TOFU, observed 2026-12-18
	KataErofsSHA256   = "a5bd4c295d83ba3460c1363436131513afcae8a146f90978132a1d9fec5a09b3" // TOFU, observed 2026-12-18
	KataVmlinuxSHA256 = "011100a36d401b7eff9c4ab132bd570c9a4f9bd7a70550d32b0aaa6cb1455027" // TOFU, observed 2026-12-18
)

// Names inside the kata archive. The kernel member is the symlink TARGET: the
// daemon's -kernel default is vmlinux.container, which must be a symlink to
// this name, so both members are extracted.
const (
	KataKernelName = "vmlinux-6.18.62-211"
	KataKernelLink = "vmlinux.container"
	KataDiskImage  = "kata-containers.img"
	KataMembersDir = "opt/kata/share/kata-containers/"
)

// Asset is one output file. It is the single description of what fetch
// produces and what verify/status/clean look at, so the three commands cannot
// disagree about the tree.
type Asset struct {
	// Name is the short label used in the progress lines.
	Name string
	// Path is the absolute-ish path under -dir.
	Path string
	// URL is where its bytes come from, empty for a carved asset.
	URL string
	// Pin is the expected lowercase sha256, or "" when no hash is pinned.
	Pin string
	// LinkTarget, when non-empty, makes this a symlink to that name in the
	// same directory rather than a regular file.
	LinkTarget string
	// Group is firecracker or kata: the unit of download/extract.
	Group string
}

// IsSymlink reports whether the asset is a symlink rather than a regular file.
func (a Asset) IsSymlink() bool { return a.LinkTarget != "" }

const (
	GroupFirecracker = "firecracker"
	GroupKata        = "kata"
)

// Asset state words used by status. They are also the verbs verify prints.
const (
	StateOK           = "ok"
	StateAbsent       = "absent"
	StateMismatch     = "mismatch"
	StateUnverifiable = "unverifiable"
)

// PinFor is the pin a file asset is checked against. Deps may override it by
// path; otherwise it is the pinned constant. A symlink has no bytes of its own,
// so it has no pin.
func (d Deps) PinFor(a Asset) string {
	if a.IsSymlink() {
		return ""
	}
	if p, ok := d.Pins[a.Path]; ok {
		return p
	}
	return a.Pin
}

// PinFor is PinFor with the production dependencies.
func PinFor(a Asset) string { return Deps{}.PinFor(a) }

// ArchivePin is the expected digest for a downloaded archive. Deps may override
// it by path; production has no override installed and therefore always uses
// the pinned constant.
func (d Deps) ArchivePin(path, pinned string) string {
	if p, ok := d.Pins[path]; ok {
		return p
	}
	return pinned
}

// ArchiveURL is the URL an archive is downloaded from, with a Deps override by
// archive path when one is installed.
func (d Deps) ArchiveURL(path, real string) string {
	if u, ok := d.ArchiveURLs[path]; ok {
		return u
	}
	return real
}

// Plan is every output this tool produces, in the order it prints.
//
// The paths are the daemon's defaults verbatim
// (options/assets/assetroot.go:22-27): -firecracker, -jailer, -kernel
// (a symlink) and -rootfs. Changing them here without changing the daemon's
// consts gives a tree `-backend=real` reports as missing.
func (d Deps) Plan(dir string) []Asset {
	arch, err := d.arch()
	if err != nil {
		return nil
	}
	pins, err := pinsFor(arch)
	if err != nil {
		return nil
	}
	fcSuffix := "-" + arch.Firecracker
	fcRel := filepath.Join(FirecrackerDirName(), "release-v"+FirecrackerVersion+fcSuffix)
	fcURL := firecrackerURLFor(arch)
	kataURL := kataURLFor(arch)
	kernelDir := filepath.Join("kata", "root", filepath.FromSlash(KataMembersDir))

	return []Asset{
		{
			Name:  "firecracker-v" + FirecrackerVersion + fcSuffix,
			Path:  filepath.Join(dir, fcRel, "firecracker-v"+FirecrackerVersion+fcSuffix),
			URL:   fcURL,
			Pin:   pins.Firecracker,
			Group: GroupFirecracker,
		},
		{
			Name:  "jailer-v" + FirecrackerVersion + fcSuffix,
			Path:  filepath.Join(dir, fcRel, "jailer-v"+FirecrackerVersion+fcSuffix),
			URL:   fcURL,
			Pin:   pins.Jailer,
			Group: GroupFirecracker,
		},
		{
			Name:  KataKernelName,
			Path:  filepath.Join(dir, kernelDir, KataKernelName),
			URL:   kataURL,
			Pin:   pins.KataVmlinux,
			Group: GroupKata,
		},
		{
			Name:       KataKernelLink,
			Path:       filepath.Join(dir, kernelDir, KataKernelLink),
			URL:        kataURL,
			Pin:        "",
			LinkTarget: KataKernelName,
			Group:      GroupKata,
		},
		{
			Name:  "p1.erofs",
			Path:  filepath.Join(dir, "kata", "p1.erofs"),
			URL:   kataURL,
			Pin:   pins.KataErofs,
			Group: GroupKata,
		},
	}
}

// Plan is Plan with the production dependencies.
func Plan(dir string) []Asset { return Deps{}.Plan(dir) }

// Inspect reports an asset's state and its actual digest. A symlink is checked
// by resolving it and comparing the TARGET's name; its bytes are the target's.
func (d Deps) Inspect(a Asset) (state, actual string, err error) {
	fi, statErr := os.Lstat(a.Path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return StateAbsent, "-", nil
		}
		return StateAbsent, "-", statErr
	}

	if a.IsSymlink() {
		if fi.Mode()&os.ModeSymlink == 0 {
			return StateMismatch, "-", fmt.Errorf("%s is not a symlink (mode %v), want -> %s", a.Path, fi.Mode(), a.LinkTarget)
		}
		target, rerr := os.Readlink(a.Path)
		if rerr != nil {
			return StateMismatch, "-", rerr
		}
		if target != a.LinkTarget {
			return StateMismatch, "-", fmt.Errorf("symlink points to %q, want %q", target, a.LinkTarget)
		}
		return StateOK, "-> " + target, nil
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return StateMismatch, "-", fmt.Errorf("%s is a symlink, want a regular file", a.Path)
	}

	actual, err = FileSHA256(a.Path)
	if err != nil {
		return StateUnverifiable, "-", err
	}
	pin := d.PinFor(a)
	if pin == "" {
		// TOFU with no pin: present and hashed, but nothing to compare
		// against. It is not a failure — the tree is usable — but the missing
		// pin is visible in the pinned line.
		return StateOK, actual, nil
	}
	if !strings.EqualFold(actual, pin) {
		return StateMismatch, actual, fmt.Errorf("sha256 mismatch")
	}
	return StateOK, actual, nil
}

// Inspect is Inspect with the production dependencies.
func Inspect(a Asset) (state, actual string, err error) { return Deps{}.Inspect(a) }
