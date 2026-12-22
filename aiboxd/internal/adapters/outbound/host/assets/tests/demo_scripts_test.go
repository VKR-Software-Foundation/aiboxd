package tests

import (
	"strings"
	"testing"
)

// TestDemoScriptsDeriveAssetPathsFromHostArch pins that the two demo scripts
// select the Firecracker release spelling from uname -m and derive the series
// directory from the pinned version instead of hardcoding the amd64 tree.
//
// Mutation that makes it red: restoring a literal
// firecracker-1.17/release-v1.17.0-x86_64 path or GOARCH=amd64 in a script.
func TestDemoScriptsDeriveAssetPathsFromHostArch(t *testing.T) {
	for _, tc := range []struct {
		path      string
		forbidden []string
	}{
		{
			path:      "demo/agent-probe/run-demo.sh",
			forbidden: []string{"firecracker-1.17", "release-v1.17.0-x86_64"},
		},
		{
			path:      "demo/jailer-net/run.sh",
			forbidden: []string{"firecracker-1.17", "release-v1.17.0-x86_64", "GOARCH=amd64"},
		},
	} {
		script := readRepoFile(t, tc.path)
		for _, want := range []string{"uname -m", "x86_64", "aarch64", "arm64", "amd64"} {
			if !strings.Contains(script, want) {
				t.Errorf("%s does not contain %q; it must detect the host architecture and name both supported arches", tc.path, want)
			}
		}
		for _, bad := range tc.forbidden {
			if strings.Contains(script, bad) {
				t.Errorf("%s still hardcodes %q; the asset path must be derived from the host architecture and pinned version", tc.path, bad)
			}
		}
	}
}
