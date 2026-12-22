package tests

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// TestAssetRelsForDeriveFromArchAndVersion pins that the daemon's four relative
// defaults are derived from the fetch plan for the selected GOARCH: the series
// directory comes from FirecrackerVersion and the release tokens from the arch.
//
// Mutation that makes it red: restating firecracker-1.17/x86_64 literals or
// using the amd64 plan for arm64.
func TestAssetRelsForDeriveFromArchAndVersion(t *testing.T) {
	fcDir := fetch.FirecrackerDirName()
	kernelRel := filepath.ToSlash(filepath.Join("kata", "root", filepath.FromSlash(fetch.KataMembersDir), fetch.KataKernelLink))
	for _, tc := range []struct {
		goarch string
		fcArch string
	}{
		{"amd64", "x86_64"},
		{"arm64", "aarch64"},
	} {
		fc, jailer, kernel, rootfs, err := assets.AssetRelsFor(tc.goarch)
		if err != nil {
			t.Fatalf("AssetRelsFor(%s): %v", tc.goarch, err)
		}
		wantFC := filepath.ToSlash(filepath.Join(fcDir,
			"release-v"+fetch.FirecrackerVersion+"-"+tc.fcArch,
			"firecracker-v"+fetch.FirecrackerVersion+"-"+tc.fcArch))
		wantJailer := filepath.ToSlash(filepath.Join(fcDir,
			"release-v"+fetch.FirecrackerVersion+"-"+tc.fcArch,
			"jailer-v"+fetch.FirecrackerVersion+"-"+tc.fcArch))
		if fc != wantFC {
			t.Errorf("AssetRelsFor(%s) firecracker = %q, want %q", tc.goarch, fc, wantFC)
		}
		if jailer != wantJailer {
			t.Errorf("AssetRelsFor(%s) jailer = %q, want %q", tc.goarch, jailer, wantJailer)
		}
		if kernel != kernelRel {
			t.Errorf("AssetRelsFor(%s) kernel = %q, want %q", tc.goarch, kernel, kernelRel)
		}
		if rootfs != "kata/p1.erofs" {
			t.Errorf("AssetRelsFor(%s) rootfs = %q, want kata/p1.erofs", tc.goarch, rootfs)
		}
	}
	_, _, _, _, err := assets.AssetRelsFor("riscv64")
	if err == nil {
		t.Fatal("AssetRelsFor(riscv64) returned no error")
	}
	for _, want := range []string{"riscv64", "amd64", "arm64"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("AssetRelsFor refusal does not name %q: %v", want, err)
		}
	}
}

// TestAssetInputsUseHostArchDefaults pins that AssetInputs and the exported
// Demo*Rel defaults agree with the fetch plan for the running host.
func TestAssetInputsUseHostArchDefaults(t *testing.T) {
	fc, jailer, kernel, rootfs, err := fetch.DefaultRels(runtime.GOARCH)
	if err != nil {
		t.Fatalf("fetch.DefaultRels(%s): %v", runtime.GOARCH, err)
	}
	want := []string{fc, jailer, kernel, rootfs}
	inputs := assets.AssetInputs(&model.Options{})
	if len(inputs) != len(want) {
		t.Fatalf("AssetInputs returned %d entries, want %d", len(inputs), len(want))
	}
	for i, in := range inputs {
		if in.Rel != want[i] {
			t.Errorf("AssetInputs[%d].Rel = %q, want %q", i, in.Rel, want[i])
		}
	}
	got := []string{
		assets.DemoFirecrackerRel,
		assets.DemoJailerRel,
		assets.DemoKernelRel,
		assets.DemoRootFSRel,
	}
	for i, v := range got {
		if v != want[i] {
			t.Errorf("Demo*Rel[%d] = %q, want %q", i, v, want[i])
		}
	}
}
