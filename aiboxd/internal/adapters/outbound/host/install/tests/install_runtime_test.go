package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

// liveInstallOptions builds a live install layout (DestDir empty) whose every
// path lives under one t.TempDir(), so no system path is touched. The default
// Systemd hook is a no-op recorder: a test that does not care about activation
// still never invokes the real systemctl.
func liveInstallOptions(t *testing.T, assets, bin string) *install.Opts {
	t.Helper()
	root := t.TempDir()
	return &install.Opts{
		Prefix:       filepath.Join(root, "usr/local"),
		AssetsPrefix: filepath.Join(root, "usr/share/aiboxd/assets"),
		AssetsDir:    assets,
		UnitDir:      filepath.Join(root, "usr/local/lib/systemd/system"),
		ConfigDir:    filepath.Join(root, "etc/aiboxd"),
		StateDir:     filepath.Join(root, "var/lib/aiboxd"),
		LogFile:      filepath.Join(root, "var/log/aiboxd.log"),
		BinarySource: bin,
		Systemd:      func(args ...string) error { return nil },
		LookupGroup:  func(string) (int, error) { return 4242, nil },
		GroupAdd:     func(string) error { return nil },
		// Pinned so the config.toml bytes are the same on every machine; see
		// installOptions.
		LookPath: noFirewallFrontend,
		FS: &install.FSOps{
			Fchown: func(*os.File, int, int) error { return nil },
			Owner:  func(os.FileInfo) (int, bool) { return 0, true },
		},
	}
}

// TestInstallCreatesRuntimeDirsWith0755: install creates the state directory
// and its jail and cache subdirectories (mode 0755) through the filesystem seam,
// for both the default and a custom state directory.
func TestInstallCreatesRuntimeDirsWith0755(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateDir string
		baseRel  string
	}{
		{name: "default state dir", baseRel: "var/lib/aiboxd"},
		{name: "custom state dir", stateDir: "/srv/aiboxd-state", baseRel: "srv/aiboxd-state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			opts := installOptions(assets, dest)
			opts.BinarySource = bin
			opts.StateDir = tc.stateDir

			wantDirs := []string{
				filepath.Join(dest, tc.baseRel),
				filepath.Join(dest, tc.baseRel, "jail"),
				filepath.Join(dest, tc.baseRel, "cache"),
			}
			perms := map[string]os.FileMode{}
			opts.FS = &install.FSOps{
				MkdirAll: func(path string, perm os.FileMode) error {
					perms[path] = perm
					return os.MkdirAll(path, perm)
				},
			}

			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitOK {
				t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
			}
			for _, dir := range wantDirs {
				fi, err := os.Stat(dir)
				if err != nil {
					t.Errorf("runtime directory %s was not created: %v", dir, err)
					continue
				}
				if !fi.IsDir() {
					t.Errorf("%s is not a directory (mode %v)", dir, fi.Mode())
				}
				if got, ok := perms[dir]; !ok || got != 0o755 {
					t.Errorf("FS.MkdirAll(%s) perm = %v (recorded %v), want 0755", dir, got, ok)
				}
			}
		})
	}
}

// TestInstallRefusesExistingNonDirectoryRuntimeTargetBeforeWriting: an existing
// file at the state directory, jail or cache path is refused before any file is
// written, rather than failing halfway through or silently following a link.
func TestInstallRefusesExistingNonDirectoryRuntimeTargetBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		rel  string
	}{
		{name: "state directory is a file", rel: "var/lib/aiboxd"},
		{name: "jail is a file", rel: "var/lib/aiboxd/jail"},
		{name: "cache is a file", rel: "var/lib/aiboxd/cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			dest := t.TempDir()
			blocker := filepath.Join(dest, tc.rel)
			if err := os.MkdirAll(filepath.Dir(blocker), 0o755); err != nil {
				t.Fatalf("mkdir for blocker: %v", err)
			}
			if err := os.WriteFile(blocker, []byte("blocker"), 0o644); err != nil {
				t.Fatalf("seed blocker: %v", err)
			}
			opts := installOptions(assets, dest)
			opts.BinarySource = bin

			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitFail {
				t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
			}
			if msg := errb.String(); !strings.Contains(msg, "not a directory") || !strings.Contains(msg, blocker) {
				t.Errorf("failure does not name the non-directory runtime target %s:\n%s", blocker, msg)
			}
			if _, err := os.Lstat(filepath.Join(dest, "usr")); !os.IsNotExist(err) {
				t.Errorf("install wrote into DESTDIR despite refusing the runtime target: %v", err)
			}
			if got := string(readFile(t, blocker)); got != "blocker" {
				t.Errorf("refusal changed the blocking file %s: %q", blocker, got)
			}
		})
	}
}

// TestInstallRefusesSymlinkedDestDirComponentForStateDir: install-only runtime
// validation must refuse a symlinked DESTDIR component that only the state
// directory paths traverse, and must not create the directory outside DESTDIR.
func TestInstallRefusesSymlinkedDestDirComponentForStateDir(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{stage, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(stage, "var")); err != nil {
		t.Fatalf("symlink stage/var: %v", err)
	}
	opts := installOptions(assets, stage)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(strings.ToLower(errb.String()), "symlink") {
		t.Errorf("refusal does not name the symlinked component:\n%s", errb.String())
	}
	if _, err := os.Lstat(filepath.Join(outside, "lib")); !os.IsNotExist(err) {
		t.Errorf("install created a state directory outside DESTDIR: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(stage, "usr")); !os.IsNotExist(err) {
		t.Errorf("install wrote into DESTDIR despite refusing the symlinked component: %v", err)
	}
}

// TestInstallLiveRejectsExistingNonDirectoryRuntimeTarget: the same
// non-directory refusal applies to a live install (DestDir empty).
func TestInstallLiveRejectsExistingNonDirectoryRuntimeTarget(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	if err := os.MkdirAll(filepath.Dir(opts.StateDir), 0o755); err != nil {
		t.Fatalf("mkdir state parent: %v", err)
	}
	if err := os.WriteFile(opts.StateDir, []byte("blocker"), 0o644); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := errb.String(); !strings.Contains(msg, "not a directory") || !strings.Contains(msg, opts.StateDir) {
		t.Errorf("failure does not name the non-directory state dir:\n%s", msg)
	}
	if _, err := os.Lstat(filepath.Join(opts.Prefix, "bin", "aiboxd")); !os.IsNotExist(err) {
		t.Errorf("live install wrote the binary despite refusing the runtime target: %v", err)
	}
}

// TestInstallLiveRefusesSymlinkedParentComponentForStateDir: a live install
// must reject a symlinked parent component of the state directory path, not
// only a symlink at the final component, and must not create the directory
// through the link.
func TestInstallLiveRefusesSymlinkedParentComponentForStateDir(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	opts.StateDir = filepath.Join(link, "var", "lib", "aiboxd")

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := strings.ToLower(errb.String()); !strings.Contains(msg, "symlink") || !strings.Contains(msg, strings.ToLower(link)) {
		t.Errorf("failure does not name the symlinked component %s:\n%s", link, errb.String())
	}
	if _, err := os.Lstat(filepath.Join(outside, "var")); !os.IsNotExist(err) {
		t.Errorf("install created a state directory through the symlink: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(opts.Prefix, "bin", "aiboxd")); !os.IsNotExist(err) {
		t.Errorf("live install wrote the binary despite refusing the symlinked state path: %v", err)
	}
}

// TestInstallRuntimeDirFailureStopsBeforeSystemd: a failing MkdirAll for a
// runtime directory fails the install through the seam and no systemctl call is
// made.
func TestInstallRuntimeDirFailureStopsBeforeSystemd(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	var calls []string
	opts.Systemd = func(args ...string) error {
		calls = append(calls, strings.Join(args, " "))
		return nil
	}
	failPath := filepath.Join(opts.StateDir, "cache")
	opts.FS = &install.FSOps{
		MkdirAll: func(path string, perm os.FileMode) error {
			if path == failPath {
				return errTestInjected
			}
			return os.MkdirAll(path, perm)
		},
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := errb.String(); !strings.Contains(msg, failPath) || !strings.Contains(msg, "injected") {
		t.Errorf("failure does not name the failing runtime dir %s:\n%s", failPath, msg)
	}
	if len(calls) != 0 {
		t.Errorf("install called systemctl despite failing runtime dir creation: %v", calls)
	}
	if _, err := os.Lstat(failPath); !os.IsNotExist(err) {
		t.Errorf("failed runtime dir %s exists: %v", failPath, err)
	}
}

// TestInstallPlainUninstallKeepsRuntimeDirsAndPurgeRemovesThem: plain uninstall
// keeps the state tree created by install; -purge removes it.
func TestInstallPlainUninstallKeepsRuntimeDirsAndPurgeRemovesThem(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	dirs := []string{
		filepath.Join(dest, "var/lib/aiboxd"),
		filepath.Join(dest, "var/lib/aiboxd/jail"),
		filepath.Join(dest, "var/lib/aiboxd/cache"),
	}

	out.Reset()
	errb.Reset()
	if code := install.Uninstall(uninstallOptions(dest), &out, &errb); code != install.ExitOK {
		t.Fatalf("plain uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	for _, dir := range dirs {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			t.Errorf("plain uninstall removed runtime directory %s: %v", dir, err)
		}
	}

	purgeOpts := uninstallOptions(dest)
	purgeOpts.Purge = true
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(purgeOpts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall -purge exited %d\n%s%s", code, out.String(), errb.String())
	}
	if _, err := os.Lstat(dirs[0]); !os.IsNotExist(err) {
		t.Errorf("uninstall -purge left the state directory behind: %v", err)
	}
}
