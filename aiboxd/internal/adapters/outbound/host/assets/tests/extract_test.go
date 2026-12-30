package tests

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/extract"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// --- synthetic archives ---------------------------------------------------------

// tarEntry is one member of a synthetic archive: a regular file with body, or a
// symlink to linkname when the typeflag says so.
type tarEntry struct {
	name     string
	typeflag byte
	body     string
	linkname string
}

// writeGzipTar writes entries to a gzip-compressed tar inside dir and returns
// its path. gzip is one of the two formats openArchive sniffs by magic, so this
// exercises the same reader the real archives go through.
func writeGzipTar(t *testing.T, dir string, entries ...tarEntry) string {
	t.Helper()
	path := filepath.Join(dir, "synthetic.tgz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		mode := int64(0o644)
		if e.typeflag == tar.TypeSymlink {
			mode = 0o777
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Mode:     mode,
			Size:     int64(len(e.body)),
			Linkname: e.linkname,
		}
		if hdr.Typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if hdr.Typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write header %s: %v", e.name, err)
		}
		if hdr.Typeflag == tar.TypeReg && e.body != "" {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("write body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
	return path
}

// readExtracted reads an extracted temp file and removes it.
func readExtracted(t *testing.T, path string) string {
	t.Helper()
	t.Cleanup(func() { os.Remove(path) })
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read extracted %s: %v", path, err)
	}
	return string(b)
}

// firecrackerArchive mirrors the real firecracker tgz: every member one
// directory down, named release-v<version>-x86_64/<file>.
func firecrackerArchive(t *testing.T) string {
	t.Helper()
	prefix := "release-v" + fetch.FirecrackerVersion + "-x86_64/"
	return writeGzipTar(t, t.TempDir(),
		tarEntry{name: prefix + "LICENSE", body: "license text"},
		tarEntry{name: prefix + "SHA256SUMS", body: "sums"},
		tarEntry{name: prefix + "firecracker-v" + fetch.FirecrackerVersion + "-x86_64", body: "FIRECRACKER"},
		tarEntry{name: prefix + "jailer-v" + fetch.FirecrackerVersion + "-x86_64", body: "JAILER"},
	)
}

// --- the lookup rule ------------------------------------------------------------

// TestExtractMemberFindsNestedMember is the regression for the shipped defect:
// the firecracker tarball nests every member one directory down, and the
// extractor matched only a root-level name, so `make assets` failed with
// "archive ... has no member firecracker-v1.17.0-x86_64".
//
// Mutation that makes it red: requiring an exact root-level match (the old
// behaviour) — the member is under release-v1.17.0-x86_64/ and is not found.
func TestExtractMemberFindsNestedMember(t *testing.T) {
	archive := firecrackerArchive(t)
	name := "firecracker-v" + fetch.FirecrackerVersion + "-x86_64"

	tmp, err := extract.ExtractMember(archive, name, os.Stderr)
	if err != nil {
		t.Fatalf("extract.ExtractMember(%q) from a nested archive: %v", name, err)
	}
	if got := readExtracted(t, tmp); got != "FIRECRACKER" {
		t.Errorf("extracted body = %q, want %q", got, "FIRECRACKER")
	}

	jtmp, err := extract.ExtractMember(archive, "jailer-v"+fetch.FirecrackerVersion+"-x86_64", os.Stderr)
	if err != nil {
		t.Fatalf("extract.ExtractMember(jailer) from a nested archive: %v", err)
	}
	if got := readExtracted(t, jtmp); got != "JAILER" {
		t.Errorf("jailer body = %q, want %q", got, "JAILER")
	}
}

// TestExtractMemberFindsFlatMember: a flat archive (the name at the root) must
// keep working. Both shapes resolve through the same rule.
//
// Mutation that makes it red: requiring a directory prefix — the member here is
// at the archive root and is no longer found.
func TestExtractMemberFindsFlatMember(t *testing.T) {
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "firecracker", body: "FLAT"},
		tarEntry{name: "other", body: "nope"},
	)
	tmp, err := extract.ExtractMember(archive, "firecracker", os.Stderr)
	if err != nil {
		t.Fatalf("extractMember from a flat archive: %v", err)
	}
	if got := readExtracted(t, tmp); got != "FLAT" {
		t.Errorf("extracted body = %q, want %q", got, "FLAT")
	}
}

// TestExtractMemberFindsPathWithMembersDir: the kata lookup passes a full
// member path (opt/kata/share/kata-containers/...), and the kata archive spells
// it with a leading "./". normalizeMember already strips that; this pins it so
// the shared rule cannot regress the path-with-directory argument.
func TestExtractMemberFindsPathWithMembersDir(t *testing.T) {
	member := fetch.KataMembersDir + fetch.KataKernelName
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "./" + member, body: "KERNEL"},
	)
	tmp, err := extract.ExtractMember(archive, member, os.Stderr)
	if err != nil {
		t.Fatalf("extract.ExtractMember(./%s): %v", member, err)
	}
	if got := readExtracted(t, tmp); got != "KERNEL" {
		t.Errorf("extracted body = %q, want %q", got, "KERNEL")
	}
}

// TestExtractMemberResolvesSymlinkAtNestedPath: kata stores vmlinux.container
// and kata-containers.img as symlinks beside their targets. The symlink's bytes
// are the target's, and the target lives under the same prefix.
//
// Mutation that makes it red: not recording/resolving the link, which reports
// "has no member" for the symlink name.
func TestExtractMemberResolvesSymlinkAtNestedPath(t *testing.T) {
	member := fetch.KataMembersDir + "kata-containers.img"
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "./" + fetch.KataMembersDir + "kata-ubuntu-resolute.image", body: "IMAGE"},
		tarEntry{
			name:     "./" + member,
			typeflag: tar.TypeSymlink,
			linkname: "kata-ubuntu-resolute.image",
		},
	)
	tmp, err := extract.ExtractMember(archive, member, os.Stderr)
	if err != nil {
		t.Fatalf("extractMember through a symlink: %v", err)
	}
	if got := readExtracted(t, tmp); got != "IMAGE" {
		t.Errorf("extracted body = %q, want %q (the link target's bytes)", got, "IMAGE")
	}
}

// TestExtractMemberResolvesSymlinkChain: a two-hop chain a -> b -> c still
// resolves to the regular member's bytes.
func TestExtractMemberResolvesSymlinkChain(t *testing.T) {
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "dir/a", typeflag: tar.TypeSymlink, linkname: "b"},
		tarEntry{name: "dir/b", typeflag: tar.TypeSymlink, linkname: "c"},
		tarEntry{name: "dir/c", body: "CHAIN"},
	)
	tmp, err := extract.ExtractMember(archive, "dir/a", os.Stderr)
	if err != nil {
		t.Fatalf("extractMember through a 2-hop symlink chain: %v", err)
	}
	if got := readExtracted(t, tmp); got != "CHAIN" {
		t.Errorf("extracted body = %q, want %q", got, "CHAIN")
	}
}

// TestExtractMemberRejectsSymlinkCycle: a -> b -> a must be an error, not an
// unbounded recursion.
func TestExtractMemberRejectsSymlinkCycle(t *testing.T) {
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "a", typeflag: tar.TypeSymlink, linkname: "b"},
		tarEntry{name: "b", typeflag: tar.TypeSymlink, linkname: "a"},
	)
	if _, err := extract.ExtractMember(archive, "a", os.Stderr); err == nil {
		t.Fatal("extractMember resolved a symlink cycle instead of failing")
	} else if !strings.Contains(err.Error(), "cycle") {
		t.Errorf("error does not report a cycle: %v", err)
	}
}

// TestExtractMemberRejectsSelfSymlink: a -> a must fail rather than loop.
func TestExtractMemberRejectsSelfSymlink(t *testing.T) {
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "a", typeflag: tar.TypeSymlink, linkname: "a"},
	)
	if _, err := extract.ExtractMember(archive, "a", os.Stderr); err == nil {
		t.Fatal("extractMember resolved a self-referential symlink instead of failing")
	}
}

// TestExtractMemberResolvesHardlinkRelativeToArchiveRoot: a tar hardlink's
// Linkname is archive-root-relative, not relative to the member's directory.
func TestExtractMemberResolvesHardlinkRelativeToArchiveRoot(t *testing.T) {
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "base.bin", body: "BASE"},
		tarEntry{name: "sub/link.bin", typeflag: tar.TypeLink, linkname: "base.bin"},
	)
	tmp, err := extract.ExtractMember(archive, "sub/link.bin", os.Stderr)
	if err != nil {
		t.Fatalf("extractMember through a hardlink: %v", err)
	}
	if got := readExtracted(t, tmp); got != "BASE" {
		t.Errorf("extracted body = %q, want %q", got, "BASE")
	}
}

// TestExtractMemberPrefersExactPathAmongSameBaseNames: when two members share a
// base name, an exact path argument wins over depth-based preference.
//
// The fixture puts the exact match SECOND deliberately: the first member's base
// name matches too, so a "first base-name match wins" rule would return SHALLOW
// and this test would have to fail.
//
// Mutation that makes it red: returning the first base-name match, which would
// hand back the shallow copy regardless of the exact argument.
func TestExtractMemberPrefersExactPathAmongSameBaseNames(t *testing.T) {
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "a/vmlinux", body: "SHALLOW"},
		tarEntry{name: "a/b/vmlinux", body: "DEEP"},
	)
	tmp, err := extract.ExtractMember(archive, "a/b/vmlinux", os.Stderr)
	if err != nil {
		t.Fatalf("extract.ExtractMember(exact path): %v", err)
	}
	if got := readExtracted(t, tmp); got != "DEEP" {
		t.Errorf("exact-path body = %q, want %q", got, "DEEP")
	}
}

// TestExtractMemberAmbiguousBaseNameFailsNamingCandidates: two members with the
// same base name and no exact-path argument is ambiguity, not a choice. The
// error must name both candidates so the operator can decide.
//
// Mutation that makes it red: picking one silently (the old first-match scan
// would have returned whichever came first).
func TestExtractMemberAmbiguousBaseNameFailsNamingCandidates(t *testing.T) {
	archive := writeGzipTar(t, t.TempDir(),
		tarEntry{name: "one/vmlinux", body: "ONE"},
		tarEntry{name: "two/vmlinux", body: "TWO"},
	)
	tmp, err := extract.ExtractMember(archive, "vmlinux", os.Stderr)
	if err == nil {
		os.Remove(tmp)
		t.Fatal("extractMember resolved an ambiguous base name instead of failing")
	}
	for _, want := range []string{"one/vmlinux", "two/vmlinux"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name candidate %q: %v", want, err)
		}
	}
}

// TestExtractMemberMissingNamesTheName: an absent member is still an error that
// names it, and the message says which rule was applied.
func TestExtractMemberMissingNamesTheName(t *testing.T) {
	archive := firecrackerArchive(t)
	if _, err := extract.ExtractMember(archive, "definitely-not-there", os.Stderr); err == nil {
		t.Fatal("extractMember found a member that does not exist")
	} else if !strings.Contains(err.Error(), "definitely-not-there") {
		t.Errorf("error does not name the member: %v", err)
	}
}

// TestExtractMemberNestedKeepsOnlyWantedBytes: extraction must still stream only
// the wanted member; the body check above is the byte-level assertion, and this
// guards the size line for the record.
func TestExtractMemberNestedKeepsOnlyWantedBytes(t *testing.T) {
	archive := firecrackerArchive(t)
	tmp, err := extract.ExtractMember(archive, "jailer-v"+fetch.FirecrackerVersion+"-x86_64", os.Stderr)
	if err != nil {
		t.Fatalf("extractMember: %v", err)
	}
	defer os.Remove(tmp)
	got := readExtracted(t, tmp)
	if len(got) != len("JAILER") {
		t.Errorf("extracted %d bytes, want %d", len(got), len("JAILER"))
	}
}

// --- the real archive -----------------------------------------------------------

// TestRealFirecrackerArchiveIsLocatable is the opt-in check against the actual
// downloaded tarball. Set FIRECRACKER_REAL_TGZ to its path; it is skipped
// otherwise, the same way KATA_REAL_IMG gates real_image_test.go. It is
// evidence for a human, not a CI gate: a CI runner has no such file.
//
// It asserts both binaries the plan needs are locatable and pins their sizes
// from the archive listing (3676680 and 2243000).
func TestRealFirecrackerArchiveIsLocatable(t *testing.T) {
	archive := os.Getenv("FIRECRACKER_REAL_TGZ")
	if archive == "" {
		t.Skip("FIRECRACKER_REAL_TGZ not set")
	}
	for _, want := range []struct {
		name string
		size int64
	}{
		{"firecracker-v" + fetch.FirecrackerVersion + "-x86_64", 3676680},
		{"jailer-v" + fetch.FirecrackerVersion + "-x86_64", 2243000},
	} {
		tmp, err := extract.ExtractMember(archive, want.name, os.Stderr)
		if err != nil {
			t.Errorf("real archive: %s: %v", want.name, err)
			continue
		}
		size, err := fetch.FileSize(tmp)
		if err != nil {
			os.Remove(tmp)
			t.Errorf("real archive: stat %s: %v", want.name, err)
			continue
		}
		sum, err := fetch.FileSHA256(tmp)
		os.Remove(tmp)
		if err != nil {
			t.Errorf("real archive: hash %s: %v", want.name, err)
			continue
		}
		t.Logf("real archive member %s: %d bytes sha256=%s", want.name, size, sum)
		if size != want.size {
			t.Errorf("%s: %d bytes, want %d", want.name, size, want.size)
		}
	}
}

// TestRealKataArchiveResolvesSymlinkedMembers is the opt-in check against the
// on-disk kata tarball. Set KATA_REAL_TGZ to its path; skipped otherwise. It
// resolves the two symlink members through the same extractMember rule the
// firecracker binaries go through, which is the point of the shared path.
func TestRealKataArchiveResolvesSymlinkedMembers(t *testing.T) {
	archive := os.Getenv("KATA_REAL_TGZ")
	if archive == "" {
		t.Skip("KATA_REAL_TGZ not set")
	}
	for _, member := range []string{
		fetch.KataMembersDir + fetch.KataKernelName,
		fetch.KataMembersDir + fetch.KataKernelLink,
		fetch.KataMembersDir + fetch.KataDiskImage,
	} {
		tmp, err := extract.ExtractMember(archive, member, os.Stderr)
		if err != nil {
			t.Errorf("real kata archive: %s: %v", member, err)
			continue
		}
		size, serr := fetch.FileSize(tmp)
		sum, herr := fetch.FileSHA256(tmp)
		os.Remove(tmp)
		if serr != nil || herr != nil {
			t.Errorf("real kata archive: %s: stat=%v hash=%v", member, serr, herr)
			continue
		}
		t.Logf("real kata archive member %s: %d bytes sha256=%s", member, size, sum)
	}
}

// TestFetchFirecrackerGroupFromLocalArchive proves the whole fetch path —
// ensureArchive, the nested lookup, installTmp's pin check, the install — with
// no network, by seeding the archive path first so ensureArchive verifies the
// on-disk file instead of downloading it. The archive and both binaries are
// synthetic, so their digests are supplied through the test pin seam (the
// production pins are the published
// FirecrackerTarballSHA256/FirecrackerSHA256/JailerSHA256 constants); what is
// proven end to end is that a nested member is extracted, verified against its
// pin and installed at the planned path.
//
// Mutation that makes it red: the old root-only member match — ensureArchive
// passes, then extraction fails with "has no member", so nothing is installed.
func TestFetchFirecrackerGroupFromLocalArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()

	// Seed the archive where fetchFirecrackerGroup will look for it, and pin
	// it by path so ensureArchive verifies it without a download.
	fcTgz := firecrackerArchivePath(dir)
	if err := os.MkdirAll(filepath.Dir(fcTgz), 0o755); err != nil {
		t.Fatalf("mkdir archive dir: %v", err)
	}
	body := gzipTarBytes(t,
		tarEntry{name: "release-v" + fetch.FirecrackerVersion + "-x86_64/firecracker-v" + fetch.FirecrackerVersion + "-x86_64", body: "FIRECRACKER"},
		tarEntry{name: "release-v" + fetch.FirecrackerVersion + "-x86_64/jailer-v" + fetch.FirecrackerVersion + "-x86_64", body: "JAILER"},
	)
	if err := os.WriteFile(fcTgz, body, 0o644); err != nil {
		t.Fatalf("seed archive: %v", err)
	}
	deps.Pins[fcTgz] = sha256Hex(body)

	// Pin the two outputs to the seeded bodies' digests.
	for _, a := range deps.Plan(dir) {
		switch a.Name {
		case "firecracker-v" + fetch.FirecrackerVersion + "-x86_64":
			deps.Pins[a.Path] = sha256Hex([]byte("FIRECRACKER"))
		case "jailer-v" + fetch.FirecrackerVersion + "-x86_64":
			deps.Pins[a.Path] = sha256Hex([]byte("JAILER"))
		}
	}

	var stdout bytes.Buffer
	if err := deps.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("fetchFirecrackerGroup from a local archive: %v\n%s", err, stdout.String())
	}

	for _, a := range deps.Plan(dir) {
		if a.Group != fetch.GroupFirecracker {
			continue
		}
		got, err := os.ReadFile(a.Path)
		if err != nil {
			t.Errorf("%s was not installed: %v", a.Path, err)
			continue
		}
		t.Logf("installed %s (%d bytes)", a.Path, len(got))
		want := deps.Pins[a.Path]
		if sum, _ := fetch.FileSHA256(a.Path); sum != want {
			t.Errorf("%s sha256 = %s, want %s", a.Path, sum, want)
		}
	}
}

// gzipTarBytes is writeGzipTar's body, returned rather than written to a file.
func gzipTarBytes(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(e.body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write header %s: %v", e.name, err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatalf("write body %s: %v", e.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}
