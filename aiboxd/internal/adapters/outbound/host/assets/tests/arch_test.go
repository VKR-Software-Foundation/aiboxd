package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// withHostArch substitutes the host GOARCH token for one test and restores it.
func withHostArch(t *testing.T, goarch string) {
	t.Helper()
	prev := fetch.HostArch
	fetch.HostArch = goarch
	t.Cleanup(func() { fetch.HostArch = prev })
}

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
	withHostArch(t, "amd64")
	dir := "/assets"

	plan := fetch.Plan(dir)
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

	archives := fetch.InputArchives(dir)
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

// TestUnsupportedArchRefusesAllAssetCommandsBeforePlanningPaths: every verb
// that plans or removes asset paths must refuse an unsupported host
// architecture before touching the tree, naming the host and supported arch.
//
// Mutation that makes it red: checking the architecture only inside fetch.Plan
// (verify/status would print a plan or succeed) or checking it after clean has
// already removed the seeded assets.
func TestUnsupportedArchRefusesAllAssetCommandsBeforePlanningPaths(t *testing.T) {
	withHostArch(t, "amd64")
	withTestPins(t)
	root := filepath.Join(t.TempDir(), "assets")
	plan := fetch.Plan(root)
	if len(plan) != 5 {
		t.Fatalf("seeded plan has %d assets, want 5", len(plan))
	}
	for _, a := range plan {
		seedAsset(t, a)
	}
	archives := seedInputArchives(t, root)

	withHostArch(t, "arm64")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "verify", args: []string{"-dir", root, "verify"}},
		{name: "status", args: []string{"-dir", root, "status"}},
		{name: "fetch dry-run", args: []string{"-dir", root, "fetch", "-dry-run"}},
		{name: "clean", args: []string{"-dir", root, "clean"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.args, &stdout, &stderr)
			if code != 1 {
				t.Fatalf("%s exited %d on unsupported arch, want 1:\nstdout: %s\nstderr: %s",
					tc.name, code, stdout.String(), stderr.String())
			}
			for _, want := range []string{"arm64", "amd64", "x86_64"} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("%s refusal does not name %q:\n%s", tc.name, want, stderr.String())
				}
			}
			if strings.Contains(stdout.String(), root) {
				t.Errorf("%s planned or reported asset paths for an unsupported arch:\n%s",
					tc.name, stdout.String())
			}
		})
	}

	for _, a := range plan {
		if _, err := os.Lstat(a.Path); err != nil {
			t.Errorf("seeded asset %s was touched after refused commands: %v", a.Path, err)
		}
	}
	for _, p := range archives {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("seeded archive %s was touched after refused commands: %v", p, err)
		}
	}
}

// TestUnsupportedArchCleanDoesNotCreateRoot: refusal must happen before clean's
// MkdirAll, so a refused clean leaves no directory behind.
func TestUnsupportedArchCleanDoesNotCreateRoot(t *testing.T) {
	withHostArch(t, "arm64")
	root := filepath.Join(t.TempDir(), "assets")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", root, "clean"}, &stdout, &stderr); code != 1 {
		t.Fatalf("clean exited %d, want 1: %s", code, stderr.String())
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("clean created %s on an unsupported arch (err=%v)", root, err)
	}
}

// TestUnsupportedArchStillServesHelp: help does not plan asset paths, so the
// refusal must not break `assets help` or `assets <verb> -h`.
func TestUnsupportedArchStillServesHelp(t *testing.T) {
	withHostArch(t, "arm64")
	for _, args := range [][]string{
		{"help"}, {"-h"}, {"fetch", "-h"}, {"verify", "-h"}, {"status", "-h"}, {"clean", "-h"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Errorf("%v exited %d on unsupported arch, want 0: %s", args, code, stderr.String())
		}
	}
}
