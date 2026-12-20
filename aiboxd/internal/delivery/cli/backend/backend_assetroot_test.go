package backend

import (
	"aiboxd/internal/delivery/cli/options"
	"aiboxd/internal/delivery/cli/statuscmd"
	"aiboxd/internal/delivery/cli/testhelp"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This file is DEFECT 1's contract: a -backend=real run must not resolve its
// DEFAULT asset paths against the process's working directory.
//
// THE REPRODUCED FAILURE, verbatim from `cd /tmp && aiboxd status -backend=real`:
//
//	assets  -backend=real needs -jailer=assets/firecracker-1.17/... (options.ResolveConfig
//	        against the working directory to /tmp/assets/firecracker-1.17/...)
//
// and under elevated runs that start in root's home (`/var/roothome`), the same
// four assets fail. A service manager starts every unit in / unless the unit
// says otherwise, so contrib/aiboxd.service could not have started at all.
//
// The rule this pins:
//
//  1. a path from a FLAG or the CONFIG FILE is the operator's own and is used
//     verbatim (made absolute at check time, as before);
//  2. otherwise the DEFAULT under -assets-dir is options.ResolveConfig against -assets-dir's
//     absolute value, and an explicit -assets-dir may be relative to the
//     working directory because it is then the operator's own value.
//
// The default -assets-dir is /usr/share/aiboxd/assets, where the shipped
// assets/* tree is installed. `go build` in the repository does not install it,
// which is why the dev invocation names the root.

// withAssetsRoot makes the default asset root a test-chosen directory for the
// duration of the test, so the branch that resolves against it is reachable
// without writing into /usr/share.
func withAssetsRoot(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(options.SetTestAssetsDir(root))
}

// chdir moves the process into dir for the duration of the test. The whole
// defect is about the working directory, so a test that never changes it would
// pass for the wrong reason.
func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir(%s): %v", dir, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(old); err != nil {
			t.Fatalf("restore the working directory: %v", err)
		}
	})
}

// seedAssetRoot writes the four files the real backend requires under a root
// laid out the way the shipped tree is, and returns the root.
func seedAssetRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, rel := range []string{options.DemoFirecrackerRel, options.DemoJailerRel, options.DemoKernelRel, options.DemoRootFSRel} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}
	return root
}

// resolvedAssets is o's asset paths as the real backend would use them.
func resolvedAssets(o *options.Options) map[string]string {
	return map[string]string{
		"-jailer":      o.JailerPath(),
		"-firecracker": o.FirecrackerPath(),
		"-kernel":      o.KernelPath(),
		"-rootfs":      o.RootFSPath(),
	}
}

// TestAssetDefaultsResolveAgainstTheAssetRootNotTheCWD is the defect itself.
//
// The binary is described from a working directory that holds NO assets/ and an
// asset root that does, with the root supplied the way a deployment supplies it
// (-assets-dir). Every default path must come back absolute and inside that
// root, and every asset must be found.
//
// MUTATION: resolve the defaults against getwd (filepath.Abs on the raw
// relative default, the pre-change behaviour) → all four paths land under the
// working directory, the four existence checks fail, red.
func TestAssetDefaultsResolveAgainstTheAssetRootNotTheCWD(t *testing.T) {
	root := seedAssetRoot(t)
	withAssetsRoot(t, "/nonexistent-asset-root-that-must-not-be-used")
	elsewhere := t.TempDir()
	chdir(t, elsewhere)

	o := realFlagSet(t, "-backend=real", "-assets-dir="+root,
		"-chroot-base="+t.TempDir(), "-cache-dir="+t.TempDir())

	for name, got := range resolvedAssets(o) {
		if !filepath.IsAbs(got) {
			t.Errorf("%s = %q is not absolute; a default options.ResolveConfig against the working "+
				"directory is the defect this test exists for", name, got)
		}
		if !strings.HasPrefix(got, root+string(filepath.Separator)) {
			t.Errorf("%s = %q is outside the asset root %q: the default was not options.ResolveConfig "+
				"against -assets-dir", name, got, root)
		}
		if strings.HasPrefix(got, elsewhere) {
			t.Errorf("%s = %q was options.ResolveConfig against the working directory %q", name, got, elsewhere)
		}
	}
	if err := o.RealAssets(); err != nil {
		t.Fatalf("-backend=real refused a complete asset root %s from cwd %s: %v", root, elsewhere, err)
	}
}

// TestAssetDefaultsAreIdenticalInEveryWorkingDirectory is the invariance the
// service unit needs: the same configuration must resolve to the same paths
// wherever the process happens to start. A relative default cannot.
//
// MUTATION: resolve against getwd → the two invocations differ, red.
func TestAssetDefaultsAreIdenticalInEveryWorkingDirectory(t *testing.T) {
	root := seedAssetRoot(t)
	withAssetsRoot(t, root)

	first := t.TempDir()
	chdir(t, first)
	a := resolvedAssets(realFlagSet(t, "-backend=real", "-chroot-base="+t.TempDir(), "-cache-dir="+t.TempDir()))

	second := t.TempDir()
	chdir(t, second)
	b := resolvedAssets(realFlagSet(t, "-backend=real", "-chroot-base="+t.TempDir(), "-cache-dir="+t.TempDir()))

	for name := range a {
		if a[name] != b[name] {
			t.Errorf("%s differs by working directory: %q from %s, %q from %s. A default "+
				"that moves with the cwd is a default a service manager cannot use",
				name, a[name], first, b[name], second)
		}
	}
}

// TestExplicitAssetFlagIsUsedVerbatim is rung 1 of the resolution order: the
// operator's path wins over the default AND over -assets-dir.
//
// It is asserted on an EMPTY (so: reachable) file that is not the default and not
// under the root, so a resolver that quietly re-anchored an explicit path under
// the root reds here.
//
// MUTATION: always join the path onto the root → the explicit path becomes
// <root>/<explicit>, which does not exist, red.
func TestExplicitAssetFlagIsUsedVerbatim(t *testing.T) {
	root := seedAssetRoot(t)
	withAssetsRoot(t, root)
	chdir(t, t.TempDir())

	dir := t.TempDir()
	mine := filepath.Join(dir, "my-own-jailer")
	if err := os.WriteFile(mine, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	o := realFlagSet(t, "-backend=real", "-assets-dir="+root, "-jailer="+mine,
		"-chroot-base="+dir, "-cache-dir="+dir)
	if o.JailerPath() != mine {
		t.Errorf("-jailer = %q, want the operator's %q verbatim; -assets-dir must not "+
			"reach an explicitly configured path", o.JailerPath(), mine)
	}
	if err := o.RealAssets(); err != nil {
		t.Fatalf("an explicit -jailer beside a complete asset root was refused: %v", err)
	}

	// A RELATIVE explicit path is the operator's own value too: it is options.ResolveConfig
	// against the working directory, which is where they wrote it, and NOT
	// against the root.
	rel := "relative-jailer"
	if err := os.WriteFile(filepath.Join(dir, rel), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	chdir(t, dir)
	o = realFlagSet(t, "-backend=real", "-assets-dir="+root, "-jailer="+rel,
		"-chroot-base="+dir, "-cache-dir="+dir)
	if err := o.RealAssets(); err != nil {
		t.Fatalf("a relative explicit -jailer=%s in the working directory was refused: %v", rel, err)
	}
}

// TestExplicitAssetsDirIsTheOperatorsValue: -assets-dir itself follows the same
// rule as every other operand. A relative root is options.ResolveConfig against the working
// directory (where the operator wrote it) and turned absolute so nothing
// downstream depends on the cwd again.
//
// MUTATION: leave -assets-dir raw → the four defaults stay relative and the
// service unit lands in / again, red.
func TestExplicitAssetsDirIsTheOperatorsValue(t *testing.T) {
	root := seedAssetRoot(t)
	withAssetsRoot(t, "/nonexistent-asset-root-that-must-not-be-used")
	// The root is passed as a path RELATIVE to the working directory. The
	// working directory is the root's parent, which is how a developer names it.
	parent, base := filepath.Dir(root), filepath.Base(root)
	chdir(t, parent)

	o := realFlagSet(t, "-backend=real", "-assets-dir="+base,
		"-chroot-base="+t.TempDir(), "-cache-dir="+t.TempDir())
	if err := o.RealAssets(); err != nil {
		t.Fatalf("-assets-dir=%s was not options.ResolveConfig against the working directory %s: %v",
			base, parent, err)
	}
	for name, got := range resolvedAssets(o) {
		if !filepath.IsAbs(got) || !strings.HasPrefix(got, root+string(filepath.Separator)) {
			t.Errorf("%s = %q is not an absolute path under %q; a relative -assets-dir "+
				"must be made absolute once, at configuration time", name, got, root)
		}
	}
}

// TestAssetsDirIsARunFlagAndAConfigKey: -assets-dir is a setting like every
// other, so it is on the run set, in the config file, and documented.
//
// MUTATION: accept the key but no flag (the config-file-only half), or add the
// flag without the key → TestConfigCoversExactlyTheFlags and this both red.
func TestAssetsDirIsARunFlagAndAConfigKey(t *testing.T) {
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
	f := fs.Lookup(options.AssetsDirFlagName())
	if f == nil {
		t.Fatalf("no -%s flag registered", options.AssetsDirFlagName())
	}
	if f.DefValue != options.DefaultAssetsDir() {
		t.Errorf("-%s default = %q, want %q", options.AssetsDirFlagName(), f.DefValue, options.DefaultAssetsDir())
	}
	path := testhelp.ConfigFile(t, "backend = \"real\"\nassets-dir = \"/from/config/assets\"\n")
	o, _, err := options.ResolveConfig([]string{"-config", path}, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	if o.AssetsDirValue() != "/from/config/assets" {
		t.Errorf("config assets-dir = %q, want /from/config/assets", o.AssetsDirValue())
	}
}

// TestWrongAssetRootNamesTheResolvedPathAndTheFlag is the "must not silently
// succeed on a wrong root" half. The daemon may only refuse, and the refusal has
// to name the ABSOLUTE path it looked at and the setting that moves it; an error
// saying "stat assets/...: no such file" tells the operator nothing about why.
//
// MUTATION: go back to "options.ResolveConfig against the working directory to ..." → the
// message no longer names -assets-dir and reds.
func TestWrongAssetRootNamesTheResolvedPathAndTheFlag(t *testing.T) {
	empty := t.TempDir()
	withAssetsRoot(t, "/nonexistent-asset-root-that-must-not-be-used")
	chdir(t, t.TempDir())

	o := realFlagSet(t, "-backend=real", "-assets-dir="+empty,
		"-chroot-base="+t.TempDir(), "-cache-dir="+t.TempDir())

	problems := o.RealAssetProblems()
	if len(problems) != 4 {
		t.Fatalf("got %d problems, want the four defaulted assets named: %v", len(problems), problems)
	}
	for _, p := range problems {
		msg := p.Error()
		if !strings.Contains(msg, empty) {
			t.Errorf("the refusal does not name the options.ResolveConfig absolute path under %q: %q", empty, msg)
		}
		if !strings.Contains(msg, "-"+options.AssetsDirFlagName()) {
			t.Errorf("the refusal does not say how to set the root (-%s): %q", options.AssetsDirFlagName(), msg)
		}
	}

	// And the status report carries the same words, because that is where an
	// operator looks first.
	code, stdout, _ := runStatus(t, "-backend=real", "-assets-dir="+empty,
		"-chroot-base="+t.TempDir(), "-cache-dir="+t.TempDir())
	if code == options.ExitOK {
		t.Fatalf("status exited 0 against an empty asset root: %s", stdout)
	}
	for _, want := range []string{"-" + options.AssetsDirFlagName(), empty} {
		if !strings.Contains(stdout, want) {
			t.Errorf("status does not mention %q:\n%s", want, stdout)
		}
	}
}

// TestConfigAssetDirKeepsTheSameResolutionAsTheFlag: the config file is the
// deployment path, and a root set there must behave exactly like one set on the
// command line. The two are the same field, so the assertion is that a config
// root is used and that the defaults under it are absolute.
//
// MUTATION: apply the config key to a separate field the resolver never reads
// (the "setting that does nothing" shape) → the paths stay on the install root,
// red.
func TestConfigAssetDirKeepsTheSameResolutionAsTheFlag(t *testing.T) {
	root := seedAssetRoot(t)
	withAssetsRoot(t, "/nonexistent-asset-root-that-must-not-be-used")
	chdir(t, t.TempDir())

	path := testhelp.ConfigFile(t, "backend = \"real\"\nassets-dir = \""+root+"\"\n"+
		"chroot-base = \""+t.TempDir()+"\"\ncache-dir = \""+t.TempDir()+"\"\n")
	o, _, err := options.ResolveConfig([]string{"-config", path}, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	for name, got := range resolvedAssets(o) {
		if !strings.HasPrefix(got, root+string(filepath.Separator)) {
			t.Errorf("%s = %q is not under the config file's asset root %q", name, got, root)
		}
	}
	if err := o.RealAssets(); err != nil {
		t.Fatalf("the config file's asset root was not used: %v", err)
	}
}

// TestServiceUnitPinsAWorkingDirectory is the unit file's half of the defect, and
// the reason the bug mattered: systemd starts a unit in / unless told otherwise,
// and the shipped contrib/aiboxd.service said nothing about a working
// directory while the binary options.ResolveConfig its assets against one.
//
// MUTATION: delete WorkingDirectory= (or the absolute -assets-dir argument) →
// red. Neither alone is enough on this host, where the assets live in the
// repository: the root is named absolutely so the unit does not depend on /.
func TestServiceUnitPinsAWorkingDirectory(t *testing.T) {
	unit := string(readFileTest(t, filepath.Join("..", "..", "..", "..", "contrib", "aiboxd.service")))
	var workingDirectory string
	for _, line := range strings.Split(unit, "\n") {
		if strings.HasPrefix(line, "WorkingDirectory=") {
			workingDirectory = strings.TrimSpace(strings.TrimPrefix(line, "WorkingDirectory="))
		}
	}
	if workingDirectory == "" {
		t.Fatalf("contrib/aiboxd.service has no WorkingDirectory=; systemd then starts the "+
			"daemon in /, which is exactly the defect this change fixes:\n%s", unit)
	}
	if !filepath.IsAbs(workingDirectory) {
		t.Errorf("WorkingDirectory=%q is not absolute", workingDirectory)
	}
	// The root flag is passed ABSOLUTELY in ExecStart too, so the unit is
	// correct even under a service manager that overrides WorkingDirectory=.
	//
	// THE ABSOLUTE PATH IS NOW A PLACEHOLDER. Asserting "<ASSETS_DIR>=/" would
	// pass on any template, including one whose substitution later writes a
	// relative path. The placeholder is checked here and the substitution's
	// source is checked in install_test.go, so the pair covers "the flag is
	// present" and "the value it receives is absolute".
	if !strings.Contains(unit, "-"+options.AssetsDirFlagName()+"=<ASSETS_DIR>") {
		t.Errorf("ExecStart does not pass -%s as an install-substituted absolute path; "+
			"WorkingDirectory= alone makes the unit depend on a directory that must "+
			"exist:\n%s", options.AssetsDirFlagName(), unit)
	}
}

// TestDefaultAssetsDirIsTheInstalledTree pins the install root the default
// resolves against, and that it is absolute. A relative install default is the
// same defect one level up.
func TestDefaultAssetsDirIsTheInstalledTree(t *testing.T) {
	if !filepath.IsAbs(options.DefaultAssetsDir()) {
		t.Fatalf("the default asset root %q is not absolute", options.DefaultAssetsDir())
	}
	if got := options.DefaultAssetsDir(); got != "/usr/share/aiboxd/assets" {
		t.Errorf("the default asset root = %q, want the installed tree /usr/share/aiboxd/assets", got)
	}
}

// runStatus runs `aiboxd status <args...>` in-process and returns its exit code
// and streams. This package must not import the root dispatcher, so the verb is
// reached through the package that owns it.
func runStatus(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb strings.Builder
	code = statuscmd.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}
