package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/contrib"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/adapters/outbound/host/install"
)

// This file pins `aiboxd install`, the Go half of what `make install` used to do
// in shell.
//
// WHY IT MOVED. The target installed a unit whose ExecStart has to be an ABSOLUTE
// path, substituted into a template; it built a config example; it copied exactly
// five assets and re-created one symlink. Every one of those steps was a promise
// the binary now has to keep itself, so that an operator with the binary and no
// node, npm or make gets the same tree.
//
// EVERY TEST INSTALLS INTO A DESTDIR UNDER t.TempDir(). Nothing here touches
// /usr/local, /etc or /usr/share: a test that ever did would be the incident the
// provisioner's own TestMain exists to prevent, one directory up.
//
// The asset tree is seeded from install.Assets rather than hand-written, so the
// five files the test expects and the five the installer copies cannot drift apart.

// installOptions returns the options an install uses for a staging DESTDIR,
// pointed at a seeded asset tree.
//
// LookPath is PINNED to "neither frontend installed" so the write is
// deterministic on every machine and every assertion below can spell the exact
// config.toml bytes: with the real exec.LookPath, a developer box and a CI box
// would write different firewall-backend values. A test that cares about
// detection sets its own seam.
func installOptions(assetsDir, destdir string) *install.Opts {
	return &install.Opts{
		Prefix:       "/usr/local",
		DestDir:      destdir,
		AssetsPrefix: "/usr/share/aiboxd/assets",
		AssetsDir:    assetsDir,
		UnitDir:      "/usr/local/lib/systemd/system",
		ConfigDir:    "/etc/aiboxd",
		LookPath:     noFirewallFrontend,
	}
}

// readFile is one file's bytes, failing the test rather than returning an error
// the caller would have to invent a message for.
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// uninstallOptions is the same layout, as the destdir an uninstall removes from.
func uninstallOptions(destdir string) *install.Opts {
	opts := install.DefaultOpts()
	opts.DestDir = destdir
	return opts
}

// seedInstallAssets writes the five installed outputs into a temp asset root,
// with the container names a real fetch produces. It returns the root.
//
// vmlinux.container is a SYMLINK to vmlinux-6.18.62-211, exactly as the fetch
// creates it: the installer must preserve the link, not dereference it into a
// second copy of a kernel.
func seedInstallAssets(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, rel := range install.Assets {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if strings.HasSuffix(rel, "vmlinux.container") {
			target := "vmlinux-6.18.62-211"
			if err := os.Symlink(target, p); err != nil {
				t.Fatalf("symlink %s: %v", rel, err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte("asset:"+rel), 0o755); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root
}

// TestInstallRefusesBeforeWritingWhenAssetsAreMissing is the loud-failure
// contract: a unit installed beside no assets is a service that cannot start, so
// the install must stop BEFORE it writes a single file.
//
// Mutation that makes it red: checking the tree after the first install(1) call,
// which leaves a half-installed tree behind on failure.
func TestInstallRefusesBeforeWritingWhenAssetsAreMissing(t *testing.T) {
	assets := t.TempDir() // empty: nothing seeded
	dest := t.TempDir()
	opts := installOptions(assets, dest)

	var out, errb bytes.Buffer
	code := install.Run(opts, &out, &errb)
	if code == 0 {
		t.Fatalf("install succeeded with an empty asset tree\n%s", out.String())
	}
	if !strings.Contains(errb.String(), "MISSING") {
		t.Errorf("the failure does not name what is missing:\n%s", errb.String())
	}
	// Nothing was written: the bin dir does not exist.
	if _, err := os.Stat(filepath.Join(dest, "usr", "local", "bin")); err == nil {
		t.Errorf("install wrote %s/usr/local/bin despite refusing", dest)
	}
}

// TestInstallRefusesBeforeWritingWhenKernelLinkDangles: a dangling kernel
// symlink passes Lstat, so the old preflight let the install copy the binary,
// unit and config before discovering it. The link must be resolved BEFORE the
// first write.
//
// MUTATION: check only Lstat in preflight -> red, because the bin dir exists.
func TestInstallRefusesBeforeWritingWhenKernelLinkDangles(t *testing.T) {
	assets := seedInstallAssets(t)
	link := filepath.Join(assets, "kata/root/opt/kata/share/kata-containers/vmlinux.container")
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove seeded link: %v", err)
	}
	if err := os.Symlink("vmlinux-does-not-exist", link); err != nil {
		t.Fatalf("seed dangling link: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	code := install.Run(opts, &out, &errb)
	if code == 0 {
		t.Fatalf("install succeeded with a dangling kernel link\n%s", out.String())
	}
	if !strings.Contains(errb.String(), "MISSING") && !strings.Contains(errb.String(), "dangling") {
		t.Errorf("the failure does not name the dangling kernel link:\n%s", errb.String())
	}
	if _, err := os.Stat(filepath.Join(dest, "usr", "local", "bin")); err == nil {
		t.Errorf("install wrote %s/usr/local/bin despite the dangling kernel link", dest)
	}
}

// TestInstallAssetsAgreeWithTheFetchPlan: install.Assets and fetch.Plan are two
// views of the same five outputs; they must not drift apart.
func TestInstallAssetsAgreeWithTheFetchPlan(t *testing.T) {
	plan := fetch.Plan("")
	if len(install.Assets) != len(plan) {
		t.Fatalf("install.Assets has %d entries, fetch.Plan has %d", len(install.Assets), len(plan))
	}
	for i, a := range plan {
		want := filepath.ToSlash(a.Path)
		if install.Assets[i] != want {
			t.Errorf("install.Assets[%d] = %q, fetch.Plan path = %q", i, install.Assets[i], want)
		}
	}
}

// TestInstallWritesExactlyThePlannedFiles: the five assets, the binary, the unit
// and the config example — and nothing else.
func TestInstallWritesExactlyThePlannedFiles(t *testing.T) {
	assets := seedInstallAssets(t)
	// A stand-in binary so the installer has something to copy into DESTDIR.
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}

	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	want := []string{
		"usr/local/bin/aiboxd",
		"usr/local/lib/systemd/system/aiboxd.service",
		"etc/aiboxd/config.toml.example",
		"etc/aiboxd/config.toml",
	}
	for _, rel := range install.Assets {
		want = append(want, filepath.Join("usr/share/aiboxd/assets", rel))
	}
	for _, rel := range want {
		if _, err := os.Lstat(filepath.Join(dest, rel)); err != nil {
			t.Errorf("install did not write %s: %v", rel, err)
		}
	}
}

// TestInstallSubstitutesAnAbsoluteExecStart: the unit template carries a
// <BINARY> placeholder, and the installed unit must carry the absolute binary
// path in its place — a relative one is a unit that cannot start under systemd.
//
// MUTATION: substitute the prefix instead of the full binary path and the
// template's own "/aiboxd" suffix doubles it into ".../bin/aiboxd/aiboxd"; the
// second assertion reds.
func TestInstallSubstitutesAnAbsoluteExecStart(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	unit := string(readFile(t, filepath.Join(dest, "usr/local/lib/systemd/system/aiboxd.service")))
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if strings.Contains(unit, placeholder) {
			t.Fatalf("the installed unit still has %s:\n%s", placeholder, unit)
		}
	}
	if !strings.Contains(unit, "ExecStart=/usr/local/bin/aiboxd ") {
		t.Errorf("the installed unit's ExecStart is not the absolute binary path:\n%s", unit)
	}
	// The doubled-path regression, pinned by name: a prefix-substituted template
	// whose own suffix survives reads ".../bin/aiboxd/aiboxd".
	if strings.Contains(unit, "/aiboxd/aiboxd") {
		t.Errorf("the installed ExecStart doubles the binary name:\n%s", unit)
	}
}

// TestInstallPreservesTheKernelSymlink: vmlinux.container must be installed as a
// symlink to the same target, not as a copy, because the daemon's -kernel default
// points at it and a second kernel copy would silently shadow the pinned one.
func TestInstallPreservesTheKernelSymlink(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	link := filepath.Join(dest, "usr/share/aiboxd/assets/kata/root/opt/kata/share/kata-containers/vmlinux.container")
	fi, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("stat installed symlink: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("installed vmlinux.container is not a symlink (mode %v)", fi.Mode())
	}
	if target, err := os.Readlink(link); err != nil || target != "vmlinux-6.18.62-211" {
		t.Errorf("symlink target = %q, %v; want vmlinux-6.18.62-211", target, err)
	}
}

// TestInstallIsIdempotent: running it twice leaves the same tree and still exits
// 0. A package manager re-runs postinst on upgrade; a second install that failed
// would make an upgrade look like a broken package.
func TestInstallIsIdempotent(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	for i := 0; i < 2; i++ {
		var out, errb bytes.Buffer
		if code := install.Run(opts, &out, &errb); code != 0 {
			t.Fatalf("install #%d exited %d\n%s%s", i+1, code, out.String(), errb.String())
		}
	}
	unit := string(readFile(t, filepath.Join(dest, "usr/local/lib/systemd/system/aiboxd.service")))
	if strings.Count(unit, "ExecStart=") != 1 {
		t.Errorf("a second install appended to the unit:\n%s", unit)
	}
}

// TestUninstallRemovesExactlyWhatInstallWrote: the counterpart, and it must not
// remove the asset ROOT (an operator's own tree may live there).
func TestUninstallRemovesExactlyWhatInstallWrote(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	out.Reset()
	errb.Reset()
	if code := install.Uninstall(uninstallOptions(dest), &out, &errb); code != 0 {
		t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}

	gone := []string{"usr/local/bin/aiboxd", "usr/local/lib/systemd/system/aiboxd.service",
		"etc/aiboxd/config.toml.example"}
	for _, rel := range install.Assets {
		gone = append(gone, filepath.Join("usr/share/aiboxd/assets", rel))
	}
	for _, rel := range gone {
		if _, err := os.Lstat(filepath.Join(dest, rel)); err == nil {
			t.Errorf("uninstall left %s behind", rel)
		}
	}
	// The asset root itself survives.
	if _, err := os.Stat(filepath.Join(dest, "usr/share/aiboxd/assets")); err != nil {
		t.Errorf("uninstall removed the asset root directory: %v", err)
	}
	// The real config is state and must survive uninstall.
	if _, err := os.Stat(filepath.Join(dest, "etc/aiboxd/config.toml")); err != nil {
		t.Errorf("uninstall removed the operator's config.toml: %v", err)
	}
}

// TestInstallWritesRealConfigTomlWhenAbsent: the unit starts with -config
// <configdir>/config.toml, so an install must put a runnable config there on
// first install rather than only an example the operator has to copy.
func TestInstallWritesRealConfigTomlWhenAbsent(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	fi, err := os.Stat(cfg)
	if err != nil {
		t.Fatalf("install did not write %s: %v", cfg, err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("config.toml mode = %04o, want 0644", fi.Mode().Perm())
	}
	got := string(readFile(t, cfg))
	want := install.ConfigExample("/usr/share/aiboxd/assets")
	if got != want {
		t.Errorf("config.toml body differs from ConfigExample:\n got: %q\nwant: %q", got, want)
	}
}

// TestInstallConfigUsesConfiguredStateDirAndLogFile: the generated config names
// the state directory and log file the options carry, so a relocated install
// writes a config that agrees with -purge.
func TestInstallConfigUsesConfiguredStateDirAndLogFile(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.StateDir = "/srv/aiboxd-state"
	opts.LogFile = "/var/log/aiboxd-custom.log"

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	got := string(readFile(t, filepath.Join(dest, "etc/aiboxd/config.toml")))
	for _, want := range []string{
		`file = "/var/log/aiboxd-custom.log"`,
		`token-file = "/srv/aiboxd-state/token"`,
		`chroot-base = "/srv/aiboxd-state/jail"`,
		`cache-dir = "/srv/aiboxd-state/cache"`,
	} {
		if !strings.Contains(got, "\n"+want+"\n") {
			t.Errorf("config.toml does not carry the active line %q:\n%s", want, got)
		}
	}
	for _, forbidden := range []string{"/var/lib/aiboxd", "/var/log/aiboxd.log"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("config.toml still names default path %q:\n%s", forbidden, got)
		}
	}
}

// TestInstallConfigWithCustomStateAndLogPassesDaemonValidation runs the
// generated config through the daemon's own validator: the active state keys
// must be accepted, and must actually relocate the token, jail and cache paths.
func TestInstallConfigWithCustomStateAndLogPassesDaemonValidation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateDir string
		logFile  string
		wantTok  string
		wantJail string
		wantLog  string
	}{
		{
			name:     "defaults",
			wantTok:  "/var/lib/aiboxd/token",
			wantJail: "/var/lib/aiboxd/jail",
			wantLog:  "/var/log/aiboxd.log",
		},
		{
			name:     "custom",
			stateDir: "/srv/aiboxd-state",
			logFile:  "/var/log/aiboxd-custom.log",
			wantTok:  "/srv/aiboxd-state/token",
			wantJail: "/srv/aiboxd-state/jail",
			wantLog:  "/var/log/aiboxd-custom.log",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			if tc.stateDir != "" {
				opts.StateDir = tc.stateDir
			}
			if tc.logFile != "" {
				opts.LogFile = tc.logFile
			}
			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != 0 {
				t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
			}
			cfgPath := filepath.Join(dest, "etc/aiboxd/config.toml")
			parsed, root, _, err := options.ResolveConfigFile(cfgPath)
			if err != nil {
				t.Fatalf("daemon config validation rejected the generated config: %v\n%s", err, readFile(t, cfgPath))
			}
			if got := parsed.TokenPath(); got != tc.wantTok {
				t.Errorf("token path = %q, want %q", got, tc.wantTok)
			}
			if got := parsed.ChrootBase(); got != tc.wantJail {
				t.Errorf("chroot-base = %q, want %q", got, tc.wantJail)
			}
			if got := root.LogFile(); got != tc.wantLog {
				t.Errorf("[log] file = %q, want %q", got, tc.wantLog)
			}
		})
	}
}

// TestInstallRejectsInvalidStateAndLogPaths: relative, ".." and root paths are
// refused before any write.
func TestInstallRejectsInvalidStateAndLogPaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateDir string
		logFile  string
		want     string
	}{
		{"relative state dir", "relative/state", "", "absolute"},
		{"relative log file", "", "relative.log", "absolute"},
		{"state dir with dotdot", "/srv/aiboxd/../escape", "", ".."},
		{"log file with dotdot", "", "/var/log/../escape.log", ".."},
		{"root state dir", "/", "", "root"},
		{"root log file", "", "/", "root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			if tc.stateDir != "" {
				opts.StateDir = tc.stateDir
			}
			if tc.logFile != "" {
				opts.LogFile = tc.logFile
			}
			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("install exited %d, want %d\n%s", code, install.ExitFail, errb.String())
			}
			if !strings.Contains(errb.String(), tc.want) {
				t.Errorf("stderr = %q, want it to mention %q", errb.String(), tc.want)
			}
			requireEmptyDir(t, dest)
		})
	}
}

// TestInstallRejectsUnsafeConfigPathValues: quotes, backslashes and control
// characters cannot be written raw into a TOML basic string, so they are refused
// before any write.
func TestInstallRejectsUnsafeConfigPathValues(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateDir string
		logFile  string
		want     string
	}{
		{"log quote", "", `/var/log/aiboxd"x.log`, "log file"},
		{"log newline", "", "/var/log/aiboxd\n[evil]", "log file"},
		{"log backslash", "", `/var/log/aiboxd\x.log`, "log file"},
		{"state quote", `/srv/aiboxd"x`, "", "state directory"},
		{"state newline", "/srv/aiboxd\n[evil]", "", "state directory"},
		{"state backslash", `/srv/aiboxd\x`, "", "state directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			if tc.stateDir != "" {
				opts.StateDir = tc.stateDir
			}
			if tc.logFile != "" {
				opts.LogFile = tc.logFile
			}
			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("install exited %d, want %d\n%s", code, install.ExitFail, errb.String())
			}
			if !strings.Contains(errb.String(), tc.want) {
				t.Errorf("stderr = %q, want it to mention %q", errb.String(), tc.want)
			}
			requireEmptyDir(t, dest)
		})
	}
}

// TestInstallPreservesExistingConfigToml: on upgrade or reinstall an operator's
// config is never overwritten, while the example is refreshed.
func TestInstallPreservesExistingConfigToml(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	const operator = "# operator-owned config\nbackend = \"real\"\n"
	if err := os.WriteFile(cfg, []byte(operator), 0o640); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	// The ONLY permitted addition is the detected firewall backend, on a file
	// that predates the key; the operator's own lines stay verbatim and a second
	// install does not duplicate the key.
	want := "firewall-backend = \"auto\"\n" + operator
	if got := string(readFile(t, cfg)); got != want {
		t.Errorf("install overwrote an existing config.toml:\ngot:\n%s\nwant:\n%s", got, want)
	}
	if fi, err := os.Stat(cfg); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("install changed the existing config.toml mode: %v, %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "etc/aiboxd/config.toml.example")); err != nil {
		t.Errorf("install did not write config.toml.example: %v", err)
	}
}

// TestInstallDerivesUnitDirFromPrefixWhenUnset: -unitdir is optional; when it
// is not given the unit goes under <prefix>/lib/systemd/system, matching the
// Makefile's UNITDIR default. A prefix change must move the unit with it.
func TestInstallDerivesUnitDirFromPrefixWhenUnset(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.Prefix = "/usr"
	opts.UnitDir = ""
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	unitPath := filepath.Join(dest, "usr/lib/systemd/system/aiboxd.service")
	unit := string(readFile(t, unitPath))
	if !strings.Contains(unit, "ExecStart=/usr/bin/aiboxd ") {
		t.Errorf("unit ExecStart does not name the /usr prefix:\n%s", unit)
	}
	if _, err := os.Lstat(filepath.Join(dest, "aiboxd.service")); err == nil {
		t.Error("install wrote aiboxd.service at the destination root instead of deriving it from Prefix")
	}

	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != 0 {
		t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	if _, err := os.Lstat(unitPath); err == nil {
		t.Error("uninstall did not remove the derived unit path")
	}
}

// TestInstallUsesEmbeddedUnitTemplate: the unit template ships inside the
// binary, so install works from an installed binary with no checkout.
func TestInstallUsesEmbeddedUnitTemplate(t *testing.T) {
	if !strings.Contains(contrib.ServiceUnit, "<BINARY>") ||
		!strings.Contains(contrib.ServiceUnit, "<CONFIG_PATH>") ||
		!strings.Contains(contrib.ServiceUnit, "<ASSETS_DIR>") {
		t.Fatalf("embedded service template is missing its install placeholders:\n%s", contrib.ServiceUnit)
	}
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	got := string(readFile(t, filepath.Join(dest, "usr/local/lib/systemd/system/aiboxd.service")))
	if !strings.Contains(got, "ExecReload=/bin/kill -HUP $MAINPID") {
		t.Errorf("installed unit from the embedded template has no ExecReload:\n%s", got)
	}
	want := strings.NewReplacer(
		"<BINARY>", "/usr/local/bin/aiboxd",
		"<CONFIG_PATH>", "/etc/aiboxd/config.toml",
		"<ASSETS_DIR>", "/usr/share/aiboxd/assets",
	).Replace(contrib.ServiceUnit)
	if got != want {
		t.Errorf("installed unit does not match the embedded template with placeholders substituted")
	}
}

// TestUninstallDoesNotClaimHardcodedKeptPaths: the kept-state line must name the
// config path derived from the options and must not assert /var/lib/aiboxd or
// /var/log/aiboxd.log when the options do not imply them.
func TestUninstallDoesNotClaimHardcodedKeptPaths(t *testing.T) {
	opts := install.DefaultOpts()
	opts.DestDir = t.TempDir()
	opts.ConfigDir = "/srv/aiboxd-conf"

	var out, errb bytes.Buffer
	if code := install.Uninstall(opts, &out, &errb); code != 0 {
		t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	msg := out.String()
	if !strings.Contains(msg, "/srv/aiboxd-conf/config.toml") {
		t.Errorf("uninstall does not name the derived config path:\n%s", msg)
	}
	if strings.Contains(msg, "/var/lib/aiboxd") || strings.Contains(msg, "/var/log/aiboxd.log") {
		t.Errorf("uninstall claims hardcoded kept paths the options do not imply:\n%s", msg)
	}
}

// TestUninstallPurgeRemovesConfigStateAndLog: -purge is the opt-in that removes
// what plain uninstall keeps on purpose: config.toml, the daemon state tree and
// the log. The asset root and anything else an operator put there still survive,
// and parent directories are not removed.
func TestUninstallPurgeRemovesConfigStateAndLog(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	for _, rel := range []string{
		"var/lib/aiboxd/token",
		"var/lib/aiboxd/jail/rootfs.img",
		"var/lib/aiboxd/cache/p1.erofs",
	} {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("state"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}
	logPath := filepath.Join(dest, "var/log/aiboxd.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatalf("mkdir log: %v", err)
	}
	if err := os.WriteFile(logPath, []byte("log\n"), 0o644); err != nil {
		t.Fatalf("seed log: %v", err)
	}
	sentinel := filepath.Join(dest, "usr/share/aiboxd/assets/operator-sentinel")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatalf("seed sentinel: %v", err)
	}

	purgeOpts := uninstallOptions(dest)
	purgeOpts.Purge = true
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(purgeOpts, &out, &errb); code != 0 {
		t.Fatalf("uninstall -purge exited %d\n%s%s", code, out.String(), errb.String())
	}

	gone := []string{
		"usr/local/bin/aiboxd",
		"usr/local/lib/systemd/system/aiboxd.service",
		"etc/aiboxd/config.toml.example",
		"etc/aiboxd/config.toml",
		"var/lib/aiboxd",
		"var/log/aiboxd.log",
	}
	for _, rel := range install.Assets {
		gone = append(gone, filepath.Join("usr/share/aiboxd/assets", rel))
	}
	for _, rel := range gone {
		if _, err := os.Lstat(filepath.Join(dest, rel)); err == nil {
			t.Errorf("uninstall -purge left %s behind", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "usr/share/aiboxd/assets")); err != nil {
		t.Errorf("uninstall -purge removed the asset root directory: %v", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("uninstall -purge removed an operator file in the asset root: %v", err)
	}
	if strings.Contains(out.String(), "kept on purpose") {
		t.Errorf("uninstall -purge still claims to keep config/state/log:\n%s", out.String())
	}
	for _, rel := range []string{"etc/aiboxd", "var/lib", "var/log"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Errorf("uninstall -purge removed parent directory %s: %v", rel, err)
		}
	}

	out.Reset()
	errb.Reset()
	if code := install.Uninstall(purgeOpts, &out, &errb); code != 0 {
		t.Fatalf("second uninstall -purge exited %d\n%s%s", code, out.String(), errb.String())
	}
}

// TestUninstallPurgeUsesConfiguredStateDirAndLogFile: -purge removes the state
// directory and log file the options name, not the hardcoded defaults. Files at
// the default paths staged under the same DESTDIR survive.
func TestUninstallPurgeUsesConfiguredStateDirAndLogFile(t *testing.T) {
	dest := t.TempDir()
	custom := []string{
		"srv/aiboxd-state/token",
		"srv/aiboxd-state/jail/rootfs.img",
		"var/log/aiboxd-custom.log",
	}
	for _, rel := range custom {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("custom"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}
	defaults := []string{
		"var/lib/aiboxd/token",
		"var/log/aiboxd.log",
	}
	for _, rel := range defaults {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("default"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}

	opts := uninstallOptions(dest)
	opts.Purge = true
	opts.StateDir = "/srv/aiboxd-state"
	opts.LogFile = "/var/log/aiboxd-custom.log"

	var out, errb bytes.Buffer
	if code := install.Uninstall(opts, &out, &errb); code != 0 {
		t.Fatalf("uninstall -purge exited %d\n%s%s", code, out.String(), errb.String())
	}
	for _, rel := range custom {
		if _, err := os.Lstat(filepath.Join(dest, rel)); err == nil {
			t.Errorf("uninstall -purge left configured %s behind", rel)
		}
	}
	if _, err := os.Lstat(filepath.Join(dest, "srv/aiboxd-state")); err == nil {
		t.Errorf("uninstall -purge left the configured state directory behind")
	}
	for _, rel := range defaults {
		if got := string(readFile(t, filepath.Join(dest, rel))); got != "default" {
			t.Errorf("uninstall -purge changed default path %s: %q", rel, got)
		}
	}
}

// TestUninstallPurgeRefusesPathEscape: an uninstall whose purge paths are
// relative, contain "..", name the root or try to escape DESTDIR must fail
// before removing anything, leaving staged files and an outside sentinel intact.
func TestUninstallPurgeRefusesPathEscape(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stateDir  string
		logFile   string
		configDir string
		sentinel  string
		want      string
	}{
		{"relative state dir", "relative/state", "", "", "escape-sentinel", "absolute"},
		{"relative log file", "", "relative.log", "", "escape-sentinel", "absolute"},
		{"escaping state dir", "../../escape-sentinel", "", "", "escape-sentinel", ".."},
		{"escaping log file", "", "../../escape-sentinel", "", "escape-sentinel", ".."},
		{"escaping config dir", "", "", "../../escape", "escape/config.toml", "escapes DESTDIR"},
		{"root state dir", "/", "", "", "escape-sentinel", "root"},
		{"root log file", "", "/", "", "escape-sentinel", "root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			stage := filepath.Join(root, "a", "stage")
			sentinel := filepath.Join(root, tc.sentinel)
			staged := []string{
				filepath.Join(stage, "etc/aiboxd/config.toml"),
				filepath.Join(stage, "usr/local/bin/aiboxd"),
				filepath.Join(stage, "var/lib/aiboxd/token"),
				filepath.Join(stage, "var/log/aiboxd.log"),
			}
			for _, p := range append(staged, sentinel) {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatalf("mkdir for %s: %v", p, err)
				}
				if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
					t.Fatalf("seed %s: %v", p, err)
				}
			}
			opts := uninstallOptions(stage)
			opts.Purge = true
			if tc.stateDir != "" {
				opts.StateDir = tc.stateDir
			}
			if tc.logFile != "" {
				opts.LogFile = tc.logFile
			}
			if tc.configDir != "" {
				opts.ConfigDir = tc.configDir
			}
			var out, errb bytes.Buffer
			if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("uninstall exited %d, want %d\n%s", code, install.ExitFail, errb.String())
			}
			if !strings.Contains(errb.String(), tc.want) {
				t.Errorf("stderr = %q, want it to mention %q", errb.String(), tc.want)
			}
			for _, p := range append(staged, sentinel) {
				if got := string(readFile(t, p)); got != "keep" {
					t.Errorf("refusal changed %s: %q", p, got)
				}
			}
		})
	}
}

// TestUninstallPurgeRemovesSymlinkWithoutFollowingIt: a symlink inside the
// state directory is removed as a link; the external target it points at must
// survive.
func TestUninstallPurgeRemovesSymlinkWithoutFollowingIt(t *testing.T) {
	dest := t.TempDir()
	externalDir := t.TempDir()
	sentinel := filepath.Join(externalDir, "external-sentinel")
	if err := os.WriteFile(sentinel, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write external sentinel: %v", err)
	}
	link := filepath.Join(dest, "var/lib/aiboxd/jail/escape")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(externalDir, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	opts := uninstallOptions(dest)
	opts.Purge = true
	var out, errb bytes.Buffer
	if code := install.Uninstall(opts, &out, &errb); code != 0 {
		t.Fatalf("uninstall -purge exited %d\n%s%s", code, out.String(), errb.String())
	}
	if _, err := os.Lstat(link); err == nil {
		t.Errorf("uninstall -purge left the symlink %s behind", link)
	}
	if got := string(readFile(t, sentinel)); got != "outside" {
		t.Errorf("uninstall -purge followed the symlink and changed its target: %q", got)
	}
}

// TestUninstallPurgeRemovesSymlinkTreeEntriesAsLinks: symlinks inside the state
// tree that point at a sibling tree or back at an ancestor are removed as links,
// and their targets keep every entry. The walk never follows a link, so a link
// back to its own ancestor cannot loop.
func TestUninstallPurgeRemovesSymlinkTreeEntriesAsLinks(t *testing.T) {
	dest := t.TempDir()
	keepDir := filepath.Join(dest, "operator-keep")
	keepFile := filepath.Join(keepDir, "nested", "sentinel")
	if err := os.MkdirAll(filepath.Dir(keepFile), 0o755); err != nil {
		t.Fatalf("mkdir keep: %v", err)
	}
	if err := os.WriteFile(keepFile, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	stateDir := filepath.Join(dest, "var/lib/aiboxd")
	links := map[string]string{
		filepath.Join(stateDir, "jail", "to-keep"):   keepDir,
		filepath.Join(stateDir, "jail", "to-parent"): stateDir,
	}
	for link, target := range links {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", link, err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink %s -> %s: %v", link, target, err)
		}
	}
	opts := uninstallOptions(dest)
	opts.Purge = true
	var out, errb bytes.Buffer
	if code := install.Uninstall(opts, &out, &errb); code != 0 {
		t.Fatalf("uninstall -purge exited %d\n%s%s", code, out.String(), errb.String())
	}
	for link := range links {
		if _, err := os.Lstat(link); err == nil {
			t.Errorf("uninstall -purge left symlink %s behind", link)
		}
	}
	if _, err := os.Lstat(stateDir); err == nil {
		t.Errorf("uninstall -purge left the state directory behind")
	}
	if got := string(readFile(t, keepFile)); got != "keep" {
		t.Errorf("uninstall -purge followed a symlink into the kept tree: %q", got)
	}
}

// TestUninstallWithoutPurgeKeepsConfigStateAndLog: the default uninstall must
// keep config.toml, the state directory and the log; only -purge removes them.
func TestUninstallWithoutPurgeKeepsConfigStateAndLog(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != 0 {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	for _, rel := range []string{"var/lib/aiboxd/token", "var/log/aiboxd.log"} {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("kept"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}

	out.Reset()
	errb.Reset()
	if code := install.Uninstall(uninstallOptions(dest), &out, &errb); code != 0 {
		t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	for _, rel := range []string{
		"etc/aiboxd/config.toml",
		"var/lib/aiboxd/token",
		"var/log/aiboxd.log",
	} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Errorf("plain uninstall removed %s: %v", rel, err)
		}
	}
	if !strings.Contains(out.String(), "kept on purpose") {
		t.Errorf("plain uninstall no longer says what it kept:\n%s", out.String())
	}
}

// TestUninstallPurgeRefusesDirectorySwappedDuringTraversal pins the identity
// check in removeInRoot: when the directory opened for traversal is not the
// same one Lstat saw, the walk must refuse instead of descending into the
// swapped directory. The Opts.SameFile dependency makes that refusal
// deterministic without package-global state.
//
// Mutation that makes it red: dropping the !sameFile(fi, opened) branch, or
// ignoring its result — the uninstall then succeeds (exit 0) and the state
// directory is removed instead of surviving the refusal.
func TestUninstallPurgeRefusesDirectorySwappedDuringTraversal(t *testing.T) {
	dest := t.TempDir()
	stateDir := filepath.Join(dest, "var/lib/aiboxd")
	stateFiles := []string{
		filepath.Join(stateDir, "token"),
		filepath.Join(stateDir, "jail/rootfs.img"),
	}
	for _, p := range stateFiles {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte("state"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}

	opts := uninstallOptions(dest)
	opts.Purge = true
	opts.SameFile = func(os.FileInfo, os.FileInfo) bool { return false }
	var out, errb bytes.Buffer
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("uninstall -purge exited %d, want %d (refusal)\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "changed while removing: refusing to traverse") {
		t.Errorf("refusal does not name the swap:\n%s", errb.String())
	}
	for _, p := range stateFiles {
		if got := string(readFile(t, p)); got != "state" {
			t.Errorf("refusal changed %s: %q", p, got)
		}
	}
	if fi, err := os.Stat(stateDir); err != nil || !fi.IsDir() {
		t.Errorf("refusal removed the state directory %s: %v", stateDir, err)
	}

	// Clearing the dependency puts the real comparator back, so a subsequent
	// purge proceeds normally.
	opts.SameFile = nil
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != 0 {
		t.Fatalf("uninstall -purge after restoring the seam exited %d\n%s%s", code, out.String(), errb.String())
	}
	if _, err := os.Lstat(stateDir); err == nil {
		t.Errorf("uninstall -purge after restoring the seam left the state directory behind")
	}
}

// TestUninstallPurgeRefusesSymlinkedDestDirComponent: a staged DESTDIR whose
// var is a symlink to an outside tree must not let purge traverse it and delete
// files outside DESTDIR.
func TestUninstallPurgeRefusesSymlinkedDestDirComponent(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatalf("mkdir stage: %v", err)
	}
	outside := filepath.Join(root, "outside-sentinel")
	sentinels := []string{
		filepath.Join(outside, "lib/aiboxd/token"),
		filepath.Join(outside, "log/aiboxd.log"),
	}
	for _, p := range sentinels {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte("outside"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(stage, "var")); err != nil {
		t.Fatalf("symlink stage/var: %v", err)
	}

	opts := uninstallOptions(stage)
	opts.Purge = true
	var out, errb bytes.Buffer
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("uninstall -purge exited %d, want %d (refusal)\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "symlink") {
		t.Errorf("refusal does not name the symlinked component:\n%s", errb.String())
	}
	for _, p := range sentinels {
		if got := string(readFile(t, p)); got != "outside" {
			t.Errorf("purge changed outside sentinel %s: %q", p, got)
		}
	}
}

// TestInstallRefusesEscapingLayoutOpts: every layout option is contained under
// DESTDIR before a write, so a relative ".." path cannot write outside it.
func TestInstallRefusesEscapingLayoutOpts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		set         func(*install.Opts)
		sentinelRel string
	}{
		{"prefix", func(o *install.Opts) { o.Prefix = "../../escape-sentinel" }, "escape-sentinel/bin/aiboxd"},
		{"configdir", func(o *install.Opts) { o.ConfigDir = "../../escape-sentinel" }, "escape-sentinel/config.toml.example"},
		{"unitdir", func(o *install.Opts) { o.UnitDir = "../../escape-sentinel" }, "escape-sentinel/aiboxd.service"},
		{"assets-prefix", func(o *install.Opts) { o.AssetsPrefix = "../../escape-sentinel" }, "escape-sentinel/" + install.Assets[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			root := t.TempDir()
			stage := filepath.Join(root, "a", "stage")
			if err := os.MkdirAll(stage, 0o755); err != nil {
				t.Fatalf("mkdir stage: %v", err)
			}
			sentinel := filepath.Join(root, tc.sentinelRel)
			if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
				t.Fatalf("mkdir sentinel dir: %v", err)
			}
			if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
				t.Fatalf("seed sentinel: %v", err)
			}
			opts := installOptions(assets, stage)
			opts.BinarySource = bin
			tc.set(opts)

			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
			}
			if got := string(readFile(t, sentinel)); got != "keep" {
				t.Errorf("install wrote outside DESTDIR at %s: %q", sentinel, got)
			}
			requireEmptyDir(t, stage)
		})
	}
}

// TestUninstallRefusesEscapingLayoutOpts: plain uninstall validates every
// layout option and refuses one that escapes DESTDIR before removing anything.
func TestUninstallRefusesEscapingLayoutOpts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		set         func(*install.Opts)
		sentinelRel string
	}{
		{"prefix", func(o *install.Opts) { o.Prefix = "../../escape-sentinel" }, "escape-sentinel/bin/aiboxd"},
		{"configdir", func(o *install.Opts) { o.ConfigDir = "../../escape-sentinel" }, "escape-sentinel/config.toml.example"},
		{"unitdir", func(o *install.Opts) { o.UnitDir = "../../escape-sentinel" }, "escape-sentinel/aiboxd.service"},
		{"assets-prefix", func(o *install.Opts) { o.AssetsPrefix = "../../escape-sentinel" }, "escape-sentinel/" + install.Assets[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			stage := filepath.Join(root, "a", "stage")
			sentinel := filepath.Join(root, tc.sentinelRel)
			staged := filepath.Join(stage, "etc/aiboxd/config.toml.example")
			for _, p := range []string{sentinel, staged} {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
				}
				if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
					t.Fatalf("seed %s: %v", p, err)
				}
			}
			opts := uninstallOptions(stage)
			tc.set(opts)
			var out, errb bytes.Buffer
			if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("uninstall exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
			}
			if got := string(readFile(t, sentinel)); got != "keep" {
				t.Errorf("uninstall removed or changed outside sentinel %s: %q", sentinel, got)
			}
			if got := string(readFile(t, staged)); got != "keep" {
				t.Errorf("refusal changed staged %s: %q", staged, got)
			}
		})
	}
}

// TestInstallRefusesUnsafeAssetsPrefix: assets-prefix is interpolated into the
// generated config, so a newline, quote or backslash is refused before writing.
func TestInstallRefusesUnsafeAssetsPrefix(t *testing.T) {
	for _, tc := range []struct {
		name         string
		assetsPrefix string
	}{
		{"newline", "/usr/share/aiboxd/assets\n[evil]"},
		{"quote", `/usr/share/aiboxd/assets"x`},
		{"backslash", `/usr/share/aiboxd/assets\x`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			opts.AssetsPrefix = tc.assetsPrefix
			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
			}
			if !strings.Contains(errb.String(), "assets prefix") {
				t.Errorf("stderr = %q, want it to mention assets prefix", errb.String())
			}
			requireEmptyDir(t, dest)
		})
	}
}

// TestConfigExampleActivatesPathsAndBackend: the generated config always
// activates the state paths, assets root, backend and log file, including the
// default state directory.
func TestConfigExampleActivatesPathsAndBackend(t *testing.T) {
	cfg := install.ConfigExample("/usr/share/aiboxd/assets")
	for _, want := range []string{
		"\nbackend = \"fake\"\n",
		"\ntoken-file = \"/var/lib/aiboxd/token\"\n",
		"\nchroot-base = \"/var/lib/aiboxd/jail\"\n",
		"\ncache-dir = \"/var/lib/aiboxd/cache\"\n",
		"\nassets-dir = \"/usr/share/aiboxd/assets\"\n",
		"\nfile = \"/var/log/aiboxd.log\"\n",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("default config example does not carry the active line %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "# token-file") {
		t.Errorf("default config example still comments token-file:\n%s", cfg)
	}
}

// TestInstallRejectsUnknownBackendBeforeWriting: a backend other than fake or
// real is refused before any write.
func TestInstallRejectsUnknownBackendBeforeWriting(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.Backend = "nope"

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "backend") || !strings.Contains(errb.String(), "nope") {
		t.Errorf("failure does not name the invalid backend:\n%s", errb.String())
	}
	requireEmptyDir(t, dest)
}

// TestInstallConfigWritesResolvedBackend: the generated config carries the
// backend install was given, and an empty Backend resolves to fake.
func TestInstallConfigWritesResolvedBackend(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend string
		want    string
	}{
		{name: "empty defaults to fake", backend: "", want: "fake"},
		{name: "explicit fake", backend: "fake", want: "fake"},
		{name: "explicit real", backend: "real", want: "real"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			opts.Backend = tc.backend

			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != 0 {
				t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
			}
			cfg := string(readFile(t, filepath.Join(dest, "etc/aiboxd/config.toml")))
			if want := "\nbackend = \"" + tc.want + "\"\n"; !strings.Contains(cfg, want) {
				t.Errorf("config.toml does not carry %q:\n%s", want, cfg)
			}
			for _, want := range []string{
				"\ntoken-file = \"/var/lib/aiboxd/token\"\n",
				"\nchroot-base = \"/var/lib/aiboxd/jail\"\n",
				"\ncache-dir = \"/var/lib/aiboxd/cache\"\n",
				"\nassets-dir = \"/usr/share/aiboxd/assets\"\n",
			} {
				if !strings.Contains(cfg, want) {
					t.Errorf("config.toml does not carry active line %q:\n%s", want, cfg)
				}
			}
		})
	}
}

// TestInstallExplicitBackendRewritesExistingConfig: an explicit -backend
// updates the existing config.toml's backend line in place, leaving every other
// byte, the trailing newline and the file mode unchanged.
func TestInstallExplicitBackendRewritesExistingConfig(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	const existing = "# operator comment\nbackend = \"fake\"\n\n# keep me\nhttp = \"127.0.0.1:9999\"\n"
	if err := os.WriteFile(cfg, []byte(existing), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.Backend = "real"
	opts.BackendSet = true

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitOK, out.String(), errb.String())
	}
	// The backend is rewritten in place and NOTHING else is: the operator file
	// predates firewall-backend, so that one line is inserted and detection is its
	// only possible source (a value already present is never touched — see
	// TestInstallNeverOverwritesAnOperatorsFirewallBackend).
	const want = "firewall-backend = \"auto\"\n# operator comment\nbackend = \"real\"\n\n# keep me\nhttp = \"127.0.0.1:9999\"\n"
	if got := string(readFile(t, cfg)); got != want {
		t.Errorf("config.toml = %q, want %q", got, want)
	}
	if fi, err := os.Stat(cfg); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("install changed the existing config.toml mode: %v, %v", fi, err)
	}
}

// TestInstallExplicitBackendPreservesTrailingNewlineState: rewriting the
// backend line does not add a newline a hand-edited config did not have, and
// preserves the existing quote style.
func TestInstallExplicitBackendPreservesTrailingNewlineState(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	const existing = "backend = 'fake'\nhttp = \"127.0.0.1:9999\""
	if err := os.WriteFile(cfg, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.Backend = "real"
	opts.BackendSet = true

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitOK, out.String(), errb.String())
	}
	// The backend keeps its quote style and the file keeps having no trailing
	// newline; the inserted firewall-backend line is the only addition.
	const want = "firewall-backend = \"auto\"\nbackend = 'real'\nhttp = \"127.0.0.1:9999\""
	if got := string(readFile(t, cfg)); got != want {
		t.Errorf("config.toml = %q, want %q", got, want)
	}
}

// TestInstallWithoutExplicitBackendLeavesExistingBackend: a reinstall with no
// -backend must not reset an operator's existing backend value.
func TestInstallWithoutExplicitBackendLeavesExistingBackend(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	const existing = "# operator comment\nbackend = \"real\"\nhttp = \"127.0.0.1:9999\"\n"
	if err := os.WriteFile(cfg, []byte(existing), 0o640); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.Backend = "fake"
	opts.BackendSet = false

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitOK, out.String(), errb.String())
	}
	// Only the detected key is added; the existing backend value is left exactly as
	// the operator wrote it.
	if want := "firewall-backend = \"auto\"\n" + existing; string(readFile(t, cfg)) != want {
		t.Errorf("install without -backend rewrote config.toml:\ngot:\n%s\nwant:\n%s",
			string(readFile(t, cfg)), want)
	}
}

// TestInstallExplicitBackendInsertsMissingKeyAtTopLevel: a hand-edited config
// without a backend key receives one at the top level, with every existing
// line preserved.
func TestInstallExplicitBackendInsertsMissingKeyAtTopLevel(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	const existing = "# hand-edited, no backend key\nhttp = \"127.0.0.1:9999\"\n\n[log]\nfile = \"/var/log/aiboxd.log\"\n"
	if err := os.WriteFile(cfg, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.Backend = "real"
	opts.BackendSet = true

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitOK, out.String(), errb.String())
	}
	const want = "firewall-backend = \"auto\"\nbackend = \"real\"\n" + existing
	if got := string(readFile(t, cfg)); got != want {
		t.Errorf("config.toml = %q, want %q", got, want)
	}
}

// TestInstallFreshConfigWithExplicitBackend: on a fresh install the whole
// config is generated with the selected backend.
func TestInstallFreshConfigWithExplicitBackend(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.Backend = "real"
	opts.BackendSet = true

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitOK, out.String(), errb.String())
	}
	cfg := string(readFile(t, filepath.Join(dest, "etc/aiboxd/config.toml")))
	if !strings.Contains(cfg, "\nbackend = \"real\"\n") {
		t.Errorf("fresh config.toml does not carry the selected backend:\n%s", cfg)
	}
}

// TestUninstallRefusesSymlinkedDestDirComponent: plain uninstall must not
// follow a symlinked component under DESTDIR and remove a file outside it.
func TestUninstallRefusesSymlinkedDestDirComponent(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	outside := filepath.Join(root, "outside-sentinel")
	sentinel := filepath.Join(outside, "aiboxd", "config.toml.example")
	staged := filepath.Join(stage, "usr/local/bin/aiboxd")
	for _, p := range []string{sentinel, staged} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(stage, "etc")); err != nil {
		t.Fatalf("symlink stage/etc: %v", err)
	}
	opts := uninstallOptions(stage)
	var out, errb bytes.Buffer
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("uninstall exited %d, want %d (refusal)\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "symlink") {
		t.Errorf("refusal does not name the symlinked component:\n%s", errb.String())
	}
	if got := string(readFile(t, sentinel)); got != "keep" {
		t.Errorf("plain uninstall changed outside sentinel %s: %q", sentinel, got)
	}
}

// TestInstallRefusesSymlinkedDestDirComponent: install must not follow a
// symlinked component under DESTDIR and write into an outside tree.
func TestInstallRefusesSymlinkedDestDirComponent(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	outside := filepath.Join(root, "outside-sentinel")
	sentinel := filepath.Join(outside, "aiboxd", "config.toml.example")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatalf("mkdir sentinel dir: %v", err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed sentinel: %v", err)
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatalf("mkdir stage: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(stage, "etc")); err != nil {
		t.Fatalf("symlink stage/etc: %v", err)
	}
	opts := installOptions(assets, stage)
	opts.BinarySource = bin
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d (refusal)\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "symlink") {
		t.Errorf("refusal does not name the symlinked component:\n%s", errb.String())
	}
	if got := string(readFile(t, sentinel)); got != "keep" {
		t.Errorf("install changed outside sentinel %s: %q", sentinel, got)
	}
	if _, err := os.Lstat(filepath.Join(outside, "aiboxd", "config.toml")); !os.IsNotExist(err) {
		t.Errorf("install wrote outside DESTDIR at %s: %v", filepath.Join(outside, "aiboxd", "config.toml"), err)
	}
	if _, err := os.Lstat(filepath.Join(stage, "usr")); !os.IsNotExist(err) {
		t.Errorf("install wrote into DESTDIR despite refusing: %v", err)
	}
}
