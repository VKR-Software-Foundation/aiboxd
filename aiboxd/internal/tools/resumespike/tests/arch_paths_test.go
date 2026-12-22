package tests

import (
	"os"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/tools/resumespike"
)

// TestResumeSpikeAssetDefaultsDeriveFromFetch pins that the spike does not
// restate the asset tree's relative layout: its four defaults come from the
// fetch plan for the running host architecture, so an arm64 host resolves the
// aarch64 firecracker paths instead of the amd64 ones.
//
// Mutation that makes it red: keeping firecracker-1.17/x86_64 literals in
// flags.go or returning the amd64 rels for every host.
func TestResumeSpikeAssetDefaultsDeriveFromFetch(t *testing.T) {
	fc, jailer, kernelPath, rootfs, err := fetch.DefaultRels("")
	if err != nil {
		t.Fatalf("fetch.DefaultRels(host): %v", err)
	}
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	gotJailer, gotFC, gotKernel, gotRootfs := o.AssetPaths()
	const root = "/usr/share/aiboxd/assets"
	for _, tc := range []struct{ name, got, want string }{
		{"jailer", gotJailer, root + "/" + jailer},
		{"firecracker", gotFC, root + "/" + fc},
		{"kernel", gotKernel, root + "/" + kernelPath},
		{"rootfs", gotRootfs, root + "/" + rootfs},
	} {
		if tc.got != tc.want {
			t.Errorf("default %s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	raw, rerr := os.ReadFile("../flags.go")
	if rerr != nil {
		t.Fatalf("read flags.go: %v", rerr)
	}
	src := string(raw)
	for _, bad := range []string{"firecracker-1.17", "release-v1.17.0-x86_64", "v1.17.0-x86_64"} {
		if strings.Contains(src, bad) {
			t.Errorf("flags.go still hardcodes %q; the defaults must derive from fetch", bad)
		}
	}
	if !strings.Contains(src, "fetch.DefaultRels") {
		t.Error("flags.go does not call fetch.DefaultRels; the default layout must come from the fetch plan")
	}
}
