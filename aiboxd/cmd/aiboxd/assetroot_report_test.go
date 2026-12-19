package main

import (
	"path/filepath"
	"testing"
)

// TestAssetsRootForReportNamesTheTreeInUse is the regression for a status line
// that described a SETTING instead of the system.
//
// The bug: assetsRootForReport returned o.assetsRoot, which is -assets-dir made
// absolute. That is only meaningful when the four asset paths were DERIVED from
// it. A configuration that names the four paths itself — the normal deployment —
// leaves -assets-dir at its default, so the report named /usr/share/aiboxd/assets
// while the daemon served a tree under /var/lib. The line was true about the flag
// and false about the machine.
//
// MUTATION: return o.assetsRoot again -> every case whose four paths sit outside
// the default root reds, naming /usr/share/aiboxd/assets where /var/lib/... is
// expected.
func TestAssetsRootForReportNamesTheTreeInUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*options)
		want string
	}{
		{
			name: "every path supplied from one tree",
			set: func(o *options) {
				o.execPath.value = "/var/lib/aiboxd/assets/fc/firecracker"
				o.jailerPath.value = "/var/lib/aiboxd/assets/fc/jailer"
				o.kernelPath.value = "/var/lib/aiboxd/assets/kata/vmlinux.container"
				o.rootFSPath.value = "/var/lib/aiboxd/assets/kata/p1.erofs"
			},
			want: "/var/lib/aiboxd/assets",
		},
		{
			name: "the four paths share one directory exactly",
			set: func(o *options) {
				o.execPath.value = "/srv/a/assets/firecracker"
				o.jailerPath.value = "/srv/a/assets/jailer"
				o.kernelPath.value = "/srv/a/assets/vmlinux"
				o.rootFSPath.value = "/srv/a/assets/p1.erofs"
			},
			want: "/srv/a/assets",
		},
		{
			name: "a prefix that is not a path component does not match",
			// "/srv/a/assetsX" vs "/srv/a/assets" share the BYTES "/srv/a/assets"
			// but not the DIRECTORY. A string-prefix implementation returns
			// "/srv/a/assets" and is wrong; the segment walk returns "/srv/a".
			set: func(o *options) {
				o.execPath.value = "/srv/a/assets/firecracker"
				o.jailerPath.value = "/srv/a/assets/jailer"
				o.kernelPath.value = "/srv/a/assetsX/vmlinux"
				o.rootFSPath.value = "/srv/a/assetsX/p1.erofs"
			},
			want: "/srv/a",
		},
		{
			name: "unrelated trees have no root to name",
			// Naming "/" here would be the same defect one level up: a true
			// statement that tells the operator nothing. The row is omitted
			// instead, and the per-asset rows still name every path.
			set: func(o *options) {
				o.execPath.value = "/opt/fc/firecracker"
				o.jailerPath.value = "/opt/fc/jailer"
				o.kernelPath.value = "/var/lib/kata/vmlinux"
				o.rootFSPath.value = "/var/lib/kata/p1.erofs"
			},
			want: "",
		},
		{
			name: "an empty path yields no root rather than a wrong one",
			set: func(o *options) {
				o.execPath.value = "/var/lib/aiboxd/assets/fc/firecracker"
				o.jailerPath.value = ""
				o.kernelPath.value = "/var/lib/aiboxd/assets/kata/vmlinux"
				o.rootFSPath.value = "/var/lib/aiboxd/assets/kata/p1.erofs"
			},
			want: "",
		},
		{
			name: "fake backend reports no root at all",
			set: func(o *options) {
				o.backend = backendFake
				o.execPath.value = "/var/lib/aiboxd/assets/fc/firecracker"
				o.jailerPath.value = "/var/lib/aiboxd/assets/fc/jailer"
				o.kernelPath.value = "/var/lib/aiboxd/assets/kata/vmlinux"
				o.rootFSPath.value = "/var/lib/aiboxd/assets/kata/p1.erofs"
			},
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &options{backend: backendReal}
			tc.set(o)
			if got := o.assetsRootForReport(); got != tc.want {
				t.Errorf("assetsRootForReport() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAssetsRootForReportIsNotTheUnusedDefault guards the exact reported
// symptom: a run whose paths were supplied must not name the default root.
//
// MUTATION: return o.assetsRoot (the flag's value, untouched when the four paths
// were supplied) -> this reds with /usr/share/aiboxd/assets.
func TestAssetsRootForReportIsNotTheUnusedDefault(t *testing.T) {
	o := &options{backend: backendReal, assetsRoot: installedAssetsDir}
	for _, a := range o.assetInputs() {
		// Simulate the operator naming each path: the value is set and its
		// provenance is not sourceDefault, so resolveDefaultAssets leaves it.
		_ = a
	}
	o.execPath.value = "/var/lib/aiboxd/assets/fc/firecracker"
	o.jailerPath.value = "/var/lib/aiboxd/assets/fc/jailer"
	o.kernelPath.value = "/var/lib/aiboxd/assets/kata/vmlinux"
	o.rootFSPath.value = "/var/lib/aiboxd/assets/kata/p1.erofs"

	got := o.assetsRootForReport()
	if got == installedAssetsDir {
		t.Fatalf("assetsRootForReport() = the unused default %q; the four paths are "+
			"supplied explicitly, so the row describes a setting nothing reads", installedAssetsDir)
	}
	if got != "/var/lib/aiboxd/assets" {
		t.Errorf("assetsRootForReport() = %q, want the tree in use", got)
	}
	if !filepath.IsAbs(got) {
		t.Errorf("assetsRootForReport() = %q is not absolute", got)
	}
}
