package tests

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/adapters/outbound/host/install"
)

// This file pins the Wave 6B hardening contracts of host/install: an
// unsupported architecture is refused before any write, the asset preflight
// rejects non-regular/unreadable entries before any write, a dangling
// config.toml symlink is refused before any write, file bodies stream through
// the seam, and Symlink neither pre-creates its temp path nor leaves one
// behind.

func writeStandInBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	return bin
}

func requireEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("%s is not empty: %v", dir, names)
	}
}

// TestInstallRunRefusesUnsupportedArchBeforeWriting: on an architecture the
// pinned assets do not cover, fetch.Plan is empty; without an early CheckArch
// the preflight would pass vacuously and leave a partial tree behind.
func TestInstallRunRefusesUnsupportedArchBeforeWriting(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.FetchDeps = fetch.Deps{Arch: "riscv64"}

	var out, errb bytes.Buffer
	code := install.Run(opts, &out, &errb)
	if code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	for _, want := range []string{"riscv64", "amd64", "x86_64", "arm64", "aarch64"} {
		if !strings.Contains(msg, want) {
			t.Errorf("arch refusal does not name %q:\n%s", want, msg)
		}
	}
	requireEmptyDir(t, dest)
}

// TestUninstallRefusesUnsupportedArchBeforeRemoving: install never succeeds on
// an unsupported arch, so uninstall must refuse before removing anything rather
// than silently omitting the asset paths.
func TestUninstallRefusesUnsupportedArchBeforeRemoving(t *testing.T) {
	dest := t.TempDir()
	opts := uninstallOptions(dest)
	bin := filepath.Join(dest, "usr/local/bin/aiboxd")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	example := filepath.Join(dest, "etc/aiboxd/config.toml.example")
	if err := os.MkdirAll(filepath.Dir(example), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(example, []byte("x"), 0o644); err != nil {
		t.Fatalf("write example: %v", err)
	}

	opts.FetchDeps = fetch.Deps{Arch: "riscv64"}

	var out, errb bytes.Buffer
	code := install.Uninstall(opts, &out, &errb)
	if code != install.ExitFail {
		t.Fatalf("uninstall exited %d, want %d\nstdout:\n%s\nstderr:\n%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	for _, want := range []string{"riscv64", "amd64", "x86_64", "arm64", "aarch64"} {
		if !strings.Contains(msg, want) {
			t.Errorf("arch refusal does not name %q:\n%s", want, msg)
		}
	}
	for _, p := range []string{bin, example} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("uninstall removed %s despite the unsupported arch: %v", p, err)
		}
	}
}

// TestUninstallPurgeRefusesUnsupportedArchBeforeRemoving: purge is part of the
// same command, so an unsupported arch must refuse before removing config,
// state or log too.
func TestUninstallPurgeRefusesUnsupportedArchBeforeRemoving(t *testing.T) {
	dest := t.TempDir()
	paths := []string{
		"etc/aiboxd/config.toml",
		"var/lib/aiboxd/token",
		"var/log/aiboxd.log",
	}
	for _, rel := range paths {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}
	opts := uninstallOptions(dest)
	opts.Purge = true
	opts.FetchDeps = fetch.Deps{Arch: "riscv64"}

	var out, errb bytes.Buffer
	code := install.Uninstall(opts, &out, &errb)
	if code != install.ExitFail {
		t.Fatalf("uninstall -purge exited %d, want %d\nstdout:\n%s\nstderr:\n%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	for _, want := range []string{"riscv64", "amd64", "x86_64", "arm64", "aarch64"} {
		if !strings.Contains(msg, want) {
			t.Errorf("arch refusal does not name %q:\n%s", want, msg)
		}
	}
	for _, rel := range paths {
		p := filepath.Join(dest, rel)
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("uninstall -purge removed %s despite the unsupported arch: %v", p, err)
		}
	}
}

// seedInstallAssetsFor writes the five plan outputs for one GOARCH into a temp
// asset root, preserving the kernel symlink. It returns the root and the
// relative paths.
func seedInstallAssetsFor(t *testing.T, goarch string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	plan := fetch.Deps{Arch: goarch}.Plan("")
	if len(plan) != 5 {
		t.Fatalf("fetch.Plan for %s has %d assets, want 5", goarch, len(plan))
	}
	rels := make([]string, 0, len(plan))
	for _, a := range plan {
		rel := filepath.ToSlash(a.Path)
		rels = append(rels, rel)
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if a.IsSymlink() {
			if err := os.Symlink(a.LinkTarget, p); err != nil {
				t.Fatalf("symlink %s: %v", rel, err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte("asset:"+rel), 0o755); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root, rels
}

// TestInstallAndUninstallFollowFetchDepsArch: opts.FetchDeps selects the plan
// install and uninstall act on, not the host-architecture package Assets var.
// On an amd64 host an arm64 install must still copy the aarch64/arm64 plan.
//
// Mutation that makes it red: iterating the package Assets in Run/preflight/
// uninstallPathsFor instead of deriving from opts.FetchDeps.
func TestInstallAndUninstallFollowFetchDepsArch(t *testing.T) {
	assets, rels := seedInstallAssetsFor(t, "arm64")
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.FetchDeps = fetch.Deps{Arch: "arm64"}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("arm64 install exited %d\n%s%s", code, out.String(), errb.String())
	}
	for _, rel := range rels {
		if _, err := os.Lstat(filepath.Join(dest, "usr/share/aiboxd/assets", rel)); err != nil {
			t.Errorf("arm64 install did not write %s: %v", rel, err)
		}
	}
	for _, a := range (fetch.Deps{Arch: "amd64"}).Plan("") {
		if a.Group != fetch.GroupFirecracker {
			continue // the kata members and rootfs are shared across architectures
		}
		rel := filepath.ToSlash(a.Path)
		if _, err := os.Lstat(filepath.Join(dest, "usr/share/aiboxd/assets", rel)); err == nil {
			t.Errorf("arm64 install also wrote the amd64 firecracker path %s", rel)
		}
	}

	uopts := uninstallOptions(dest)
	uopts.FetchDeps = fetch.Deps{Arch: "arm64"}
	var uout, uerrb bytes.Buffer
	if code := install.Uninstall(uopts, &uout, &uerrb); code != install.ExitOK {
		t.Fatalf("arm64 uninstall exited %d\n%s%s", code, uout.String(), uerrb.String())
	}
	for _, rel := range rels {
		if _, err := os.Lstat(filepath.Join(dest, "usr/share/aiboxd/assets", rel)); err == nil {
			t.Errorf("arm64 uninstall left %s behind", rel)
		}
	}
}

// TestInstallStreamsFileBodiesThroughTheSeam: binary and regular assets are
// copied through FS.Open + FS.Copy (bounded memory) rather than read whole
// into a string, while string bodies use FS.WriteFile.
func TestInstallStreamsFileBodiesThroughTheSeam(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	opened, copied, wrote := 0, 0, 0
	opts.FS = &install.FSOps{
		CreateTemp: os.CreateTemp,
		SyncFile:   func(f *os.File) error { return f.Sync() },
		CloseFile:  func(f *os.File) error { return f.Close() },
		Rename:     os.Rename,
		SyncDir:    func(string) error { return nil },
		Symlink:    os.Symlink,
		Remove:     os.Remove,
		MkdirAll:   os.MkdirAll,
		Lstat:      os.Lstat,
		Open: func(path string) (*os.File, error) {
			opened++
			return os.Open(path)
		},
		Copy: func(dst, src *os.File) (int64, error) {
			copied++
			return io.Copy(dst, src)
		},
		WriteFile: func(f *os.File, body string) error {
			wrote++
			_, err := f.WriteString(body)
			return err
		},
		Chmod: func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) },
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if copied != 5 {
		t.Errorf("FS.Copy calls = %d, want 5 (binary + 4 regular assets)", copied)
	}
	if opened != 5 {
		t.Errorf("FS.Open calls = %d, want 5", opened)
	}
	if wrote != 3 {
		t.Errorf("FS.WriteFile calls = %d, want 3 (unit, config example, config)", wrote)
	}
	if got := string(readFile(t, filepath.Join(dest, "usr/local/bin/aiboxd"))); got != "#!/bin/sh\n" {
		t.Errorf("streamed binary body = %q", got)
	}
}

// TestInstallRefusesDanglingConfigSymlinkBeforeWriting: a dangling symlink at
// config.toml passes Lstat but leaves the unit's -config pointing at nothing.
// It must fail in preflight before any file is written.
func TestInstallRefusesDanglingConfigSymlinkBeforeWriting(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink("missing-config.toml", cfg); err != nil {
		t.Fatalf("seed dangling symlink: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	code := install.Run(opts, &out, &errb)
	if code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	if !strings.Contains(msg, "config.toml") || !strings.Contains(strings.ToLower(msg), "dangling") {
		t.Errorf("failure does not clearly name the dangling config symlink:\n%s", msg)
	}
	for _, rel := range []string{
		"usr/local/bin/aiboxd",
		"usr/local/lib/systemd/system/aiboxd.service",
		"etc/aiboxd/config.toml.example",
		"usr/share/aiboxd/assets",
	} {
		if _, err := os.Lstat(filepath.Join(dest, rel)); err == nil {
			t.Errorf("install wrote %s despite the dangling config symlink", rel)
		}
	}
	if fi, err := os.Lstat(cfg); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("install replaced the dangling config symlink: %v, %v", fi, err)
	}
}

// TestInstallPreservesConfigSymlinkAndWritesTarget pins H3: when config.toml
// is a symlink, the atomic rewrite must land on the link's target so the link
// survives and the target holds the new content.
func TestInstallPreservesConfigSymlinkAndWritesTarget(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	target := filepath.Join(dest, "etc/shared/config.toml")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir target dir: %v", err)
	}
	if err := os.WriteFile(target, []byte("backend = \"fake\"\n"), 0o640); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	const link = "../shared/config.toml"
	if err := os.Symlink(link, cfg); err != nil {
		t.Fatalf("seed config symlink: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.Backend = "real"
	opts.BackendSet = true

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	fi, err := os.Lstat(cfg)
	if err != nil {
		t.Fatalf("lstat config: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("install replaced the config.toml symlink with a regular file (mode %v)", fi.Mode())
	}
	if got, err := os.Readlink(cfg); err != nil || got != link {
		t.Errorf("config.toml symlink target = %q, %v; want %q", got, err, link)
	}
	// The backend is rewritten in place; the detected firewall line is inserted
	// because this file predates the key. Nothing else changes.
	if got, want := string(readFile(t, target)), "firewall-backend = \"auto\"\nbackend = \"real\"\n"; got != want {
		t.Errorf("symlink target body = %q, want %q", got, want)
	}
}

// TestInstallRefusesConfigSymlinkToSymlinkBeforeWriting pins H3's one-hop
// rule: a config symlink whose target is itself a symlink is refused before
// any write.
func TestInstallRefusesConfigSymlinkToSymlinkBeforeWriting(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	dir := filepath.Join(dest, "etc/aiboxd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	real := filepath.Join(dir, "real.toml")
	if err := os.WriteFile(real, []byte("backend = \"fake\"\n"), 0o644); err != nil {
		t.Fatalf("seed real config: %v", err)
	}
	if err := os.Symlink("real.toml", filepath.Join(dir, "link.toml")); err != nil {
		t.Fatalf("seed second hop: %v", err)
	}
	if err := os.Symlink("link.toml", filepath.Join(dir, "config.toml")); err != nil {
		t.Fatalf("seed config symlink: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "symlink") {
		t.Errorf("refusal does not name the symlink target:\n%s", errb.String())
	}
	if _, err := os.Lstat(filepath.Join(dest, "usr/local/bin/aiboxd")); err == nil {
		t.Errorf("install wrote the binary despite the two-hop config symlink")
	}
}

// TestInstallSourceDerivesCountAndCopiesRecordPaths pins two install
// nitpicks: the summary count is derived from the plan rather than a literal
// "(5 files)", and the recorded-prefix path list is copied explicitly before
// appending.
func TestInstallSourceDerivesCountAndCopiesRecordPaths(t *testing.T) {
	installSrc := string(readFile(t, filepath.Join("..", "install.go")))
	if strings.Contains(installSrc, "(5 files)") {
		t.Errorf("install.go still hardcodes the asset count in its summary")
	}
	if !strings.Contains(installSrc, "len(planAssetsFor(opts))") {
		t.Errorf("install.go summary does not derive the asset count from planAssetsFor")
	}
	preflightSrc := string(readFile(t, filepath.Join("..", "preflight", "preflight.go")))
	if strings.Contains(preflightSrc, "append(unitsRecordingPrefix(opts),") {
		t.Errorf("preflight.go still appends directly onto unitsRecordingPrefix's slice")
	}
}

// TestInstallReportsPreservedConfigTomlTruthfully: an existing readable
// regular config.toml is preserved and the summary still names it.
func TestInstallReportsPreservedConfigTomlTruthfully(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	const operator = "# operator config\n"
	if err := os.WriteFile(cfg, []byte(operator), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), cfg) {
		t.Errorf("summary does not name the preserved config.toml:\n%s", out.String())
	}
	// The operator's own line survives verbatim; the one addition is the detected
	// firewall backend, which this predates-the-key file cannot supply itself.
	if got, want := string(readFile(t, cfg)), "firewall-backend = \"auto\"\n"+operator; got != want {
		t.Errorf("install overwrote the operator config:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// TestInstallRefusesNonRegularAssetBeforeWriting: a directory in place of an
// asset passes an existence-only preflight, then fails after the binary, unit
// and config were written. It must fail before any write.
func TestInstallRefusesNonRegularAssetBeforeWriting(t *testing.T) {
	assets := seedInstallAssets(t)
	var rel string
	for _, a := range install.Assets {
		if !strings.HasSuffix(a, "vmlinux.container") {
			rel = a
			break
		}
	}
	if rel == "" {
		t.Skip("no regular asset in the plan on this arch")
	}
	p := filepath.Join(assets, rel)
	if err := os.Remove(p); err != nil {
		t.Fatalf("remove asset: %v", err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatalf("replace asset with dir: %v", err)
	}
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "not a regular file") {
		t.Errorf("failure does not name the non-regular asset:\n%s", errb.String())
	}
	requireEmptyDir(t, dest)
}

// TestInstallRefusesUnreadableAssetBeforeWriting: an asset the process cannot
// open must fail in preflight. Skipped when running as root, which can read a
// 0000 file regardless of mode.
func TestInstallRefusesUnreadableAssetBeforeWriting(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a mode-0000 file")
	}
	assets := seedInstallAssets(t)
	var rel string
	for _, a := range install.Assets {
		if !strings.HasSuffix(a, "vmlinux.container") {
			rel = a
			break
		}
	}
	if rel == "" {
		t.Skip("no regular asset in the plan on this arch")
	}
	p := filepath.Join(assets, rel)
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatalf("chmod asset: %v", err)
	}
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "unreadable") {
		t.Errorf("failure does not name the unreadable asset:\n%s", errb.String())
	}
	requireEmptyDir(t, dest)
}

// TestInstallSymlinkDoesNotPrecreateTempAndCleansUpOnFailure: Symlink must not
// create a temp file before calling symlink(2) (TOCTOU), and a failed symlink
// or rename must leave no temp entry behind.
func TestInstallSymlinkDoesNotPrecreateTempAndCleansUpOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		symlink func(target, linkPath string) error
		rename  func(oldpath, newpath string) error
	}{
		{
			name:    "symlink fails",
			symlink: func(target, linkPath string) error { return errTestInjected },
			rename:  os.Rename,
		},
		{
			name:    "rename fails",
			symlink: os.Symlink,
			rename:  func(oldpath, newpath string) error { return errTestInjected },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			createTempCalls := 0
			preexisting := false
			dest := t.TempDir()
			opts := durabilityOptions(t.TempDir(), dest)
			opts.FS = &install.FSOps{
				CreateTemp: func(dir, pattern string) (*os.File, error) {
					createTempCalls++
					return nil, errTestInjected
				},
				SyncFile:  func(f *os.File) error { return f.Sync() },
				CloseFile: func(f *os.File) error { return f.Close() },
				Rename:    tc.rename,
				SyncDir:   func(string) error { return nil },
				Symlink: func(target, linkPath string) error {
					if _, err := os.Lstat(linkPath); err == nil {
						preexisting = true
					}
					return tc.symlink(target, linkPath)
				},
				Remove:   os.Remove,
				MkdirAll: os.MkdirAll,
			}
			if err := install.Symlink(opts, "/usr/local/bin/aiboxd", "target"); err == nil {
				t.Fatal("Symlink succeeded with an injected failure")
			}
			if createTempCalls != 0 {
				t.Errorf("Symlink called CreateTemp %d times; it must not pre-create a temp file", createTempCalls)
			}
			if preexisting {
				t.Errorf("Symlink passed a link path that already existed; the temp name must be non-existent")
			}
			entries, err := os.ReadDir(filepath.Join(dest, "usr/local/bin"))
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			if len(entries) != 0 {
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Errorf("Symlink left temp entries behind: %v", names)
			}
		})
	}
}

// TestInstallSymlinkRetriesWhenTempNameExists: a colliding temp link name must
// retry with a fresh name rather than fail the install.
func TestInstallSymlinkRetriesWhenTempNameExists(t *testing.T) {
	attempts := 0
	dest := t.TempDir()
	opts := durabilityOptions(t.TempDir(), dest)
	opts.FS = &install.FSOps{
		CreateTemp: os.CreateTemp,
		SyncFile:   func(f *os.File) error { return f.Sync() },
		CloseFile:  func(f *os.File) error { return f.Close() },
		Rename:     os.Rename,
		SyncDir:    func(string) error { return nil },
		Symlink: func(target, linkPath string) error {
			attempts++
			if attempts == 1 {
				return &os.PathError{Op: "symlink", Path: linkPath, Err: os.ErrExist}
			}
			return os.Symlink(target, linkPath)
		},
		Remove:   os.Remove,
		MkdirAll: os.MkdirAll,
	}
	if err := install.Symlink(opts, "/usr/local/bin/aiboxd", "target"); err != nil {
		t.Fatalf("Symlink did not retry on an existing temp name: %v", err)
	}
	if attempts != 2 {
		t.Errorf("Symlink attempts = %d, want 2", attempts)
	}
	target, err := os.Readlink(filepath.Join(dest, "usr/local/bin/aiboxd"))
	if err != nil || target != "target" {
		t.Errorf("installed symlink = %q, %v; want target", target, err)
	}
}

// TestInstallLeavesNoTempFileOnWriteOrChmodFailure: temp-file write and chmod
// are routed through the seam, and either failure removes the temp file.
func TestInstallLeavesNoTempFileOnWriteOrChmodFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(*os.File, string) error
		chmod func(*os.File, os.FileMode) error
	}{
		{
			name:  "write fails",
			write: func(f *os.File, body string) error { return errTestInjected },
		},
		{
			name:  "chmod fails",
			chmod: func(f *os.File, mode os.FileMode) error { return errTestInjected },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			opts.FS = &install.FSOps{
				CreateTemp: os.CreateTemp,
				SyncFile:   func(f *os.File) error { return f.Sync() },
				CloseFile:  func(f *os.File) error { return f.Close() },
				Rename:     os.Rename,
				SyncDir:    func(string) error { return nil },
				Symlink:    os.Symlink,
				Remove:     os.Remove,
				MkdirAll:   os.MkdirAll,
				WriteFile:  tc.write,
				Chmod:      tc.chmod,
			}
			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code == 0 {
				t.Fatalf("install succeeded with an injected %s", tc.name)
			}
			err := filepath.WalkDir(dest, func(p string, d os.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				if !d.IsDir() && strings.HasPrefix(d.Name(), ".aiboxd-install-") {
					t.Errorf("a failed install left temp file %s behind", p)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walk %s: %v", dest, err)
			}
		})
	}
}
