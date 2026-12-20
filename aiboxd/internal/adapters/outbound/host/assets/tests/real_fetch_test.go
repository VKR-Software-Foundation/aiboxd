package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// TestRealFetchFromOnDiskArchives is the opt-in end-to-end proof of the fetch
// path against the REAL archives, with NO network: the pinned archives are
// copied into the assets tree at the exact paths ensureArchive looks for, so
// ensureArchive verifies the on-disk file instead of downloading it, and then
// extraction, pin verification and installation run exactly as `make assets`
// would.
//
// It is skipped unless BOTH FIRECRACKER_REAL_TGZ and KATA_REAL_TGZ name the
// archives, following the KATA_REAL_IMG pattern in real_image_test.go: it is
// evidence for a human with the archives, not a CI gate.
//
// Unlike the synthetic test, this uses the PRODUCTION pins — the observed
// hashes come back equal to fetch.FirecrackerSHA256, fetch.JailerSHA256, fetch.KataVmlinuxSHA256
// and fetch.KataErofsSHA256, or the test fails.
func TestRealFetchFromOnDiskArchives(t *testing.T) {
	fcTgz := os.Getenv("FIRECRACKER_REAL_TGZ")
	kataTgz := os.Getenv("KATA_REAL_TGZ")
	if fcTgz == "" || kataTgz == "" {
		t.Skip("FIRECRACKER_REAL_TGZ and KATA_REAL_TGZ not both set")
	}

	dir := filepath.Join(t.TempDir(), "assets")

	// Seed both archives where fetch looks for them.
	if err := copyFile(fcTgz,
		filepath.Join(dir, "firecracker-1.17", "firecracker-v"+fetch.FirecrackerVersion+"-x86_64.tgz")); err != nil {
		t.Fatalf("seed firecracker archive: %v", err)
	}
	if err := copyFile(kataTgz,
		filepath.Join(dir, "kata", "kata-static-"+fetch.KataVersion+"-amd64.tar.zst")); err != nil {
		t.Fatalf("seed kata archive: %v", err)
	}

	var stdout bytes.Buffer
	if err := fetch.FetchAll(dir, false, &stdout); err != nil {
		t.Fatalf("fetchAll from on-disk archives: %v\n%s", err, stdout.String())
	}

	// Report the observed hashes and assert them against the production pins.
	for _, a := range fetch.Plan(dir) {
		state, actual, err := fetch.Inspect(a)
		if state != fetch.StateOK {
			t.Errorf("%s: state=%s err=%v", a.Path, state, err)
			continue
		}
		size, _ := fetch.FileSize(a.Path)
		t.Logf("asset %s: %s %d bytes %s", a.Name, state, size, actual)
	}
	t.Logf("fetch output:\n%s", stdout.String())

	for _, want := range []struct {
		rel  string
		pin  string
		size int64
	}{
		{filepath.Join("firecracker-1.17", "release-v"+fetch.FirecrackerVersion+"-x86_64",
			"firecracker-v"+fetch.FirecrackerVersion+"-x86_64"), fetch.FirecrackerSHA256, 3676680},
		{filepath.Join("firecracker-1.17", "release-v"+fetch.FirecrackerVersion+"-x86_64",
			"jailer-v"+fetch.FirecrackerVersion+"-x86_64"), fetch.JailerSHA256, 2243000},
	} {
		p := filepath.Join(dir, want.rel)
		got, err := fetch.FileSHA256(p)
		if err != nil {
			t.Errorf("%s: %v", want.rel, err)
			continue
		}
		size, _ := fetch.FileSize(p)
		if got != want.pin {
			t.Errorf("%s: sha256 %s, want the pin %s", want.rel, got, want.pin)
		}
		if size != want.size {
			t.Errorf("%s: %d bytes, want %d", want.rel, size, want.size)
		}
		t.Logf("VERIFIED %s: %d bytes sha256=%s", want.rel, size, got)
	}

	// The daemon's defaults must resolve for the two firecracker binaries, and
	// the kernel symlink must point at the installed kernel.
	kernelDir := filepath.Join(dir, "kata", "root", filepath.FromSlash(fetch.KataMembersDir))
	if target, err := os.Readlink(filepath.Join(kernelDir, fetch.KataKernelLink)); err != nil || target != fetch.KataKernelName {
		t.Errorf("%s -> %q (err=%v), want -> %q", fetch.KataKernelLink, target, err, fetch.KataKernelName)
	}
	if sum, err := fetch.FileSHA256(filepath.Join(kernelDir, fetch.KataKernelName)); err != nil {
		t.Errorf("kernel: %v", err)
	} else if sum != fetch.KataVmlinuxSHA256 {
		t.Errorf("kernel sha256 = %s, want %s", sum, fetch.KataVmlinuxSHA256)
	} else {
		t.Logf("VERIFIED kernel %s sha256=%s", fetch.KataKernelName, sum)
	}
	if sum, err := fetch.FileSHA256(filepath.Join(dir, "kata", "p1.erofs")); err != nil {
		t.Errorf("p1.erofs: %v", err)
	} else if sum != fetch.KataErofsSHA256 {
		t.Errorf("p1.erofs sha256 = %s, want %s", sum, fetch.KataErofsSHA256)
	} else {
		size, _ := fetch.FileSize(filepath.Join(dir, "kata", "p1.erofs"))
		t.Logf("VERIFIED p1.erofs: %d bytes sha256=%s", size, sum)
	}
}

// copyFile copies src to dst, creating parents. The tarballs are read-only
// inputs: they are copied, never moved.
func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// TestRealFetchOutputNamesTheMatchedMember guards the operator-visible half of
// the fix: the run must say WHICH rule matched, not just succeed. A silent
// success is what hid the wrong-lookup class of bug.
func TestRealFetchOutputNamesTheMatchedMember(t *testing.T) {
	fcTgz := os.Getenv("FIRECRACKER_REAL_TGZ")
	if fcTgz == "" {
		t.Skip("FIRECRACKER_REAL_TGZ not set")
	}
	dir := filepath.Join(t.TempDir(), "assets")
	if err := copyFile(fcTgz,
		filepath.Join(dir, "firecracker-1.17", "firecracker-v"+fetch.FirecrackerVersion+"-x86_64.tgz")); err != nil {
		t.Fatalf("seed firecracker archive: %v", err)
	}
	var stdout bytes.Buffer
	if err := fetch.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("fetchFirecrackerGroup: %v\n%s", err, stdout.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"release-v" + fetch.FirecrackerVersion + "-x86_64/firecracker-v" + fetch.FirecrackerVersion + "-x86_64",
		"sole base-name match",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("fetch output does not mention %q:\n%s", want, out)
		}
	}
}
