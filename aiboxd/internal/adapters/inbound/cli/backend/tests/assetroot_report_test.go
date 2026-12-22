package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"path/filepath"
	"testing"
)

func setAssetPaths(o *options.Options, firecracker, jailer, kernel, rootfs string) {
	o.Options.ExecPath.Value = firecracker
	o.Options.JailerPath.Value = jailer
	o.Options.KernelPath.Value = kernel
	o.Options.RootFSPath.Value = rootfs
}

// TestAssetsRootForReportNamesTheTreeInUse is the regression for a status line
// that described a SETTING instead of the system.
//
// The bug: assetsRootForReport returned o.AssetsRoot(), which is -assets-dir made
// absolute. That is only meaningful when the four asset paths were DERIVED from
// it. A configuration that names the four paths itself — the normal deployment —
// leaves -assets-dir at its default, so the report named /usr/share/aiboxd/assets
// while the daemon served a tree under /var/lib. The line was true about the flag
// and false about the machine.
//
// MUTATION: return o.AssetsRoot() again -> every case whose four paths sit outside
// the default root reds, naming /usr/share/aiboxd/assets where /var/lib/... is
// expected.
func TestAssetsRootForReportNamesTheTreeInUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*options.Options)
		want string
	}{
		{
			name: "every path supplied from one tree",
			set: func(o *options.Options) {
				setAssetPaths(o, "/var/lib/aiboxd/assets/fc/firecracker", "/var/lib/aiboxd/assets/fc/jailer", "/var/lib/aiboxd/assets/kata/vmlinux.container", "/var/lib/aiboxd/assets/kata/p1.erofs")
			},
			want: "/var/lib/aiboxd/assets",
		},
		{
			name: "the four paths share one directory exactly",
			set: func(o *options.Options) {
				setAssetPaths(o, "/srv/a/assets/firecracker", "/srv/a/assets/jailer", "/srv/a/assets/vmlinux", "/srv/a/assets/p1.erofs")
			},
			want: "/srv/a/assets",
		},
		{
			name: "a prefix that is not a path component does not match",
			// "/srv/a/assetsX" vs "/srv/a/assets" share the BYTES "/srv/a/assets"
			// but not the DIRECTORY. A string-prefix implementation returns
			// "/srv/a/assets" and is wrong; the segment walk returns "/srv/a".
			set: func(o *options.Options) {
				setAssetPaths(o, "/srv/a/assets/firecracker", "/srv/a/assets/jailer", "/srv/a/assetsX/vmlinux", "/srv/a/assetsX/p1.erofs")
			},
			want: "/srv/a",
		},
		{
			name: "unrelated trees have no root to name",
			// Naming "/" here would be the same defect one level up: a true
			// statement that tells the operator nothing. The row is omitted
			// instead, and the per-asset rows still name every path.
			set: func(o *options.Options) {
				setAssetPaths(o, "/opt/fc/firecracker", "/opt/fc/jailer", "/var/lib/kata/vmlinux", "/var/lib/kata/p1.erofs")
			},
			want: "",
		},
		{
			name: "an empty path yields no root rather than a wrong one",
			set: func(o *options.Options) {
				setAssetPaths(o, "/var/lib/aiboxd/assets/fc/firecracker", "", "/var/lib/aiboxd/assets/kata/vmlinux", "/var/lib/aiboxd/assets/kata/p1.erofs")
			},
			want: "",
		},
		{
			name: "fake backend reports no root at all",
			set: func(o *options.Options) {
				o.Options.Backend = options.BackendFake
				setAssetPaths(o, "/var/lib/aiboxd/assets/fc/firecracker", "/var/lib/aiboxd/assets/fc/jailer", "/var/lib/aiboxd/assets/kata/vmlinux", "/var/lib/aiboxd/assets/kata/p1.erofs")
			},
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &options.Options{}
			o.Options.Backend = options.BackendReal
			tc.set(o)
			if got := o.AssetsRootForReport(); got != tc.want {
				t.Errorf("assetsRootForReport() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAssetsRootForReportIsNotTheUnusedDefault guards the exact reported
// symptom: a run whose paths were supplied must not name the default root.
//
// MUTATION: return o.AssetsRoot() (the flag's value, untouched when the four paths
// were supplied) -> this reds with /usr/share/aiboxd/assets.
func TestAssetsRootForReportIsNotTheUnusedDefault(t *testing.T) {
	o := &options.Options{}
	o.Options.Backend = options.BackendReal
	o.Options.AssetsRoot = options.InstalledAssetsDir()
	for _, a := range assets.AssetInputs(&o.Options) {
		// Simulate the operator naming each path: the value is set and its
		// provenance is not sourceDefault, so resolveDefaultAssets leaves it.
		_ = a
	}
	setAssetPaths(o, "/var/lib/aiboxd/assets/fc/firecracker", "/var/lib/aiboxd/assets/fc/jailer", "/var/lib/aiboxd/assets/kata/vmlinux", "/var/lib/aiboxd/assets/kata/p1.erofs")

	got := o.AssetsRootForReport()
	if got == options.InstalledAssetsDir() {
		t.Fatalf("assetsRootForReport() = the unused default %q; the four paths are "+
			"supplied explicitly, so the row describes a setting nothing reads", options.InstalledAssetsDir())
	}
	if got != "/var/lib/aiboxd/assets" {
		t.Errorf("assetsRootForReport() = %q, want the tree in use", got)
	}
	if !filepath.IsAbs(got) {
		t.Errorf("assetsRootForReport() = %q is not absolute", got)
	}
}
