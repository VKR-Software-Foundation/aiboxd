package tests

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// firecrackerArchivePath is where FetchFirecrackerGroup looks for the
// downloaded tarball.
func firecrackerArchivePath(dir string) string {
	return filepath.Join(dir, "firecracker-1.17",
		"firecracker-v"+fetch.FirecrackerVersion+"-x86_64.tgz")
}

// syntheticFirecrackerTgz returns a valid gzip tar with the two members the
// Firecracker group extracts, using the real nested member layout.
func syntheticFirecrackerTgz(t *testing.T) []byte {
	t.Helper()
	prefix := "release-v" + fetch.FirecrackerVersion + "-x86_64/"
	return gzipTarBytes(t,
		tarEntry{name: prefix + "firecracker-v" + fetch.FirecrackerVersion + "-x86_64", body: "FIRECRACKER"},
		tarEntry{name: prefix + "jailer-v" + fetch.FirecrackerVersion + "-x86_64", body: "JAILER"},
	)
}

// pinSyntheticFirecrackerOutputs points the two Firecracker binary pins at the
// synthetic member bodies, so a test that wants to isolate the archive check
// does not fail later in InstallTmp.
func pinSyntheticFirecrackerOutputs(t *testing.T, deps fetch.Deps, dir string) {
	t.Helper()
	for _, a := range deps.Plan(dir) {
		switch a.Name {
		case "firecracker-v" + fetch.FirecrackerVersion + "-x86_64":
			deps.Pins[a.Path] = sha256Hex([]byte("FIRECRACKER"))
		case "jailer-v" + fetch.FirecrackerVersion + "-x86_64":
			deps.Pins[a.Path] = sha256Hex([]byte("JAILER"))
		}
	}
}

func testArchiveDeps() fetch.Deps {
	return fetch.Deps{
		Arch:        "amd64",
		Pins:        map[string]string{},
		ArchiveURLs: map[string]string{},
	}
}

// TestFetchFirecrackerGroupRejectsTamperedArchive: a pre-existing archive
// whose bytes do not match the expected digest is a hard error, never accepted
// as TOFU and never logged as verified. The archive's members match the output
// pins, so the ONLY refusal is the archive checksum itself.
//
// Mutation that makes it red: passing want="" to ensureArchive (the old TOFU
// path) — the on-disk archive is accepted, the members extract and install,
// and FetchFirecrackerGroup returns nil.
func TestFetchFirecrackerGroupRejectsTamperedArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	if err := os.MkdirAll(filepath.Dir(fcTgz), 0o755); err != nil {
		t.Fatalf("mkdir archive dir: %v", err)
	}
	body := syntheticFirecrackerTgz(t)
	if err := os.WriteFile(fcTgz, body, 0o644); err != nil {
		t.Fatalf("seed archive: %v", err)
	}
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	// The expected archive digest is not the seeded bytes' digest.
	deps.Pins[fcTgz] = sha256Hex([]byte("some other archive"))

	var stdout bytes.Buffer
	err := deps.FetchFirecrackerGroup(dir, false, &stdout)
	if err == nil {
		t.Fatalf("FetchFirecrackerGroup accepted a tampered archive:\n%s", stdout.String())
	}
	if !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Errorf("error does not report a sha256 mismatch: %v", err)
	}
	if !strings.Contains(err.Error(), "firecracker tarball") {
		t.Errorf("error does not name the firecracker tarball: %v", err)
	}
	out := stdout.String()
	if strings.Contains(out, "verified") {
		t.Errorf("tampered archive was logged as verified:\n%s", out)
	}
	if strings.Contains(out, "installed ") {
		t.Errorf("tampered archive still installed outputs:\n%s", out)
	}
	got, rerr := os.ReadFile(fcTgz)
	if rerr != nil || !bytes.Equal(got, body) {
		t.Errorf("tampered archive was modified (read err=%v, %d bytes)", rerr, len(got))
	}
	for _, a := range deps.Plan(dir) {
		if a.Group != fetch.GroupFirecracker {
			continue
		}
		if _, serr := os.Stat(a.Path); !os.IsNotExist(serr) {
			t.Errorf("output %s was installed despite the archive refusal (err=%v)", a.Path, serr)
		}
	}
}

// TestFetchFirecrackerGroupRejectsMismatchedDownload: a freshly downloaded
// archive whose digest does not match the expected pin is refused before it is
// renamed into place, leaving no archive and no outputs.
//
// Mutation that makes it red: skipping the verify on the temp file — the
// download is installed and the group proceeds.
func TestFetchFirecrackerGroupRejectsMismatchedDownload(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	body := syntheticFirecrackerTgz(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	deps.ArchiveURLs[fcTgz] = srv.URL
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	deps.Pins[fcTgz] = sha256Hex([]byte("a different download"))

	var stdout bytes.Buffer
	err := deps.FetchFirecrackerGroup(dir, false, &stdout)
	if err == nil {
		t.Fatalf("FetchFirecrackerGroup accepted a mismatched download:\n%s", stdout.String())
	}
	if !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Errorf("error does not report a sha256 mismatch: %v", err)
	}
	if !strings.Contains(err.Error(), "firecracker tarball") {
		t.Errorf("error does not name the firecracker tarball: %v", err)
	}
	if _, serr := os.Stat(fcTgz); !os.IsNotExist(serr) {
		t.Errorf("mismatched download was installed at %s (err=%v)", fcTgz, serr)
	}
	if strings.Contains(stdout.String(), "installed ") {
		t.Errorf("mismatched download still installed outputs:\n%s", stdout.String())
	}
}

// TestFetchFirecrackerGroupAcceptsPinnedDownload: the same download with the
// matching digest is installed and its outputs extracted and verified.
func TestFetchFirecrackerGroupAcceptsPinnedDownload(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	body := syntheticFirecrackerTgz(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	deps.ArchiveURLs[fcTgz] = srv.URL
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	deps.Pins[fcTgz] = sha256Hex(body)

	var stdout bytes.Buffer
	if err := deps.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("FetchFirecrackerGroup from a matching download: %v\n%s", err, stdout.String())
	}
	sum, err := fetch.FileSHA256(fcTgz)
	if err != nil {
		t.Fatalf("hash installed archive: %v", err)
	}
	wantArchive := deps.Pins[fcTgz]
	if sum != wantArchive {
		t.Errorf("installed archive sha256 = %s, want %s", sum, wantArchive)
	}
	for _, a := range deps.Plan(dir) {
		if a.Group != fetch.GroupFirecracker {
			continue
		}
		got, rerr := os.ReadFile(a.Path)
		if rerr != nil {
			t.Errorf("%s was not installed: %v", a.Path, rerr)
			continue
		}
		want := deps.Pins[a.Path]
		if sum, _ := fetch.FileSHA256(a.Path); sum != want {
			t.Errorf("%s sha256 = %s, want %s", a.Path, sum, want)
		}
		_ = got
	}
}

// TestFirecrackerArchivePinIsPinnedInProduction: the production fetch path
// passes a non-empty expected checksum — the published Firecracker tarball
// digest — so an existing archive that does not match it is refused at the
// archive step, before extraction. No pin override is installed here.
//
// Mutation that makes it red: passing want="" in FetchFirecrackerGroup — the
// seeded archive is accepted as TOFU and the error moves to the binary pin
// check inside InstallTmp (naming no firecracker tarball and no tarball pin).
func TestFirecrackerArchivePinIsPinnedInProduction(t *testing.T) {
	const want = "06094a1108ae9e82aa4c23a775aa92758f53f1175d422270d9d6162cb9ade558"
	if fetch.FirecrackerTarballSHA256 != want {
		t.Fatalf("FirecrackerTarballSHA256 = %q, want %q", fetch.FirecrackerTarballSHA256, want)
	}
	if len(fetch.FirecrackerTarballSHA256) != 64 {
		t.Fatalf("FirecrackerTarballSHA256 length = %d, want 64", len(fetch.FirecrackerTarballSHA256))
	}

	dir := filepath.Join(t.TempDir(), "assets")
	fcTgz := firecrackerArchivePath(dir)
	if err := os.MkdirAll(filepath.Dir(fcTgz), 0o755); err != nil {
		t.Fatalf("mkdir archive dir: %v", err)
	}
	if err := os.WriteFile(fcTgz, syntheticFirecrackerTgz(t), 0o644); err != nil {
		t.Fatalf("seed archive: %v", err)
	}

	deps := fetch.Deps{Arch: "amd64"}
	var stdout bytes.Buffer
	err := deps.FetchFirecrackerGroup(dir, false, &stdout)
	if err == nil {
		t.Fatalf("production fetch accepted an archive that does not match the pinned digest:\n%s", stdout.String())
	}
	if !strings.Contains(err.Error(), "firecracker tarball") {
		t.Errorf("error does not name the firecracker tarball: %v", err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error does not carry the pinned tarball digest %s: %v", want, err)
	}
	if !strings.Contains(err.Error(), fcTgz) {
		t.Errorf("error does not name the archive path %s: %v", fcTgz, err)
	}
	if strings.Contains(stdout.String(), "fetching firecracker-v") {
		t.Errorf("extraction ran despite the archive refusal:\n%s", stdout.String())
	}
}

// TestArchiveSeamDefaultsAndOverrides pins the dependency contract: with no
// override installed ArchivePin and ArchiveURL return their production
// arguments, and a per-test Deps override changes the lookup without touching
// any package state.
//
// Mutation that makes it red: applying an override when the map is empty, or
// ignoring the map when an entry is present.
func TestArchiveSeamDefaultsAndOverrides(t *testing.T) {
	const path = "/tmp/example-firecracker.tgz"
	const realPin = fetch.FirecrackerTarballSHA256
	const realURL = "https://example.invalid/firecracker.tgz"

	base := fetch.Deps{Arch: "amd64"}
	if got := base.ArchivePin(path, realPin); got != realPin {
		t.Fatalf("ArchivePin default = %q, want %q", got, realPin)
	}
	if got := base.ArchiveURL(path, realURL); got != realURL {
		t.Fatalf("ArchiveURL default = %q, want %q", got, realURL)
	}

	over := fetch.Deps{
		Arch:        "amd64",
		Pins:        map[string]string{path: "override-pin"},
		ArchiveURLs: map[string]string{path: "http://override.invalid/archive.tgz"},
	}
	if got := over.ArchivePin(path, realPin); got != "override-pin" {
		t.Errorf("ArchivePin override = %q, want %q", got, "override-pin")
	}
	if got := over.ArchiveURL(path, realURL); got != "http://override.invalid/archive.tgz" {
		t.Errorf("ArchiveURL override = %q, want %q", got, "http://override.invalid/archive.tgz")
	}

	empty := fetch.Deps{Arch: "amd64", Pins: map[string]string{}, ArchiveURLs: map[string]string{}}
	if got := empty.ArchivePin(path, realPin); got != realPin {
		t.Errorf("ArchivePin with empty map = %q, want %q", got, realPin)
	}
	if got := empty.ArchiveURL(path, realURL); got != realURL {
		t.Errorf("ArchiveURL with empty map = %q, want %q", got, realURL)
	}
}
