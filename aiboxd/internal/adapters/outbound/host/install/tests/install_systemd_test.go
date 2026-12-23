package tests

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

type systemdRecorder struct {
	lines []string
	hook  func(args []string) error
}

// stderrError carries a systemctl diagnostic the way the real runner's error
// does, so classification can be tested without invoking systemctl.
type stderrError struct {
	text string
}

func (e stderrError) Error() string      { return e.text }
func (e stderrError) StderrText() string { return e.text }

func (r *systemdRecorder) run(args ...string) error {
	r.lines = append(r.lines, strings.Join(args, " "))
	if r.hook != nil {
		return r.hook(args)
	}
	return nil
}

func assertSystemdCalls(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("systemctl calls = %q, want %q", got, want)
	}
}

// TestInstallLiveActivatesUnit: a live install (DestDir empty) enables the
// installed unit path, reloads systemd and restarts aiboxd.service, after the
// files and runtime directories exist. A custom UnitDir is used verbatim.
func TestInstallLiveActivatesUnit(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	opts.UnitDir = filepath.Join(t.TempDir(), "custom-units")
	unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")

	rec := &systemdRecorder{}
	rec.hook = func(args []string) error {
		if len(args) == 0 || args[0] != "enable" {
			return nil
		}
		if _, err := os.Stat(unitPath); err != nil {
			t.Errorf("enable ran before the unit was written at %s: %v", unitPath, err)
		}
		for _, dir := range []string{
			opts.StateDir,
			filepath.Join(opts.StateDir, "jail"),
			filepath.Join(opts.StateDir, "cache"),
		} {
			if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
				t.Errorf("enable ran before runtime directory %s existed: %v", dir, err)
			}
		}
		return nil
	}
	opts.Systemd = rec.run

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	assertSystemdCalls(t, rec.lines, []string{
		"enable " + unitPath,
		"daemon-reload",
		"restart aiboxd.service",
	})
	unit := string(readFile(t, unitPath))
	if !strings.Contains(unit, "ExecReload=/bin/kill -HUP $MAINPID") {
		t.Errorf("installed unit has no ExecReload=/bin/kill -HUP $MAINPID:\n%s", unit)
	}
}

// TestInstallLiveDefaultUnitDirEnableUsesDerivedPath: with UnitDir empty the
// enable argument is the derived <prefix>/lib/systemd/system/aiboxd.service.
func TestInstallLiveDefaultUnitDirEnableUsesDerivedPath(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	opts.UnitDir = ""
	unitPath := filepath.Join(opts.Prefix, "lib", "systemd", "system", "aiboxd.service")
	rec := &systemdRecorder{}
	opts.Systemd = rec.run

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	assertSystemdCalls(t, rec.lines, []string{
		"enable " + unitPath,
		"daemon-reload",
		"restart aiboxd.service",
	})
}

// TestStagedInstallAndUninstallSkipSystemctl: a -destdir staged install and
// uninstall must make no systemctl calls at all.
func TestStagedInstallAndUninstallSkipSystemctl(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	rec := &systemdRecorder{}
	opts.Systemd = rec.run

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("staged install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if len(rec.lines) != 0 {
		t.Errorf("staged install called systemctl: %q", rec.lines)
	}

	uopts := uninstallOptions(dest)
	urec := &systemdRecorder{}
	uopts.Systemd = urec.run
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(uopts, &out, &errb); code != install.ExitOK {
		t.Fatalf("staged uninstall exited %d\n%s%s", code, out.String(), errb.String())
	}
	if len(urec.lines) != 0 {
		t.Errorf("staged uninstall called systemctl: %q", urec.lines)
	}
}

// TestMissingSystemctlWarnsAndSkips: when systemctl is absent the install and
// uninstall warn, name systemctl, and still succeed.
func TestMissingSystemctlWarnsAndSkips(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")
	absent := func(args []string) error {
		return fmt.Errorf("systemctl not available: %w", exec.ErrNotFound)
	}

	irec := &systemdRecorder{hook: absent}
	opts.Systemd = irec.run
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install with absent systemctl exited %d\n%s%s", code, out.String(), errb.String())
	}
	if msg := strings.ToLower(errb.String()); !strings.Contains(msg, "systemctl") || !strings.Contains(msg, "skip") {
		t.Errorf("install warning does not name systemctl and say it skipped:\n%s", errb.String())
	}
	assertSystemdCalls(t, irec.lines, []string{"enable " + unitPath})

	urec := &systemdRecorder{hook: absent}
	opts.Systemd = urec.run
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall with absent systemctl exited %d\n%s%s", code, out.String(), errb.String())
	}
	if msg := strings.ToLower(errb.String()); !strings.Contains(msg, "systemctl") || !strings.Contains(msg, "skip") {
		t.Errorf("uninstall warning does not name systemctl and say it skipped:\n%s", errb.String())
	}
	if _, err := os.Lstat(unitPath); !os.IsNotExist(err) {
		t.Errorf("uninstall did not remove the unit after skipping systemctl: %v", err)
	}
	assertSystemdCalls(t, urec.lines, []string{"stop aiboxd.service", "daemon-reload"})
}

// TestInstallFailsOnSystemctlError: a systemctl failure other than absence
// fails the install with the error named.
func TestInstallFailsOnSystemctlError(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")
	rec := &systemdRecorder{}
	rec.hook = func(args []string) error {
		if len(args) > 0 && args[0] == "restart" {
			return errors.New("restart boom")
		}
		return nil
	}
	opts.Systemd = rec.run

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := errb.String(); !strings.Contains(msg, "systemctl") || !strings.Contains(msg, "restart boom") {
		t.Errorf("failure does not name the systemctl error:\n%s", msg)
	}
	for _, want := range []string{"installed:", filepath.Join(opts.Prefix, "bin", "aiboxd")} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("failed activation hid the installed summary (missing %q):\n%s", want, out.String())
		}
	}
	assertSystemdCalls(t, rec.lines, []string{
		"enable " + unitPath,
		"daemon-reload",
		"restart aiboxd.service",
	})
}

// TestSystemdNotRunningWarnsAndContinues: a systemctl present on a host without
// systemd running as PID 1 (or a chroot) must warn and continue rather than
// abort a live install after files were written or an uninstall before files
// are removed.
func TestSystemdNotRunningWarnsAndContinues(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")
	notRunning := func(args []string) error {
		return stderrError{text: "System has not been booted with systemd as init system (PID 1). Can't operate."}
	}

	irec := &systemdRecorder{hook: notRunning}
	opts.Systemd = irec.run
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install with systemd not running exited %d\n%s%s", code, out.String(), errb.String())
	}
	if msg := strings.ToLower(errb.String()); !strings.Contains(msg, "warning") || !strings.Contains(msg, "systemd") {
		t.Errorf("install warning does not say systemd is unavailable:\n%s", errb.String())
	}
	assertSystemdCalls(t, irec.lines, []string{"enable " + unitPath})
	if _, err := os.Lstat(unitPath); err != nil {
		t.Errorf("install did not leave the unit installed: %v", err)
	}

	urec := &systemdRecorder{hook: notRunning}
	opts.Systemd = urec.run
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall with systemd not running exited %d\n%s%s", code, out.String(), errb.String())
	}
	if msg := strings.ToLower(errb.String()); !strings.Contains(msg, "warning") || !strings.Contains(msg, "systemd") {
		t.Errorf("uninstall warning does not say systemd is unavailable:\n%s", errb.String())
	}
	if _, err := os.Lstat(unitPath); !os.IsNotExist(err) {
		t.Errorf("uninstall did not remove the unit after systemd-unavailable warnings: %v", err)
	}
	assertSystemdCalls(t, urec.lines, []string{"stop aiboxd.service", "daemon-reload"})
}

// TestUninstallWarnsAndContinuesWhenUnitNotLoaded: stopping or disabling a unit
// systemd does not know is not a reason to leave every installed file behind;
// the warnings are printed, removal proceeds, and daemon-reload still runs.
func TestUninstallWarnsAndContinuesWhenUnitNotLoaded(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	rec := &systemdRecorder{}
	rec.hook = func(args []string) error {
		switch args[0] {
		case "stop":
			return stderrError{text: "Failed to stop aiboxd.service: Unit aiboxd.service not loaded."}
		case "disable":
			return stderrError{text: "Failed to disable unit: Unit file aiboxd.service does not exist."}
		}
		return nil
	}
	opts.Systemd = rec.run
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("uninstall with unloaded unit exited %d\n%s%s", code, out.String(), errb.String())
	}
	if msg := strings.ToLower(errb.String()); !strings.Contains(msg, "warning") || !strings.Contains(msg, "not loaded") {
		t.Errorf("uninstall warning does not name the unloaded unit:\n%s", errb.String())
	}
	assertSystemdCalls(t, rec.lines, []string{
		"stop aiboxd.service",
		"disable aiboxd.service",
		"daemon-reload",
	})
	if _, err := os.Lstat(unitPath); !os.IsNotExist(err) {
		t.Errorf("uninstall did not remove the unit after unloaded-unit warnings: %v", err)
	}
}

// TestDefaultSystemdCapturesStderrForClassification: the production systemctl
// runner must keep stderr, because "systemd is not running" is only visible
// there. A fake systemctl script proves the default runner captures it and the
// classification warns instead of failing the install.
func TestDefaultSystemdCapturesStderrForClassification(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	opts.Systemd = nil
	fakeDir := t.TempDir()
	script := filepath.Join(fakeDir, "systemctl")
	body := "#!/bin/sh\necho \"System has not been booted with systemd as init system (PID 1). Can't operate.\" >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake systemctl: %v", err)
	}
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install with non-running systemd exited %d\n%s%s", code, out.String(), errb.String())
	}
	if msg := strings.ToLower(errb.String()); !strings.Contains(msg, "warning") || !strings.Contains(msg, "systemd") {
		t.Errorf("default systemd classification did not warn from captured stderr:\n%s", errb.String())
	}
}

// TestUninstallStillReloadsAfterRemovalFailure: one failed removal must not
// skip the remaining removals or the daemon-reload, and the command still exits
// non-zero naming the failed path.
func TestUninstallStillReloadsAfterRemovalFailure(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}

	example := filepath.Join(opts.ConfigDir, "config.toml.example")
	if err := os.Remove(example); err != nil {
		t.Fatalf("remove example: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(example, "keep"), 0o755); err != nil {
		t.Fatalf("seed blocking directory: %v", err)
	}
	unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")
	assetPath := filepath.Join(opts.AssetsPrefix, install.Assets[0])

	rec := &systemdRecorder{}
	opts.Systemd = rec.run
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("uninstall exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), example) {
		t.Errorf("failure does not name the path that could not be removed:\n%s", errb.String())
	}
	if _, err := os.Lstat(unitPath); !os.IsNotExist(err) {
		t.Errorf("uninstall left the unit behind after a later removal failure: %v", err)
	}
	if _, err := os.Lstat(assetPath); !os.IsNotExist(err) {
		t.Errorf("uninstall skipped later asset removal after a failure: %v", err)
	}
	assertSystemdCalls(t, rec.lines, []string{
		"stop aiboxd.service",
		"disable aiboxd.service",
		"daemon-reload",
	})
}

// TestUninstallPurgeStillReloadsAfterPurgeFailure: a failed recursive purge of
// the state directory must not skip purging the remaining paths or the final
// daemon-reload.
func TestUninstallPurgeStillReloadsAfterPurgeFailure(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if err := os.MkdirAll(filepath.Dir(opts.LogFile), 0o755); err != nil {
		t.Fatalf("mkdir log dir: %v", err)
	}
	if err := os.WriteFile(opts.LogFile, []byte("log\n"), 0o644); err != nil {
		t.Fatalf("seed log: %v", err)
	}
	opts.Purge = true
	opts.SameFile = func(os.FileInfo, os.FileInfo) bool { return false }
	rec := &systemdRecorder{}
	opts.Systemd = rec.run

	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("uninstall -purge exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "changed while removing") {
		t.Errorf("failure does not name the refused state directory traversal:\n%s", errb.String())
	}
	if _, err := os.Lstat(filepath.Join(opts.ConfigDir, "config.toml")); !os.IsNotExist(err) {
		t.Errorf("purge did not remove config.toml after state-dir failure: %v", err)
	}
	if _, err := os.Lstat(opts.LogFile); !os.IsNotExist(err) {
		t.Errorf("purge skipped the log file after state-dir failure: %v", err)
	}
	if _, err := os.Stat(opts.StateDir); err != nil {
		t.Errorf("refused purge removed the state directory: %v", err)
	}
	assertSystemdCalls(t, rec.lines, []string{
		"stop aiboxd.service",
		"disable aiboxd.service",
		"daemon-reload",
	})
}

// TestUninstallLiveStopsDisablesRemovesThenReloads: live uninstall stops and
// disables the unit while it still exists, removes the files (and purges when
// asked), and only then reloads systemd.
func TestUninstallLiveStopsDisablesRemovesThenReloads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		purge bool
	}{
		{name: "plain uninstall", purge: false},
		{name: "purge", purge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			opts := liveInstallOptions(t, assets, bin)
			unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")

			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitOK {
				t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
			}

			type snapshot struct {
				unitExists  bool
				stateExists bool
			}
			snaps := map[string]snapshot{}
			rec := &systemdRecorder{}
			rec.hook = func(args []string) error {
				_, uerr := os.Stat(unitPath)
				_, serr := os.Stat(opts.StateDir)
				snaps[strings.Join(args, " ")] = snapshot{unitExists: uerr == nil, stateExists: serr == nil}
				return nil
			}
			opts.Systemd = rec.run
			opts.Purge = tc.purge

			out.Reset()
			errb.Reset()
			if code := install.Uninstall(opts, &out, &errb); code != install.ExitOK {
				t.Fatalf("uninstall exited %d\n%s%s", code, out.String(), errb.String())
			}
			assertSystemdCalls(t, rec.lines, []string{
				"stop aiboxd.service",
				"disable aiboxd.service",
				"daemon-reload",
			})
			for _, call := range []string{"stop aiboxd.service", "disable aiboxd.service"} {
				if snap := snaps[call]; !snap.unitExists {
					t.Errorf("%s ran after the unit was removed", call)
				}
			}
			if snap := snaps["daemon-reload"]; snap.unitExists {
				t.Errorf("daemon-reload ran before the unit was removed")
			}
			wantStateAtReload := !tc.purge
			if snap := snaps["daemon-reload"]; snap.stateExists != wantStateAtReload {
				t.Errorf("state dir exists at daemon-reload = %v, want %v", snap.stateExists, wantStateAtReload)
			}
			if _, err := os.Lstat(unitPath); !os.IsNotExist(err) {
				t.Errorf("uninstall left the unit behind: %v", err)
			}
		})
	}
}

// TestUninstallFailsOnSystemctlStopError: a failing systemctl stop fails the
// uninstall before any file is removed.
func TestUninstallFailsOnSystemctlStopError(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	unitPath := filepath.Join(opts.UnitDir, "aiboxd.service")

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	rec := &systemdRecorder{}
	rec.hook = func(args []string) error {
		if len(args) > 0 && args[0] == "stop" {
			return errors.New("stop boom")
		}
		return nil
	}
	opts.Systemd = rec.run
	out.Reset()
	errb.Reset()
	if code := install.Uninstall(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("uninstall exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := errb.String(); !strings.Contains(msg, "systemctl") || !strings.Contains(msg, "stop boom") {
		t.Errorf("failure does not name the systemctl error:\n%s", msg)
	}
	if _, err := os.Lstat(unitPath); err != nil {
		t.Errorf("uninstall removed the unit despite the failed stop: %v", err)
	}
	assertSystemdCalls(t, rec.lines, []string{"stop aiboxd.service"})
}
