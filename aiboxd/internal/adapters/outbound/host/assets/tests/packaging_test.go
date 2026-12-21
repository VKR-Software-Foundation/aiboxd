package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// TestPackagingManifestMatchesFetchPins is the drift guard between the
// packaging manifest and the fetch package's pins. The manifest is what a
// packager or vendor audit reads; if it disagrees with fetch/model.go, one of
// the two is lying about which bytes the daemon expects.
//
// Mutation that makes it red: editing a hash or version in fetch/model.go
// without updating packaging/assets.sha256 (or vice versa).
func TestPackagingManifestMatchesFetchPins(t *testing.T) {
	text := readRepoFile(t, "packaging/assets.sha256")

	got := map[string]string{}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("manifest line %q: want '<sha256>  <name>'", raw)
		}
		name := fields[1]
		if _, dup := got[name]; dup {
			t.Fatalf("duplicate manifest entry %q", name)
		}
		got[name] = fields[0]
	}

	want := map[string]string{
		"firecracker-v" + fetch.FirecrackerVersion + "-x86_64": fetch.FirecrackerSHA256,
		"jailer-v" + fetch.FirecrackerVersion + "-x86_64":      fetch.JailerSHA256,
		"kata-static-" + fetch.KataVersion + "-amd64.tar.zst":  fetch.KataTarballSHA256,
		fetch.KataKernelName: fetch.KataVmlinuxSHA256,
		"p1.erofs":           fetch.KataErofsSHA256,
	}
	if len(got) != len(want) {
		t.Errorf("manifest has %d entries, want %d: %v", len(got), len(want), got)
	}
	for name, pin := range want {
		if got[name] != pin {
			t.Errorf("manifest %s = %q, want fetch pin %q", name, got[name], pin)
		}
	}
	if !strings.Contains(text, "TOFU") {
		t.Error("manifest does not mark the Kata hashes TOFU")
	}
}

// TestPackagingScaffoldingCoversBuildAndRuntimeDeps pins the packaging
// templates: the runtime commands the daemon invokes (iproute2, iptables/nft,
// procps, coreutils, e2fsprogs >= 1.43.3, systemd), the amd64-only asset arch,
// and build-time (not post-install) asset fetching.
//
// Mutation that makes it red: dropping a runtime dependency, claiming another
// architecture, or moving the asset fetch into a post-install hook.
func TestPackagingScaffoldingCoversBuildAndRuntimeDeps(t *testing.T) {
	for _, rel := range []string{
		"packaging/README.md",
		"packaging/assets.sha256",
		"packaging/arch/PKGBUILD",
		"packaging/debian/control",
		"packaging/debian/rules",
	} {
		if strings.TrimSpace(readRepoFile(t, rel)) == "" {
			t.Errorf("%s is empty", rel)
		}
	}

	pkgbuild := readRepoFile(t, "packaging/arch/PKGBUILD")
	for _, want := range []string{
		"pkgname=aiboxd",
		"arch=('x86_64')",
		"iproute2", "iptables", "nftables", "procps-ng", "coreutils",
		"e2fsprogs>=1.43.3", "systemd",
		"assets fetch",
	} {
		if !strings.Contains(pkgbuild, want) {
			t.Errorf("PKGBUILD does not mention %q", want)
		}
	}

	control := readRepoFile(t, "packaging/debian/control")
	for _, want := range []string{
		"Package: aiboxd",
		"Architecture: amd64",
		"Depends:",
		"iproute2", "iptables", "nftables", "procps", "coreutils",
		"e2fsprogs (>= 1.43.3)", "systemd",
	} {
		if !strings.Contains(control, want) {
			t.Errorf("debian/control does not mention %q", want)
		}
	}

	rules := readRepoFile(t, "packaging/debian/rules")
	for _, want := range []string{"assets fetch", "-prefix /usr", "-destdir"} {
		if !strings.Contains(rules, want) {
			t.Errorf("debian/rules does not mention %q", want)
		}
	}

	readme := readRepoFile(t, "packaging/README.md")
	for _, want := range []string{"amd64", "x86_64", "TOFU"} {
		if !strings.Contains(readme, want) {
			t.Errorf("packaging/README.md does not mention %q", want)
		}
	}
}
