package assets

import (
	"fmt"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/domain/sandbox"
)

// CapacityOf converts the parsed max-sandboxes flag to the domain value.
func CapacityOf(o *model.Options) (sandbox.MaxSandboxes, error) {
	return sandbox.NewMaxSandboxes(o.MaxSandboxes)
}

// assetRootDerived reports whether name's default path is resolved under
// -assets-dir (the four staged assets). -chroot-base and -cache-dir have no
// derived default and are controlled only by their own flags.
func assetRootDerived(name string) bool {
	switch name {
	case "-jailer", "-firecracker", "-kernel", "-rootfs":
		return true
	}
	return false
}

// RequireAsset reports a required path that the real backend needs.
func RequireAsset(name, value string) error {
	if value == "" {
		if assetRootDerived(name) {
			return fmt.Errorf("-backend=real needs %s, which is empty; its default comes from "+
				"-%s, so set that root, or set %s directly", name, assetsDirFlag, name)
		}
		return fmt.Errorf("-backend=real needs %s, which is empty; set %s directly", name, name)
	}
	fi, err := os.Stat(value)
	if err != nil {
		abs, aerr := filepath.Abs(value)
		if aerr != nil {
			abs = value
		}
		if assetRootDerived(name) {
			return fmt.Errorf("-backend=real needs %s=%s (absolute: %s; set -%s to move the "+
				"defaults): %w", name, value, abs, assetsDirFlag, err)
		}
		return fmt.Errorf("-backend=real needs %s=%s (absolute: %s; set %s): %w",
			name, value, abs, name, err)
	}
	abs, aerr := filepath.Abs(value)
	if aerr != nil {
		abs = value
	}
	switch name {
	case "-jailer", "-firecracker":
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("-backend=real needs %s=%s (absolute: %s) to be an executable "+
				"regular file with an execute bit set, got %s (mode %s); set -%s to move the "+
				"defaults", name, value, abs, describeMode(fi.Mode()), fi.Mode(), assetsDirFlag)
		}
	case "-kernel", "-rootfs":
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("-backend=real needs %s=%s (absolute: %s) to be a regular file, "+
				"got %s; set -%s to move the defaults", name, value, abs, describeMode(fi.Mode()),
				assetsDirFlag)
		}
	case "-chroot-base", "-cache-dir":
		if !fi.IsDir() {
			return fmt.Errorf("-backend=real needs %s=%s (absolute: %s) to be a directory, "+
				"got %s; set %s to point at a directory", name, value, abs,
				describeMode(fi.Mode()), name)
		}
	}
	return nil
}

func describeMode(mode os.FileMode) string {
	switch {
	case mode.IsDir():
		return "a directory"
	case mode.IsRegular():
		return "a regular file"
	default:
		return "a non-regular file (" + mode.String() + ")"
	}
}

// RealAssets is what the real backend must exist before it is constructed.
func RealAssets(o *model.Options) error {
	if problems := RealAssetProblems(o); len(problems) > 0 {
		return problems[0]
	}
	return nil
}

// RealAssetProblems is every required path that is missing, in startup order.
func RealAssetProblems(o *model.Options) []error {
	var problems []error
	for _, a := range []struct{ name, value string }{
		{"-jailer", o.JailerPath.Value},
		{"-firecracker", o.ExecPath.Value},
		{"-kernel", o.KernelPath.Value},
		{"-rootfs", o.RootFSPath.Value},
		{"-chroot-base", o.ChrootBase},
		{"-cache-dir", o.CacheDir},
	} {
		if err := RequireAsset(a.name, a.value); err != nil {
			problems = append(problems, err)
		}
	}
	return problems
}

// EnsureNetNSDir creates dir when it is absent and returns nil when it already
// exists.
func EnsureNetNSDir(dir string, mkdir func(string, os.FileMode) error) error {
	if dir == "" {
		return fmt.Errorf("-netns-dir is empty; pass the directory `ip netns` keeps its " +
			"namespace handles in, or omit the flag for the default")
	}
	if fi, err := os.Stat(dir); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("-netns-dir=%s exists and is not a directory: `ip netns` needs a "+
				"directory to hold its handles. Remove it or pass a different -netns-dir", dir)
		}
		return nil
	}
	if err := mkdir(dir, 0o755); err != nil {
		if fi, serr := os.Stat(dir); serr == nil && fi.IsDir() {
			return nil
		}
		return fmt.Errorf("create -netns-dir=%s: %w. It is where `ip netns` keeps namespace "+
			"handles, and `ip netns add` creates it on first use — so run this as a user who can "+
			"create %s (for the default %s that is root: it is a tmpfs only root may write), or "+
			"pass -netns-dir with a directory this user can create",
			dir, err, filepath.Dir(dir), model.DemoNetNSDir)
	}
	return nil
}
