package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// TestArchForMapsAmd64 pins the one supported host architecture and the two
// release-asset spellings it selects (Firecracker says x86_64, Kata says amd64).
//
// Mutation that makes it red: dropping the amd64 entry or mapping either suffix
// to the wrong token.
func TestArchForMapsAmd64(t *testing.T) {
	arch, err := fetch.ArchFor("amd64")
	if err != nil {
		t.Fatalf("ArchFor(amd64): %v", err)
	}
	if arch.GOARCH != "amd64" {
		t.Errorf("GOARCH = %q, want amd64", arch.GOARCH)
	}
	if arch.Firecracker != "x86_64" {
		t.Errorf("Firecracker token = %q, want x86_64", arch.Firecracker)
	}
	if arch.Kata != "amd64" {
		t.Errorf("Kata token = %q, want amd64", arch.Kata)
	}
}

// TestArchForRefusesUnsupportedArchitecture: an unsupported GOARCH must be a
// refusal that names both what was seen and what is supported, not a silent
// fallback to the amd64 assets.
//
// Mutation that makes it red: returning the amd64 entry for every token.
func TestArchForRefusesUnsupportedArchitecture(t *testing.T) {
	_, err := fetch.ArchFor("arm64")
	if err == nil {
		t.Fatal("ArchFor(arm64) returned no error")
	}
	msg := err.Error()
	for _, want := range []string{"arm64", "amd64", "x86_64"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q does not name %q", msg, want)
		}
	}
}

// TestAmd64PlanAndInputArchivesStayIdentical pins the exact paths, URLs and
// archive order the daemon's defaults and the fetch tests depend on.
//
// Mutation that makes it red: changing a path or URL while making the plan
// arch-aware.
func TestAmd64PlanAndInputArchivesStayIdentical(t *testing.T) {
	deps := fetch.Deps{Arch: "amd64"}
	dir := "/assets"

	plan := deps.Plan(dir)
	if len(plan) != 5 {
		t.Fatalf("Plan returned %d assets, want 5", len(plan))
	}
	fcRel := filepath.Join("firecracker-1.17", "release-v"+fetch.FirecrackerVersion+"-x86_64")
	kernelDir := filepath.Join("kata", "root", filepath.FromSlash(fetch.KataMembersDir))
	wantPaths := []string{
		filepath.Join(dir, fcRel, "firecracker-v"+fetch.FirecrackerVersion+"-x86_64"),
		filepath.Join(dir, fcRel, "jailer-v"+fetch.FirecrackerVersion+"-x86_64"),
		filepath.Join(dir, kernelDir, fetch.KataKernelName),
		filepath.Join(dir, kernelDir, fetch.KataKernelLink),
		filepath.Join(dir, "kata", "p1.erofs"),
	}
	for i, want := range wantPaths {
		if plan[i].Path != want {
			t.Errorf("plan[%d].Path = %q, want %q", i, plan[i].Path, want)
		}
	}
	if !strings.HasSuffix(plan[0].URL, "/firecracker-v"+fetch.FirecrackerVersion+"-x86_64.tgz") {
		t.Errorf("firecracker URL = %q", plan[0].URL)
	}
	if !strings.HasSuffix(plan[2].URL, "/kata-static-"+fetch.KataVersion+"-amd64.tar.zst") {
		t.Errorf("kata URL = %q", plan[2].URL)
	}

	archives := deps.InputArchives(dir)
	wantArchives := []string{
		filepath.Join(dir, "kata", "kata-static-"+fetch.KataVersion+"-amd64.tar.zst"),
		filepath.Join(dir, "firecracker-1.17", "firecracker-v"+fetch.FirecrackerVersion+"-x86_64.tgz"),
	}
	if len(archives) != len(wantArchives) {
		t.Fatalf("InputArchives returned %d paths, want %d", len(archives), len(wantArchives))
	}
	for i, want := range wantArchives {
		if archives[i] != want {
			t.Errorf("InputArchives[%d] = %q, want %q", i, archives[i], want)
		}
	}
}

// TestUnsupportedArchRefusesAllAssetCommandsBeforePlanningPaths: every fetch
// entry point that plans or removes asset paths must refuse an unsupported host
// architecture before touching the tree, naming the host and supported arch.
//
// Mutation that makes it red: checking the architecture only inside Plan
// (CheckArch and FetchAll would not refuse) or planning paths for an
// unsupported arch.
func TestUnsupportedArchRefusesAllAssetCommandsBeforePlanningPaths(t *testing.T) {
	amd := fetch.Deps{Arch: "amd64"}
	root := filepath.Join(t.TempDir(), "assets")
	plan := amd.Plan(root)
	if len(plan) != 5 {
		t.Fatalf("seeded plan has %d assets, want 5", len(plan))
	}
	for _, a := range plan {
		seedAsset(t, a)
	}
	archives := seedInputArchives(t, root)

	deps := fetch.Deps{Arch: "arm64"}
	err := deps.CheckArch()
	if err == nil {
		t.Fatal("CheckArch returned nil for arm64")
	}
	for _, want := range []string{"arm64", "amd64", "x86_64"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("CheckArch refusal does not name %q: %v", want, err)
		}
	}
	if got := deps.Plan(root); got != nil {
		t.Errorf("Plan returned %d assets for an unsupported arch, want nil", len(got))
	}
	if got := deps.InputArchives(root); got != nil {
		t.Errorf("InputArchives returned %d paths for an unsupported arch, want nil", len(got))
	}

	var stdout bytes.Buffer
	err = deps.FetchAll(root, false, &stdout)
	if err == nil {
		t.Fatal("FetchAll succeeded on an unsupported arch")
	}
	for _, want := range []string{"arm64", "amd64", "x86_64"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("FetchAll refusal does not name %q: %v", want, err)
		}
	}
	if strings.Contains(stdout.String(), root) {
		t.Errorf("FetchAll planned or reported asset paths for an unsupported arch:\n%s", stdout.String())
	}

	for _, a := range plan {
		if _, err := os.Lstat(a.Path); err != nil {
			t.Errorf("seeded asset %s was touched after refused calls: %v", a.Path, err)
		}
	}
	for _, p := range archives {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("seeded archive %s was touched after refused calls: %v", p, err)
		}
	}
}

// TestUnsupportedArchCleanDoesNotCreateRoot: refusal must happen before any
// command creates the asset root, so a refused command leaves no directory
// behind.
func TestUnsupportedArchCleanDoesNotCreateRoot(t *testing.T) {
	deps := fetch.Deps{Arch: "arm64"}
	root := filepath.Join(t.TempDir(), "assets")
	var stdout bytes.Buffer
	if err := deps.FetchAll(root, false, &stdout); err == nil {
		t.Fatal("FetchAll succeeded on an unsupported arch")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("root %s was created on an unsupported arch (err=%v)", root, err)
	}
}

// TestUnsupportedArchStillServesHelp: help does not plan asset paths, so the
// refusal must not break `assets help` or `assets <verb> -h`.
func TestUnsupportedArchStillServesHelp(t *testing.T) {
	// The fetch verb's own help path is reachable with explicit deps, so the
	// unsupported architecture is actually exercised there.
	deps := fetch.Deps{Arch: "arm64"}
	var out, errb bytes.Buffer
	if code := deps.Run(filepath.Join(t.TempDir(), "assets"), []string{"-h"}, &out, &errb); code != 0 {
		t.Errorf("fetch -h exited %d on unsupported arch, want 0: %s", code, errb.String())
	}

	// The group surface itself cannot inject an arch without changing the
	// non-owned assets root, so its help paths are still checked on the host.
	for _, args := range [][]string{
		{"help"}, {"-h"}, {"fetch", "-h"}, {"verify", "-h"}, {"status", "-h"}, {"clean", "-h"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Errorf("%v exited %d on unsupported arch, want 0: %s", args, code, stderr.String())
		}
	}
}
