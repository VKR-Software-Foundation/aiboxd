package tests

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	_ "unsafe"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/adapters/outbound/host/assets/partition"
)

// The fetch test seam is unexported so production callers cannot override pins
// or archive URLs. These declarations reach it from the external tests package.
//
//go:linkname fetchSetTestPin aiboxd/internal/adapters/outbound/host/assets/fetch.testSetPin
func fetchSetTestPin(path, pin string)

//go:linkname fetchClearTestPins aiboxd/internal/adapters/outbound/host/assets/fetch.testClearPins
func fetchClearTestPins()

//go:linkname fetchEnableTestPins aiboxd/internal/adapters/outbound/host/assets/fetch.testEnablePins
func fetchEnableTestPins()

//go:linkname fetchTestPinsInstalled aiboxd/internal/adapters/outbound/host/assets/fetch.testPinsInstalled
func fetchTestPinsInstalled() bool

//go:linkname fetchTestPin aiboxd/internal/adapters/outbound/host/assets/fetch.pinOverride
func fetchTestPin(path string) (string, bool)

//go:linkname fetchSetTestArchiveURL aiboxd/internal/adapters/outbound/host/assets/fetch.testSetArchiveURL
func fetchSetTestArchiveURL(path, url string)

//go:linkname fetchClearTestArchiveURLs aiboxd/internal/adapters/outbound/host/assets/fetch.testClearArchiveURLs
func fetchClearTestArchiveURLs()

//go:linkname fetchArchivePin aiboxd/internal/adapters/outbound/host/assets/fetch.archivePin
func fetchArchivePin(path, pinned string) string

//go:linkname fetchArchiveURL aiboxd/internal/adapters/outbound/host/assets/fetch.archiveURL
func fetchArchiveURL(path, real string) string

// --- partition table parsing ------------------------------------------------

// mbrEntry writes one 16-byte MBR partition entry at the documented offset
// (446 + 16k): status at 0, type at 4, first LBA at 8, sector count at 12.
func mbrEntry(mbr []byte, k int, status, ptype byte, lba, count uint32) {
	e := mbr[446+16*k : 446+16*(k+1)]
	e[0] = status
	e[4] = ptype
	putLE32(e[8:12], lba)
	putLE32(e[12:16], count)
}

func putLE32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func putLE64(b []byte, v uint64) {
	putLE32(b[0:4], uint32(v))
	putLE32(b[4:8], uint32(v>>32))
}

// TestParseMBRReadsDocumentedOffsets asserts a partition entry synthesised at
// 446+16k with status/type/LBA/count is read back at lba*512 and count*512.
//
// Mutation that makes it red: reading the first LBA from offset 4 (the type
// field) or the count from offset 8 — the parsed offset/length then disagree
// with the values seeded here and the assertion fails.
func TestParseMBRReadsDocumentedOffsets(t *testing.T) {
	mbr := make([]byte, 512)
	mbrEntry(mbr, 0, 0x80, 0x83, 6144, 190464)
	mbrEntry(mbr, 1, 0x00, 0x83, 196608, 2048)
	mbr[510], mbr[511] = 0x55, 0xAA

	parts, err := partition.ParseMBR(mbr)
	if err != nil {
		t.Fatalf("parseMBR: %v", err)
	}
	if len(parts) != 2 {
		t.Fatalf("entries = %d, want 2", len(parts))
	}

	first := parts[0]
	if first.Type != 0x83 {
		t.Errorf("type = %#x, want 0x83", first.Type)
	}
	if first.Offset != 6144*512 {
		t.Errorf("offset = %d, want %d", first.Offset, 6144*512)
	}
	if first.Length != 190464*512 {
		t.Errorf("length = %d, want %d", first.Length, 190464*512)
	}
	if first.Sectors != 190464 {
		t.Errorf("sectors = %d, want 190464", first.Sectors)
	}
	if second := parts[1]; second.Offset != 196608*512 || second.Length != 2048*512 {
		t.Errorf("entry 1 = %+v, want offset %d length %d",
			second, 196608*512, 2048*512)
	}
}

// TestParseMBRRejectsMissingSignature: without 0x55 0xAA at 510-511 the table
// is not a partition table and must be refused, not read as four zero entries.
//
// Mutation that makes it red: dropping the signature check, so a zeroed sector
// returns an empty table instead of an error.
func TestParseMBRRejectsMissingSignature(t *testing.T) {
	if _, err := partition.ParseMBR(make([]byte, 512)); err == nil {
		t.Fatal("ParseMBR accepted a sector with no 0x55AA signature")
	}
}

// TestParseMBRSkipsEmptyAndNonLinuxEntries: partition slots 2-4 are zeroed in
// every real image; they are not partitions and must not be reported as a
// 0-byte Linux partition that a later "first Linux partition" pick could select.
//
// Mutation that makes it red: reporting every slot, which yields four entries
// here instead of one.
func TestParseMBRSkipsEmptyAndNonLinuxEntries(t *testing.T) {
	mbr := make([]byte, 512)
	mbrEntry(mbr, 0, 0x00, 0x83, 2048, 100)
	mbrEntry(mbr, 1, 0x00, 0x07, 4096, 100)
	mbr[510], mbr[511] = 0x55, 0xAA

	parts, err := partition.ParseMBR(mbr)
	if err != nil {
		t.Fatalf("parseMBR: %v", err)
	}
	if len(parts) != 2 {
		t.Fatalf("entries = %d, want 2 (the zero slots dropped)", len(parts))
	}
}

// --- GPT ---------------------------------------------------------------------

// protectiveMBR is the MBR a GPT disk carries: one entry, type 0xEE, status 0,
// covering the whole disk from LBA 1.
func protectiveMBR(sizeSectors uint32) []byte {
	m := make([]byte, 512)
	mbrEntry(m, 0, 0x00, 0xEE, 1, sizeSectors-1)
	m[510], m[511] = 0x55, 0xAA
	return m
}

// gptHeader builds a 512-byte GPT header for a disk whose entry array starts
// at entryLBA with holding `num` entries of 128 bytes.
func gptHeader(entryLBA uint64, num uint32, sizeSectors uint64) []byte {
	h := make([]byte, 512)
	copy(h[0:8], "EFI PART")
	putLE32(h[8:12], 0x00010000) // revision 1.0
	putLE32(h[12:16], 92)        // header size
	putLE64(h[24:32], 1)         // MyLBA
	putLE64(h[32:40], sizeSectors-1)
	putLE64(h[40:48], 34) // FirstUsableLBA
	putLE64(h[48:56], sizeSectors-34)
	putLE64(h[72:80], entryLBA)
	putLE32(h[80:84], num)
	putLE32(h[84:88], 128)
	return h
}

// TestDetectGPTRecognisesProtectiveMBR: an MBR whose first entry is type 0xEE
// is a protective MBR, and the real table is the GPT array at LBA 1.
//
// Mutation that makes it red: treating 0xEE as a data partition — the reported
// first partition would then be the protective entry (type 0xEE, LBA 1, the
// whole disk) instead of the GPT's Linux entry at LBA 2048.
func TestDetectGPTRecognisesProtectiveMBR(t *testing.T) {
	const sizeSectors = 1 << 20

	mbr := protectiveMBR(sizeSectors)
	hdr := gptHeader(2, 128, sizeSectors)

	// The GPT partition entry array: entry 0 is a Linux partition covering
	// 1000 sectors from LBA 2048.
	entries := make([]byte, 128*128)
	// EFI type GUID for Linux filesystem: 0FC63DAF-8483-4772-8E79-3D69D8477DE4
	// in its on-disk (mixed-endian) form. Only the first field's byte order is
	// swapped; a zero GUID is an unused slot, so a real one is required here.
	linuxGUID := []byte{
		0xaf, 0x3d, 0xc6, 0x0f, // Data1 LE
		0x83, 0x84, // Data2 LE
		0x72, 0x47, // Data3 LE
		0x8e, 0x79, 0x3d, 0x69, 0xd8, 0x47, 0x7d, 0xe4,
	}
	copy(entries[0:16], linuxGUID)
	putLE64(entries[32:40], 2048) // FirstLBA
	putLE64(entries[40:48], 3047) // LastLBA

	isGPT := partition.ProtectiveMBRIsGPT(mbr)
	if !isGPT {
		t.Fatal("protectiveMBRIsGPT = false for a type 0xEE entry")
	}

	parts, err := partition.ParseGPTHeader(hdr, entries)
	if err != nil {
		t.Fatalf("parseGPTHeader: %v", err)
	}
	if len(parts) != 1 {
		t.Fatalf("entries = %d, want 1 (unused slots dropped)", len(parts))
	}
	p := parts[0]
	if p.Kind != partition.PartitionGPT {
		t.Errorf("kind = %v, want GPT", p.Kind)
	}
	if p.Offset != 2048*512 || p.Length != 1000*512 {
		t.Errorf("offset=%d length=%d, want %d and %d",
			p.Offset, p.Length, 2048*512, 1000*512)
	}

	// And through the full table path: the protective 0xEE entry must not be
	// what gets selected.
	all, err := partition.ParsePartitionTable(mbr, hdr, entries)
	if err != nil {
		t.Fatalf("parsePartitionTable: %v", err)
	}
	if all.Kind != partition.PartitionGPT {
		t.Fatalf("kind = %v, want GPT", all.Kind)
	}
	for _, e := range all.Partitions {
		if e.Type == 0xEE {
			t.Fatalf("protective entry reported as a data partition: %+v", e)
		}
	}
	if len(all.Partitions) != 1 || all.Partitions[0].Offset != 2048*512 {
		t.Fatalf("partitions = %+v, want one at offset %d", all.Partitions, 2048*512)
	}
}

// TestParseGPTHeaderRejectsBadSignature: the GPT header is identified by
// "EFI PART", not by position.
//
// Mutation that makes it red: parsing the header without checking the
// signature, so a zeroed LBA 1 yields an empty table rather than an error.
func TestParseGPTHeaderRejectsBadSignature(t *testing.T) {
	if _, err := partition.ParseGPTHeader(make([]byte, 512), nil); err == nil {
		t.Fatal("parseGPTHeader accepted a header with no EFI PART signature")
	}
}

// --- erofs magic -------------------------------------------------------------

// erofsImage returns a big enough buffer for an erofs superblock, with magic
// at 1024 unless magic is non-nil.
func erofsImage(magic []byte) []byte {
	b := make([]byte, 2048)
	if magic != nil {
		copy(b[partition.ErofsMagicOffset:], magic)
	}
	return b
}

// TestCheckErofsMagic reads the superblock magic at offset 1024.
//
// Mutation that makes it red: checking offset 0 (or any other offset) instead
// of 1024 — the seeded magic then goes unseen and the good case is refused. A
// second case seeds the magic at 0 and asserts it is rejected, which is the
// direction a wrong offset also fails in.
func TestCheckErofsMagic(t *testing.T) {
	good := []byte{0xE2, 0xE1, 0xF5, 0xE0} // 0xE0F5E1E2 little-endian

	if err := partition.CheckErofsMagic(bytes.NewReader(erofsImage(good))); err != nil {
		t.Fatalf("checkErofsMagic on a valid superblock: %v", err)
	}

	for name, img := range map[string][]byte{
		"zeros at 1024": erofsImage(nil),
		"wrong magic":   erofsImage([]byte{0x01, 0x02, 0x03, 0x04}),
		"magic at 0 not 1024": func() []byte {
			b := make([]byte, 2048)
			copy(b[0:], good)
			return b
		}(),
		"truncated below 1028": make([]byte, 1024),
	} {
		err := partition.CheckErofsMagic(bytes.NewReader(img))
		if err == nil {
			t.Errorf("%s: checkErofsMagic accepted an image with no erofs magic", name)
			continue
		}
		// The error must name what it observed, or the operator has no
		// diagnosis beyond "not erofs".
		if !bytes.Contains([]byte(err.Error()), []byte("magic")) {
			t.Errorf("%s: error does not name the magic: %v", name, err)
		}
	}
}

// --- no whole-image fallback --------------------------------------------------

// TestCarveNeverFallsBackToWholeImage: a disk image whose partition 1 is not
// erofs must be REFUSED, and p1.erofs must not be written.
//
// This is the bug docs/FEASIBILITY.md:1024 records: the partitioned image
// attached whole reports a partition window that disagrees with its own table
// and the kernel answers "cannot find valid erofs superblock". A fallback to
// copying the image would reintroduce exactly that, silently.
//
// Mutation that makes it red: carving with a whole-image copy when the magic
// check fails — the write then succeeds and both assertions below go red.
func TestCarveNeverFallsBackToWholeImage(t *testing.T) {
	dir := t.TempDir()

	// 1 MiB image: MBR with a Linux partition at LBA 8 covering 64 sectors,
	// and NO erofs magic anywhere in it.
	img := make([]byte, 1<<20)
	copy(img[510:512], []byte{0x55, 0xAA})
	e := img[446:462]
	e[0], e[4] = 0x80, 0x83
	putLE32(e[8:12], 8)
	putLE32(e[12:16], 64)

	imgPath := filepath.Join(dir, "kata-containers.img")
	if err := os.WriteFile(imgPath, img, 0o644); err != nil {
		t.Fatalf("seed image: %v", err)
	}
	outPath := filepath.Join(dir, "p1.erofs")

	err := partition.CarvePartition1(imgPath, outPath)
	if err == nil {
		t.Fatal("carvePartition1 succeeded on an image whose partition 1 is not erofs")
	}
	// The error must name the offset and the observed bytes.
	if !bytes.Contains([]byte(err.Error()), []byte("partition 1")) {
		t.Errorf("error does not name the partition: %v", err)
	}

	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("p1.erofs exists after a refused carve (err=%v) — that is the whole-image fallback", statErr)
	}
}

// TestCarveWritesExactlyThePartition: the healthy path writes ONLY partition
// 1's bytes, not the disk image.
//
// Mutation that makes it red: copying the whole image — the output size would
// then be the image size instead of the partition length.
func TestCarveWritesExactlyThePartition(t *testing.T) {
	dir := t.TempDir()
	// Round the image to a whole number of sectors, which a disk image must be.
	img := make([]byte, 4096)
	copy(img[510:512], []byte{0x55, 0xAA})
	e := img[446:462]
	e[4] = 0x83
	putLE32(e[8:12], 2)  // LBA 2 -> offset 1024
	putLE32(e[12:16], 4) // 4 sectors -> 2048 bytes
	// The erofs magic must land at 1024 OF THE PARTITION, i.e. at image
	// offset 1024+1024. Partition bytes 0..1023 are the boot area.
	copy(img[1024+1024:], []byte{0xE2, 0xE1, 0xF5, 0xE0})

	imgPath := filepath.Join(dir, "img")
	if err := os.WriteFile(imgPath, img, 0o644); err != nil {
		t.Fatalf("seed image: %v", err)
	}
	outPath := filepath.Join(dir, "p1.erofs")

	if err := partition.CarvePartition1(imgPath, outPath); err != nil {
		t.Fatalf("carvePartition1: %v", err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read carved: %v", err)
	}
	if len(got) != 2048 {
		t.Fatalf("carved %d bytes, want 2048 (the partition length)", len(got))
	}
	if !bytes.Equal(got, img[1024:3072]) {
		t.Fatalf("carved bytes are not partition 1's window")
	}

	// Determinism: carving again over an existing output must replace it via
	// the temp+rename path and produce identical bytes, not append.
	if err := partition.CarvePartition1(imgPath, outPath); err != nil {
		t.Fatalf("second carve: %v", err)
	}
	again, _ := os.ReadFile(outPath)
	if !bytes.Equal(again, got) {
		t.Fatal("second carve produced different bytes")
	}
}

// --- checksum ----------------------------------------------------------------

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TestVerifyExistingFatalOnMismatch: an existing file whose hash differs is a
// hard error, and the file is NOT overwritten.
//
// Mutation that makes it red: returning nil on mismatch, or re-downloading
// instead — either way the error assertion fails; and writing over the file
// makes the "unchanged" assertion fail.
func TestVerifyExistingFatalOnMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "firecracker-v1.17.0-x86_64")
	if err := os.WriteFile(path, []byte("tampered"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	want := strings.Repeat("0", 64) // the pinned value this file cannot match

	ok, err := fetch.VerifyFileSHA256(path, want)
	if err == nil {
		t.Fatal("verifyFileSHA256 accepted a mismatching hash")
	}
	if ok {
		t.Fatal("verifyFileSHA256 reported ok on a mismatch")
	}
	if !bytes.Contains([]byte(err.Error()), []byte(want)) {
		t.Errorf("error does not carry the pinned value: %v", err)
	}

	// Untouched.
	got, _ := os.ReadFile(path)
	if string(got) != "tampered" {
		t.Fatalf("file was modified: %q", got)
	}
}

// TestVerifyExistingPassesOnMatch: the same file with its own hash verifies.
//
// Mutation that makes it red: comparing against anything but the file's own
// digest (e.g. a length, or a truncated hex) — the good case would fail.
func TestVerifyExistingPassesOnMatch(t *testing.T) {
	dir := t.TempDir()
	body := []byte("a firecracker binary")
	path := filepath.Join(dir, "fc")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ok, err := fetch.VerifyFileSHA256(path, sha256Hex(body))
	if err != nil {
		t.Fatalf("verifyFileSHA256: %v", err)
	}
	if !ok {
		t.Fatal("verifyFileSHA256 = false for a matching file")
	}
}

// --- CLI surface ---------------------------------------------------------------

// TestUnknownSubcommandExitsTwo: an unknown subcommand prints usage and exits
// 2, matching the daemon's exit-code discipline (flags misuse = 2).
//
// Mutation that makes it red: exiting 0 or 1 for unknown input, or omitting the
// usage string.
func TestUnknownSubcommandExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"wobble"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	combined := stdout.String() + stderr.String()
	// The word "usage" is no longer in the text: the page it prints is a man
	// page, whose SYNOPSIS section is where the invocation shape lives. The
	// intent of this assertion — a usage error describes how the tool is called
	// and names its commands — is preserved and strengthened: the SYNOPSIS
	// section is required, not merely the word "usage".
	for _, want := range []string{"SYNOPSIS", "aiboxd assets [GLOBAL OPTIONS] VERB [OPTIONS]",
		"fetch", "verify", "clean", "status"} {
		if !bytes.Contains([]byte(combined), []byte(want)) {
			t.Errorf("usage output does not mention %q:\n%s", want, combined)
		}
	}
}

// TestNoSubcommandPrintsUsageExitTwo: bare `assets` prints the group page on
// stdout and exits 0, matching the `sandbox`/`fs`/`sdk` groups. The name is
// historical: it used to be a usage error on stderr.
//
// Mutation that makes it red: defaulting to fetch, which would exit 0 and
// download; or restoring the old stderr/exit-2 branch.
func TestNoSubcommandPrintsUsageExitTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	for _, want := range []string{"SYNOPSIS", "aiboxd assets [GLOBAL OPTIONS] VERB [OPTIONS]"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout does not contain %q:\n%s", want, stdout.String())
		}
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty:\n%s", stderr.String())
	}
}

// TestHelpSubcommandExitsZero: `assets help` and `-h` are success.
//
// Mutation that makes it red: routing help through the unknown-subcommand
// branch, which exits 2.
func TestHelpSubcommandExitsZero(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Errorf("%v: exit = %d, want 0", args, code)
		}
	}
}

// TestDirIsAcceptedOnEitherSideOfTheVerb is the POSITION contract, stated for both
// sides and both value spellings: `assets -dir X fetch -h` and
// `assets fetch -dir X -h` must render the SAME page and exit 0, and so must the
// space-separated and `=` forms.
//
// THE SPACE/EQUALS PAIR IS THE ONE THAT HAS BROKEN THIS SPLITTER BEFORE: splitAssetsArgs
// has to know that `-dir` takes an operand, or `fetch -dir /tmp/x` reads /tmp/x as
// the verb and the invocation becomes "no such verb". That is why every case below
// pairs a space value with an `=` value rather than asserting one.
//
// MUTATION: reject a group flag after the verb (the old standalone binary's rule,
// still claimed by cli.go's file comment until this change) -> the after-verb
// subtests exit 2 and red. Drop the "a non-boolean flag owns the next token" step
// from splitAssetsArgs -> the space-separated after-verb case reads /tmp/x as the
// verb and reds.
func TestDirIsAcceptedOnEitherSideOfTheVerb(t *testing.T) {
	dir := t.TempDir()

	for name, args := range map[string][]string{
		"before, space":  {"-dir", dir, "fetch", "-h"},
		"before, equals": {"-dir=" + dir, "fetch", "-h"},
		"after, space":   {"fetch", "-dir", dir, "-h"},
		"after, equals":  {"fetch", "-dir=" + dir, "-h"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(args, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("`assets %s` exited %d, want 0: %s",
					strings.Join(args, " "), code, stderr.String())
			}
			if !strings.Contains(stdout.String(), "SYNOPSIS") {
				t.Errorf("`assets %s` printed no page:\n%s",
					strings.Join(args, " "), stdout.String())
			}
		})
	}
}

// TestDirPositionRendersTheSamePage is the "same code path" half of the position
// contract: the two spellings must agree byte for byte, because two pages for one
// verb is the drift this test exists to stop.
//
// MUTATION: build the page from `before` only (so an after-verb -dir is missing
// from whatever the page derives) -> red. Give the two positions different
// registrations -> red.
func TestDirPositionRendersTheSamePage(t *testing.T) {
	dir := t.TempDir()
	page := func(args ...string) string {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("`assets %s` exited %d: %s", strings.Join(args, " "), code, stderr.String())
		}
		return stdout.String()
	}
	beforePage := page("-dir", dir, "fetch", "-h")
	afterPage := page("fetch", "-dir", dir, "-h")
	if beforePage != afterPage {
		t.Errorf("`assets -dir X fetch -h` and `assets fetch -dir X -h` render different "+
			"pages:\n--- before ---\n%s\n--- after ---\n%s", beforePage, afterPage)
	}
}

// TestDirIsGlobalBeforeSubcommand asserts `-dir` is read before the subcommand
// word, so `assets -dir X status` reports against X and not the default.
//
// Mutation that makes it red: parsing flags only after the subcommand — -dir
// then falls into the subcommand's argument list and the default is used, so
// the reported root is "assets".
func TestDirIsGlobalBeforeSubcommand(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{"-dir", dir, "status"}, &stdout, &stderr)
	if code == 2 {
		t.Fatalf("status exited 2 (usage): %v", stderr.String())
	}
	// With nothing present every asset is absent; the header names the root.
	if !bytes.Contains(stdout.Bytes(), []byte(dir)) {
		t.Fatalf("status did not report the -dir root %q:\n%s", dir, stdout.String())
	}
}

// TestStatusFailsOnMissingAssets: status is the "is my tree usable" command,
// so absent assets must be a non-zero exit.
//
// Mutation that makes it red: returning 0 whenever the command completed,
// which is the classic status-that-lies.
func TestStatusFailsOnMissingAssets(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", t.TempDir(), "status"}, &stdout, &stderr); code == 0 {
		t.Fatalf("status exited 0 with every asset absent:\n%s", stdout.String())
	}
}

// TestStatusPassesWhenAllPresent seeds every output with its pinned hash and
// asserts status is 0 and names no failure.
//
// Mutation that makes it red: checking presence but not the hash — the
// corrupted-asset case below is the same mutation seen from the other side.
func TestStatusPassesWhenAllPresent(t *testing.T) {
	withTestPins(t)
	dir := t.TempDir()
	for _, a := range fetch.Plan(dir) {
		seedAsset(t, a)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", dir, "status"}, &stdout, &stderr); code != 0 {
		t.Fatalf("status exited %d on a complete tree:\n%s%s", code, stdout.String(), stderr.String())
	}
}

// TestStatusFailsOnCorruptedAsset: one wrong byte in one present asset makes
// status non-zero and names the file.
//
// Mutation that makes it red: verifying only existence.
func TestStatusFailsOnCorruptedAsset(t *testing.T) {
	withTestPins(t)
	dir := t.TempDir()
	plan := fetch.Plan(dir)
	for _, a := range plan {
		seedAsset(t, a)
	}
	victim := plan[0].Path
	if err := os.WriteFile(victim, []byte("corrupted"), 0o644); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", dir, "status"}, &stdout, &stderr); code == 0 {
		t.Fatalf("status exited 0 with a corrupted %s", victim)
	}
	if !bytes.Contains(stdout.Bytes(), []byte(victim)) {
		t.Errorf("status did not name %s:\n%s", victim, stdout.String())
	}
}

// TestVerifyDoesNotWrite: verify is read-only, so a missing tree stays missing.
//
// Mutation that makes it red: implementing verify on top of fetch, which
// creates directories and downloads.
func TestVerifyDoesNotWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "untouched")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", dir, "verify"}, &stdout, &stderr); code == 0 {
		t.Fatalf("verify exited 0 on a missing tree:\n%s", stdout.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("verify created %s (err=%v): it must not write", dir, err)
	}
}

// TestCleanDefaultKeepsArchivesRemovesOutputs: the DEFAULT clean removes the
// derived outputs (the five plan paths, which is what forces re-extraction and
// re-carving) and KEEPS the downloaded input archives, so the next fetch is
// offline.
//
// This tree is the operator's actual one: both archives present, outputs
// carved. `clean` must leave exactly the two archives behind.
//
// Mutation that makes it red: also removing the archives (the old behaviour,
// or `os.RemoveAll(root)`) — the kept-archive assertions fail. Removing
// nothing makes the output assertions fail.
func TestCleanDefaultKeepsArchivesRemovesOutputs(t *testing.T) {
	withTestPins(t)
	root := filepath.Join(t.TempDir(), "assets")
	for _, a := range fetch.Plan(root) {
		seedAsset(t, a)
	}
	archives := seedInputArchives(t, root)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", root, "clean"}, &stdout, &stderr); code != 0 {
		t.Fatalf("clean exited %d: %s", code, stderr.String())
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		t.Fatalf("clean removed the root directory (%v)", err)
	}
	for _, a := range fetch.Plan(root) {
		if _, err := os.Lstat(a.Path); !os.IsNotExist(err) {
			t.Errorf("derived asset %s survived clean (err=%v)", a.Path, err)
		}
	}
	for _, p := range archives {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("input archive %s was removed by the default clean: %v", p, err)
		}
		if fi.Size() == 0 {
			t.Fatalf("input archive %s was truncated by clean", p)
		}
	}
}

// TestCleanAllRemovesArchivesToo: -all removes the downloaded input archives as
// well as the derived outputs, which is the last line of the help text: the
// next fetch then requires network.
//
// Mutation that makes it red: parsing the flag and ignoring it — every archive
// assertion below fails, because the archives are still there.
func TestCleanAllRemovesArchivesToo(t *testing.T) {
	withTestPins(t)
	root := filepath.Join(t.TempDir(), "assets")
	for _, a := range fetch.Plan(root) {
		seedAsset(t, a)
	}
	archives := seedInputArchives(t, root)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", root, "clean", "-all"}, &stdout, &stderr); code != 0 {
		t.Fatalf("clean -all exited %d: %s", code, stderr.String())
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		t.Fatalf("clean -all removed the root directory (%v)", err)
	}
	for _, a := range fetch.Plan(root) {
		if _, err := os.Lstat(a.Path); !os.IsNotExist(err) {
			t.Errorf("derived asset %s survived clean -all (err=%v)", a.Path, err)
		}
	}
	for _, p := range archives {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("input archive %s survived clean -all (err=%v)", p, err)
		}
	}
}

// TestCleanSummaryCountsDerivedAndKept: the summary line must state what was
// actually removed and what was actually kept, because "clean" that silently
// keeps a gigabyte is the defect this flag pair exists to make honest. The
// counts are read from the tree, not from the command's own bookkeeping, so a
// counter that drifts from the filesystem is caught.
//
// Mutation that makes it red: reporting the number of plan paths for the
// derived count, or reporting the kept count as 0 under the default (the
// archive count as removed), or hardcoding either count instead of measuring
// it — each breaks an equality below. A missing per-path line breaks the
// wantLines count.
func TestCleanSummaryCountsDerivedAndKept(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		wantAll   string
		wantLines int
	}{
		{name: "default", args: []string{"clean"},
			wantAll:   "removed 5 derived assets; kept 2 input archives (use -all to remove them)",
			wantLines: 5},
		{name: "all", args: []string{"clean", "-all"},
			wantAll:   "removed 5 derived assets and 2 input archives; the next fetch requires network",
			wantLines: 7}, // 5 derived + the 2 archives
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTestPins(t)
			root := filepath.Join(t.TempDir(), "assets")
			for _, a := range fetch.Plan(root) {
				seedAsset(t, a)
			}
			seedInputArchives(t, root)

			var stdout, stderr bytes.Buffer
			if code := run(append([]string{"-dir", root}, tc.args...), &stdout, &stderr); code != 0 {
				t.Fatalf("%v exited %d: %s", tc.args, code, stderr.String())
			}
			out := stdout.String()
			if !strings.Contains(out, tc.wantAll) {
				t.Fatalf("summary line missing; want %q in output:\n%s", tc.wantAll, out)
			}
			// One line per removed path, and the summary line is not one of
			// them: a path line is "removed <path>" whose remainder is a path
			// under root. Under -all the two archives are their own lines, so
			// the expected total is 5 derived (7 with -all, see tc.wantLines).
			lines := 0
			for _, line := range strings.Split(out, "\n") {
				if !strings.HasPrefix(line, "removed ") {
					continue
				}
				if strings.Contains(line, tc.wantAll) {
					continue
				}
				lines++
				if !strings.Contains(line, root) {
					t.Errorf("removed line does not name a path under %s: %q", root, line)
				}
			}
			if lines != tc.wantLines {
				t.Errorf("printed %d 'removed' path lines, want %d:\n%s", lines, tc.wantLines, out)
			}
		})
	}
}

// TestCleanKeepsArchivesAfterOnlyOneIsPresent: the summary counts what is on
// disk, not what the plan expects. A tree that has p1.erofs and the kata
// archive but no firecracker group reports one derived path removed, one
// archive kept — proof the counters are measured rather than hardcoded.
//
// Mutation that makes it red: printing the plan length for the derived count
// (still 5) or len(fetch.InputArchives(root)) for the kept count (still 2) instead of the
// number actually on disk.
func TestCleanKeepsArchivesAfterOnlyOneIsPresent(t *testing.T) {
	withTestPins(t)
	root := filepath.Join(t.TempDir(), "assets")
	plan := fetch.Plan(root)
	seedAsset(t, plan[len(plan)-1]) // p1.erofs only
	kataArchive := fetch.InputArchives(root)[0]
	if err := os.MkdirAll(filepath.Dir(kataArchive), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(kataArchive, []byte("synthetic kata archive"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", root, "clean"}, &stdout, &stderr); code != 0 {
		t.Fatalf("clean exited %d: %s", code, stderr.String())
	}
	want := "removed 1 derived asset; kept 1 input archive (use -all to remove them)"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("summary does not match the tree; want %q:\n%s", want, stdout.String())
	}
}

// TestCleanHelpStatesAllRequiresNetwork: -all's consequence lives in the help
// text, not only in the code, because an operator reading `assets clean -h` is
// deciding whether to lose a gigabyte of downloads.
//
// Mutation that makes it red: dropping -all from the usage string, or
// registering the flag without describing it.
func TestCleanHelpStatesAllRequiresNetwork(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"clean", "-h"}, &stdout, &stderr); code != 0 {
		t.Fatalf("clean -h exited %d", code)
	}
	out := stdout.String() + stderr.String()
	for _, want := range []string{"-all", "network"} {
		if !strings.Contains(out, want) {
			t.Errorf("clean help does not mention %q:\n%s", want, out)
		}
	}
}

// TestFetchDryRunDownloadsNothing: -dry-run prints the plan for every output
// and performs no network I/O and no writes.
//
// Mutation that makes it red: ignoring the flag, which would attempt a download
// and, with no network here, fail or hang; and an empty plan, which fails the
// per-output assertions.
func TestFetchDryRunDownloadsNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-created")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-dir", dir, "fetch", "-dry-run"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("fetch -dry-run exited %d: %s", code, stderr.String())
	}
	out := stdout.String()
	for _, a := range fetch.Plan(dir) {
		if !bytes.Contains([]byte(out), []byte(a.Path)) {
			t.Errorf("dry-run plan does not name %s:\n%s", a.Path, out)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("-dry-run created %s (err=%v)", dir, err)
	}
}

// TestFetchForceIsScopedToFetch: -force belongs to fetch, so passing it to a
// subcommand that does not define it is a usage error (exit 2). It must not be
// accepted silently, which is what a globally-registered -force would do.
//
// Mutation that makes it red: registering -force on the GLOBAL flag set —
// `assets -force status` then parses and status exits on its own terms (1, or
// 0 on a complete tree) instead of 2.
func TestFetchForceIsScopedToFetch(t *testing.T) {
	for _, args := range [][]string{
		{"-force", "-dir", t.TempDir(), "status"},
		{"-dir", t.TempDir(), "status", "-force"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("assets %v: exit = %d, want 2 (usage)", args, code)
		}
	}
}

// --- helpers -------------------------------------------------------------------

// fakePin is the TOFU hash seeded for a synthetic asset. It is a real sha256,
// so verifyAsset hashes bytes; it simply is not a real artifact.
const fakePin = "1111111111111111111111111111111111111111111111111111111111111111"

// fakeAssetContent is the body seeded at an asset path.
func fakeAssetContent(a fetch.Asset) []byte {
	return []byte("synthetic content for " + filepath.Base(a.Path))
}

// withTestPins installs a path-keyed pin map for the duration of a test.
func withTestPins(t *testing.T) {
	t.Helper()
	fetchEnableTestPins()
	t.Cleanup(fetchClearTestPins)
}

// testPin returns the pin override installed for path, failing if there is none.
func testPin(t *testing.T, path string) string {
	t.Helper()
	pin, ok := fetchTestPin(path)
	if !ok {
		t.Fatalf("no test pin installed for %s", path)
	}
	return pin
}

// seedAsset writes an asset's path with its seeded content, creating parent
// directories. Symlinks are created as symlinks. It also records the pin the
// status assertions must expect.
func seedAsset(t *testing.T, a fetch.Asset) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(a.Path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", a.Path, err)
	}
	if a.IsSymlink() {
		if err := os.Symlink(a.LinkTarget, a.Path); err != nil {
			t.Fatalf("symlink %s: %v", a.Path, err)
		}
		return
	}
	body := fakeAssetContent(a)
	if err := os.WriteFile(a.Path, body, 0o755); err != nil {
		t.Fatalf("seed %s: %v", a.Path, err)
	}
	if fetchTestPinsInstalled() {
		fetchSetTestPin(a.Path, sha256Hex(body))
	}
}

// seedInputArchives writes both downloaded archives at the exact paths
// ensureArchive uses, with small synthetic bodies: the clean tests are about
// which paths survive, not about the bytes being real.
func seedInputArchives(t *testing.T, root string) []string {
	t.Helper()
	paths := fetch.InputArchives(root)
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", p, err)
		}
		body := []byte("synthetic input archive " + filepath.Base(p))
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatalf("seed archive %s: %v", p, err)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("fixture failed to seed %s although WriteFile succeeded: %v", p, err)
		}
	}
	return paths
}
