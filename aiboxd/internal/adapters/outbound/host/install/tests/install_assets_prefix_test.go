package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

// This file pins the default-asset-prefix fallback: on a host whose /usr is
// read-only (rpm-ostree), `aiboxd install` with no path flags must still
// succeed by putting the asset tree under the daemon's state directory, and
// the unit, config and copied tree must all name the same path. A custom
// unwritable destination is refused before any write, and an existing config
// that still names the old default is updated surgically while every other
// line stays untouched.

// readonlyFS returns a seam whose Writable fails for the given paths and their
// descendants with EROFS, while leaving every other path writable.
func readonlyFS(paths ...string) *install.FSOps {
	return &install.FSOps{
		Writable: func(p string) error {
			for _, blocked := range paths {
				if p == blocked || strings.HasPrefix(p, blocked+string(filepath.Separator)) {
					return &os.PathError{Op: "access", Path: p, Err: syscall.EROFS}
				}
			}
			return nil
		},
	}
}

func TestInstallDefaultAssetsPrefixFallsBackWhenReadOnly(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s",
			code, install.ExitOK, out.String(), errb.String())
	}

	const fallback = "/var/lib/aiboxd/assets"
	unit := string(readFile(t, filepath.Join(dest, "usr/local/lib/systemd/system/aiboxd.service")))
	if !strings.Contains(unit, "-assets-dir="+fallback) {
		t.Errorf("unit ExecStart does not name the fallback asset root %s:\n%s", fallback, unit)
	}
	if strings.Contains(unit, "-assets-dir="+install.InstalledAssetsDir) {
		t.Errorf("unit still names the unwritable default asset root %s:\n%s", install.InstalledAssetsDir, unit)
	}
	for _, rel := range []string{"etc/aiboxd/config.toml.example", "etc/aiboxd/config.toml"} {
		body := string(readFile(t, filepath.Join(dest, rel)))
		if !strings.Contains(body, `assets-dir = "`+fallback+`"`) {
			t.Errorf("%s does not name the fallback asset root %s:\n%s", rel, fallback, body)
		}
	}
	for _, rel := range install.Assets {
		if _, err := os.Lstat(filepath.Join(dest, fallback, rel)); err != nil {
			t.Errorf("fallback asset tree is missing %s: %v", rel, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dest, install.InstalledAssetsDir)); !os.IsNotExist(err) {
		t.Errorf("install wrote into the read-only default asset root: %v", err)
	}
}

func TestInstallCustomUnwritableAssetsPrefixFailsBeforeWriting(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = "/opt/aiboxd/assets"
	blocked := filepath.Join(dest, opts.AssetsPrefix)
	opts.FS = readonlyFS(blocked)

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s",
			code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	if !strings.Contains(msg, blocked) || !strings.Contains(msg, "not writable") {
		t.Errorf("failure does not name the unwritable custom asset root %s:\n%s", blocked, msg)
	}
	requireEmptyDir(t, dest)
}

func TestInstallUnwritableDestinationFailsBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		rel  string
	}{
		{name: "bin directory", rel: "usr/local/bin"},
		{name: "unit directory", rel: "usr/local/lib/systemd/system"},
		{name: "config directory", rel: "etc/aiboxd"},
		{name: "state directory", rel: "var/lib/aiboxd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			blocked := filepath.Join(dest, tc.rel)
			opts.FS = readonlyFS(blocked)

			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s",
					code, install.ExitFail, out.String(), errb.String())
			}
			msg := errb.String()
			if !strings.Contains(msg, blocked) || !strings.Contains(msg, "not writable") {
				t.Errorf("failure does not name the unwritable destination %s:\n%s", blocked, msg)
			}
			requireEmptyDir(t, dest)
		})
	}
}

func TestInstallExistingConfigDefaultAssetsDirRewrittenToFallback(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	existing := "# operator comment\nbackend = \"real\"\nassets-dir=\"" + install.InstalledAssetsDir + "\"\nhttp = \"127.0.0.1:9999\"\n"
	if err := os.WriteFile(cfg, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s",
			code, install.ExitOK, out.String(), errb.String())
	}
	const fallback = "/var/lib/aiboxd/assets"
	got := string(readFile(t, cfg))
	for _, want := range []string{"# operator comment", `backend = "real"`, `http = "127.0.0.1:9999"`, `"` + fallback + `"`} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten config lost %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, install.InstalledAssetsDir) {
		t.Errorf("rewritten config still names the unwritable default asset root:\n%s", got)
	}
	unit := string(readFile(t, filepath.Join(dest, "usr/local/lib/systemd/system/aiboxd.service")))
	if !strings.Contains(unit, "-assets-dir="+fallback) {
		t.Errorf("unit does not name the fallback asset root %s:\n%s", fallback, unit)
	}
	for _, rel := range install.Assets {
		if _, err := os.Lstat(filepath.Join(dest, fallback, rel)); err != nil {
			t.Errorf("fallback asset tree is missing %s: %v", rel, err)
		}
	}
}

// TestInstallExistingConfigMatchesPreviouslyRecordedAssetsPrefix pins M8: an
// existing config naming the tree an earlier install recorded (the fallback,
// recorded in the unit's ExecStart) is updated when this install relocates the
// assets back to the default root.
func TestInstallExistingConfigMatchesPreviouslyRecordedAssetsPrefix(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	const oldPrefix = "/var/lib/aiboxd/assets"
	unitPath := filepath.Join(dest, "usr/local/lib/systemd/system/aiboxd.service")
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		t.Fatalf("mkdir unit dir: %v", err)
	}
	unit := "[Service]\nExecStart=/usr/local/bin/aiboxd -config /etc/aiboxd/config.toml run -assets-dir=" + oldPrefix + "\n"
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		t.Fatalf("seed old unit: %v", err)
	}
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	if err := os.WriteFile(cfg, []byte("assets-dir = \""+oldPrefix+"\"\n"), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = writableFS()

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	want := "firewall-backend = \"auto\"\nassets-dir = \"" + install.InstalledAssetsDir + "\"\n"
	if got := string(readFile(t, cfg)); got != want {
		t.Errorf("config.toml = %q, want %q", got, want)
	}
}

func TestInstallExistingConfigRewritesAssetsDirAndBackendTogether(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	existing := "# operator comment\nbackend = \"fake\"\nassets-dir=\"" + install.InstalledAssetsDir + "\"\nhttp = \"127.0.0.1:9999\"\n"
	if err := os.WriteFile(cfg, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.Backend = "real"
	opts.BackendSet = true
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s",
			code, install.ExitOK, out.String(), errb.String())
	}
	const fallback = "/var/lib/aiboxd/assets"
	const want = "firewall-backend = \"auto\"\n# operator comment\nbackend = \"real\"\nassets-dir=\"" + fallback + "\"\nhttp = \"127.0.0.1:9999\"\n"
	if got := string(readFile(t, cfg)); got != want {
		t.Errorf("config.toml = %q, want %q", got, want)
	}
}

// What install must not do is rewrite a value it did not put there: assets-dir is
// untouched because the custom value matches neither the old default nor the
// fallback, and http is untouched because install never writes it. The
// firewall-backend LINE IS ADDED, and that is correct rather than a rewrite — the
// file predates the key, detection is the only source for it, and a fresh install
// writes the same line. The exact (empty-string) value is pinned by
// TestInstallWritesTheDetectedFirewallBackend.
func TestInstallExistingCustomConfigIsPreserved(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	existing := "# custom\nassets-dir = \"/srv/my-assets\"\nhttp = \"127.0.0.1:9999\"\n"
	if err := os.WriteFile(cfg, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\nstdout:\n%s\nstderr:\n%s",
			code, install.ExitOK, out.String(), errb.String())
	}
	const inserted = `firewall-backend = "auto"`
	got := string(readFile(t, cfg))
	if want := inserted + "\n" + existing; got != want {
		t.Errorf("install rewrote a custom config:\ngot:\n%s\nwant:\n%s\nThe only added line is the "+
			"firewall-backend detection; every operator line must survive verbatim", got, want)
	}
}

func TestInstallDefaultAssetsPrefixFallbackIsIdempotent(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("first install exited %d\n%s%s", code, out.String(), errb.String())
	}
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	first := string(readFile(t, cfg))
	out.Reset()
	errb.Reset()
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("second install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if second := string(readFile(t, cfg)); second != first {
		t.Errorf("second install changed config.toml:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
	const fallback = "/var/lib/aiboxd/assets"
	for _, rel := range install.Assets {
		if _, err := os.Lstat(filepath.Join(dest, fallback, rel)); err != nil {
			t.Errorf("second install lost %s: %v", rel, err)
		}
	}
}

func TestUninstallResolvesFallbackAssetsPrefix(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	const fallback = "/var/lib/aiboxd/assets"
	uopts := uninstallOptions(dest)
	uopts.AssetsPrefix = install.InstalledAssetsDir
	uopts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(uopts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	for _, rel := range install.Assets {
		if _, err := os.Lstat(filepath.Join(dest, fallback, rel)); !os.IsNotExist(err) {
			t.Errorf("uninstall left fallback asset %s behind: %v", rel, err)
		}
	}
}
