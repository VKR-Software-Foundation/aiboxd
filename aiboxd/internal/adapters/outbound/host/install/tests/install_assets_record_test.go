package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

// This file pins that uninstall targets the assets prefix install ACTUALLY used,
// not the one a fresh probe would pick now.
//
// The defect: install asks whether the default /usr/share/aiboxd/assets is
// writable and, on a read-only /usr, falls back to <state-dir>/assets. Uninstall
// used to ask the same question again. If /usr's writability changed in between
// — an immutable image remounted, a staging run of the binary, a different
// user — the two answers differ, and uninstall then either leaves the real asset
// tree behind (the leak) or removes a path install never wrote.
//
// So install records the prefix it used, in the two places it already writes it:
// the installed unit's ExecStart (`-assets-dir=<path>`) and the generated
// config's `assets-dir` key. Uninstall reads THAT. A missing record (an older
// install, or a -destdir staging install with no unit) falls back to today's
// resolution, which is the read-only-host behaviour every other test here pins.

// writableFS is the inverse of readonlyFS: every path is writable. It stands in
// for the second run's host having a writable /usr (the fixed /usr, or a run
// from a context where access(2) succeeds).
func writableFS() *install.FSOps {
	return &install.FSOps{Writable: func(string) error { return nil }}
}

// installWithFallback installs with a read-only default asset root, so the
// installed record names the <state-dir>/assets fallback.
func installWithFallback(t *testing.T) (dest string, opts *install.Opts) {
	t.Helper()
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest = t.TempDir()
	opts = installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	return dest, opts
}

// assertAssetsGone fails for every planned asset that uninstall left behind
// under prefix.
func assertAssetsGone(t *testing.T, dest, prefix string) {
	t.Helper()
	for _, rel := range install.Assets {
		if _, err := os.Lstat(filepath.Join(dest, prefix, rel)); !os.IsNotExist(err) {
			t.Errorf("uninstall left %s/%s behind (%v); it removed from a prefix other than "+
				"the one install recorded", prefix, rel, err)
		}
	}
}

// TestUninstallUsesTheRecordedAssetsPrefixNotTheProbe pins the record for a
// STAGED install (DestDir set), where the unit is the record.
//
// The install happens while the default root is read-only, so the tree lands on
// the fallback. The uninstall runs with the seam now reporting the default root
// writable, which is what a changed /usr looks like to resolvedAssetsPrefix. It
// must still remove the assets from the recorded fallback.
//
// MUTATION: recomputing resolvedAssetsPrefix inside uninstallAssetsPrefix and
// ignoring the recorded unit value — red, because the removals go to the default
// root, which holds none of these assets, and the fallback tree survives.
func TestUninstallUsesTheRecordedAssetsPrefixNotTheProbe(t *testing.T) {
	dest, _ := installWithFallback(t)
	const fallback = "/var/lib/aiboxd/assets"

	uopts := uninstallOptions(dest)
	uopts.AssetsPrefix = install.InstalledAssetsDir
	uopts.FS = writableFS()
	var out, errb bytes.Buffer
	if code := install.Uninstall(uopts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	assertAssetsGone(t, dest, fallback)
}

// TestUninstallUsesTheRecordedPrefixFromACustomConfig pins the CONFIG as the
// record: a live install keeps an operator's existing config.toml untouched, so
// the `assets-dir` the generated one names is not always the tree install wrote.
// The unit's ExecStart is the half install always writes, so it must win.
//
// MUTATION: reading only the generated config and treating its assets-dir as the
// record — red, because the operator's config names a tree install never wrote
// and the removals go there while the real tree survives.
func TestUninstallUsesTheRecordedPrefixFromACustomConfig(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	const operatorTree = "/srv/operator-assets"
	if err := os.WriteFile(cfg, []byte("assets-dir = \""+operatorTree+"\"\n"), 0o644); err != nil {
		t.Fatalf("seed operator config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.AssetsPrefix = install.InstalledAssetsDir
	opts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	const fallback = "/var/lib/aiboxd/assets"
	if _, err := os.Lstat(filepath.Join(dest, fallback, install.Assets[0])); err != nil {
		t.Fatalf("install did not write the fallback tree this test needs: %v", err)
	}

	uopts := uninstallOptions(dest)
	uopts.AssetsPrefix = install.InstalledAssetsDir
	uopts.FS = writableFS()
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(uopts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	assertAssetsGone(t, dest, fallback)
	for _, rel := range install.Assets {
		if _, err := os.Lstat(filepath.Join(dest, operatorTree, rel)); err == nil {
			t.Errorf("uninstall removed %s/%s, which install never wrote; the record followed "+
				"the operator's config instead of the installed unit", operatorTree, rel)
		}
	}
}

// TestUninstallFallsBackToTheProbeWhenNoRecordExists keeps the old behaviour for
// an install that left no record, which is what an install predating the record
// looks like: there is no unit, and the config names nothing that a removal may
// trust, so the resolution has to be the same recompute as before.
//
// MUTATION: failing or removing nothing when no record is found — red, because
// the fallback tree would survive the uninstall instead of being removed.
func TestUninstallFallsBackToTheProbeWhenNoRecordExists(t *testing.T) {
	dest := t.TempDir()
	const fallback = "/var/lib/aiboxd/assets"
	for _, rel := range install.Assets {
		p := filepath.Join(dest, fallback, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("asset:"+rel), 0o755); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}

	uopts := uninstallOptions(dest)
	uopts.AssetsPrefix = install.InstalledAssetsDir
	uopts.FS = readonlyFS(filepath.Join(dest, install.InstalledAssetsDir))
	var out, errb bytes.Buffer
	if code := install.Uninstall(uopts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	assertAssetsGone(t, dest, fallback)
}

// TestUninstallRefusesAnUnsafeRecordedPrefix: a record is a file's contents, so
// it is a value an attacker who can write the unit controls. A `..` segment or a
// relative path in the record must be refused rather than fed to a removal.
//
// MUTATION: dropping the rec.err propagation in validateUninstallPaths, so an
// unusable record falls through to the reported value — red, because the failure
// no longer names the record (and the removals are then built from it).
//
// Removing validatePath alone is a DIFFERENT mutation and does not move the exit
// status: the record is still returned, Uninstall rewrites the prefix,
// filepath.Join cleans the `..` away, and a layout check catches the path a second
// time, so a test that only asks "did it fail?" passes while the removal target
// has moved somewhere the record never named. That is why the assertion below is
// on the failure CLASS: the exit status must be the refusal's ExitFail, the
// RECORD must be named as the cause, no removal may have been attempted, and a
// file under the prefix must be untouched. A sentinel-and-continue guard, or one
// that failed only later at a removal, cannot satisfy this.
func TestUninstallRefusesAnUnsafeRecordedPrefix(t *testing.T) {
	for _, recorded := range []string{
		"/var/lib/aiboxd/assets/../../../etc",
		"relative/assets",
	} {
		t.Run(recorded, func(t *testing.T) {
			stage := t.TempDir()
			unit := filepath.Join(stage, "usr/local/lib/systemd/system/aiboxd.service")
			if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
				t.Fatalf("mkdir unit dir: %v", err)
			}
			body := "[Service]\nExecStart=/usr/local/bin/aiboxd -config /etc/aiboxd/config.toml run -assets-dir=" + recorded + "\n"
			if err := os.WriteFile(unit, []byte(body), 0o644); err != nil {
				t.Fatalf("seed unit: %v", err)
			}
			// A tree the record's `..` would reach, so a removal that went ahead
			// is visible rather than vacuously absent.
			etc := filepath.Join(stage, "etc")
			if err := os.MkdirAll(etc, 0o755); err != nil {
				t.Fatalf("mkdir etc: %v", err)
			}
			const canary = "must-survive"
			canaryPath := filepath.Join(etc, canary)
			if err := os.WriteFile(canaryPath, []byte(canary), 0o644); err != nil {
				t.Fatalf("seed canary: %v", err)
			}

			uopts := uninstallOptions(stage)
			var out, errb bytes.Buffer
			if code := install.Uninstall(uopts, &out, &errb); code != install.ExitFail {
				t.Fatalf("uninstall exited %d, want %d for a unit recording %q\n%s%s",
					code, install.ExitFail, recorded, out.String(), errb.String())
			}
			if !strings.Contains(errb.String(), "assets prefix recorded in") {
				t.Errorf("refusal does not name the recorded prefix as the cause:\n%s", errb.String())
			}
			// A refusal happens BEFORE any removal: a report of "removing the
			// files", or of a failed removal, is a different failure class.
			if strings.Contains(out.String(), "removing the files") ||
				strings.Contains(errb.String(), "remove ") {
				t.Errorf("uninstall started removing after an unusable record; the record must be "+
					"refused before any removal:\nstdout:\n%s\nstderr:\n%s", out.String(), errb.String())
			}
			if got, err := os.ReadFile(canaryPath); err != nil || string(got) != canary {
				t.Errorf("uninstall removed a file under the recorded prefix despite refusing it: "+
					"%v/%q; a refusal must not have touched the tree", err, got)
			}
		})
	}
}
