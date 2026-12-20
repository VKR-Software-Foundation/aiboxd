package assetscmd

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// MBR layout. These are the offsets the format specifies, not observations of
// one image: bytes 446..510 hold four 16-byte entries, and the signature lives
// at 510-511. Everything below is derived from these, never hardcoded per
// image, so a differently-laid-out disk is parsed rather than assumed.
const (
	mbrSectorSize   = 512
	mbrEntryBase    = 446
	mbrEntrySize    = 16
	mbrEntryCount   = 4
	mbrSignatureOff = 510
	mbrTypeOff      = 4
	mbrFirstLBAOff  = 8
	mbrSectorsOff   = 12

	// mbrTypeProtective is the sole entry a GPT disk carries in its MBR: type
	// 0xEE, status 0, spanning the disk from LBA 1. It is a COMPATIBILITY
	// marker, never a filesystem; treating it as a data partition is how a
	// GPT disk gets "carved" into a copy of the protective stub.
	mbrTypeProtective = 0xEE
	// partitionTypeLinux is 0x83, "Linux". It is the type kata's image uses
	// for the erofs partition, and the one this tool selects.
	partitionTypeLinux = 0x83
)

// GPT layout: the header occupies LBA 1 and its partition entry array lives
// wherever EntryLBA points (34 by convention). Offsets are from the UEFI spec.
const (
	gptSignature     = "EFI PART"
	gptEntryLBALow   = 72
	gptEntryLBALen   = 8
	gptNumEntriesOff = 80
	gptEntrySizeOff  = 84
	gptEntryFirstLBA = 32
	gptEntryLastLBA  = 40
	gptEntryTypeGUID = 16
	gptMaxEntrySize  = 4096 // sanity bound on EntrySize from a foreign header
	gptMaxEntryCount = 1 << 16

	// erofsMagicOffset is where the erofs on-disk format puts its superblock:
	// the first 1024 bytes are the boot area.
	erofsMagicOffset        = 1024
	erofsMagic       uint32 = 0xE0F5E1E2
)

// partitionTable.Kind values, as an operator would say them.
const (
	partitionMBR = "MBR"
	partitionGPT = "GPT"
)

// partition is one entry of a partition table, in absolute byte terms so a
// caller never has to remember the sector size.
type partition struct {
	// Index is the slot in the table (0-based), for error messages.
	Index int
	// Type is the MBR type byte. For a GPT entry it is partitionTypeLinux
	// when the type GUID is the Linux filesystem GUID, and 0 otherwise: the
	// GPT has no type byte, and inventing one would let the "first Linux
	// partition" rule silently match a partition that is not Linux.
	Type byte
	// Status is the MBR boot byte (0x80 = active). GPT entries carry 0.
	Status byte
	// FirstLBA and Sectors are the table's own units.
	FirstLBA uint64
	Sectors  uint64
	// Offset and Length are the same window in bytes: FirstLBA*512 and
	// Sectors*512.
	Offset int64
	Length int64
	// Kind is partitionKindMBR or partitionKindGPT.
	Kind string
}

// partitionTable is the parsed result plus which scheme produced it.
type partitionTable struct {
	Kind       string
	Partitions []partition
}

// parseMBR reads the four entries of a legacy MBR sector.
//
// It refuses a missing 0x55 0xAA signature and drops empty slots: a zeroed
// entry is not a 0-byte partition, and reporting it as one would let the
// "first Linux partition" pick land on slot 2 of every real MBR.
//
// The protective entry (type 0xEE) is returned as ordinary data here; deciding
// that it MEANS "look at the GPT" is parsePartitionTable's job, so this
// function stays a faithful table reader.
func parseMBR(sector []byte) ([]partition, error) {
	if len(sector) < mbrSectorSize {
		return nil, fmt.Errorf("MBR sector is %d bytes, need %d", len(sector), mbrSectorSize)
	}
	if sector[mbrSignatureOff] != 0x55 || sector[mbrSignatureOff+1] != 0xAA {
		return nil, fmt.Errorf("not an MBR: signature at %d is %02x%02x, want 55aa",
			mbrSignatureOff, sector[mbrSignatureOff], sector[mbrSignatureOff+1])
	}

	parts := make([]partition, 0, mbrEntryCount)
	for k := 0; k < mbrEntryCount; k++ {
		e := sector[mbrEntryBase+mbrEntrySize*k : mbrEntryBase+mbrEntrySize*(k+1)]
		ptype := e[mbrTypeOff]
		lba := uint64(binary.LittleEndian.Uint32(e[mbrFirstLBAOff : mbrFirstLBAOff+4]))
		sectors := uint64(binary.LittleEndian.Uint32(e[mbrSectorsOff : mbrSectorsOff+4]))
		if ptype == 0 && lba == 0 && sectors == 0 {
			continue
		}
		parts = append(parts, partition{
			Index:    k,
			Type:     ptype,
			Status:   e[0],
			FirstLBA: lba,
			Sectors:  sectors,
			Offset:   int64(lba) * mbrSectorSize,
			Length:   int64(sectors) * mbrSectorSize,
			Kind:     partitionMBR,
		})
	}
	return parts, nil
}

// protectiveMBRIsGPT reports whether the MBR is the protective stub a GPT disk
// carries. The whole-disk entry of type 0xEE is the marker; LBA 1 must then
// carry the GPT header, which parsePartitionTable verifies separately.
func protectiveMBRIsGPT(sector []byte) bool {
	for k := 0; k < mbrEntryCount; k++ {
		off := mbrEntryBase + mbrEntrySize*k
		if int(off+mbrTypeOff) < len(sector) && sector[off+mbrTypeOff] == mbrTypeProtective {
			return true
		}
	}
	return false
}

// linuxFilesystemGUID is the GPT type GUID for a Linux filesystem, in on-disk
// byte order (the first three fields are little-endian).
var linuxFilesystemGUID = [16]byte{
	0xaf, 0x3d, 0xc6, 0x0f,
	0x83, 0x84,
	0x72, 0x47,
	0x8e, 0x79, 0x3d, 0x69, 0xd8, 0x47, 0x7d, 0xe4,
}

// parseGPTHeader reads the GPT header and its entry array into partitions.
//
// A zero type GUID is an unused slot and is dropped. A non-Linux type GUID
// yields Type 0, so the caller's "first Linux partition" rule cannot mistake a
// Microsoft or BIOS-boot partition for one.
func parseGPTHeader(hdr, entries []byte) ([]partition, error) {
	if len(hdr) < 92 {
		return nil, fmt.Errorf("GPT header is %d bytes, need at least 92", len(hdr))
	}
	if string(hdr[0:8]) != gptSignature {
		return nil, fmt.Errorf("not a GPT header: signature is %q, want %q", string(hdr[0:8]), gptSignature)
	}

	entrySize := binary.LittleEndian.Uint32(hdr[gptEntrySizeOff : gptEntrySizeOff+4])
	numEntries := binary.LittleEndian.Uint32(hdr[gptNumEntriesOff : gptNumEntriesOff+4])
	if entrySize < gptEntryTypeGUID+gptEntryFirstLBA+gptEntryLastLBA || entrySize > gptMaxEntrySize {
		return nil, fmt.Errorf("GPT entry size %d is out of bounds", entrySize)
	}
	if numEntries > gptMaxEntryCount {
		return nil, fmt.Errorf("GPT declares %d entries, more than %d", numEntries, gptMaxEntryCount)
	}
	need := int(entrySize) * int(numEntries)
	if len(entries) < need {
		return nil, fmt.Errorf("GPT entry array is %d bytes, header needs %d", len(entries), need)
	}

	parts := make([]partition, 0, numEntries)
	for k := 0; k < int(numEntries); k++ {
		e := entries[k*int(entrySize) : (k+1)*int(entrySize)]
		var guid [16]byte
		copy(guid[:], e[0:gptEntryTypeGUID])
		if guid == ([16]byte{}) {
			continue
		}
		first := binary.LittleEndian.Uint64(e[gptEntryFirstLBA : gptEntryFirstLBA+8])
		last := binary.LittleEndian.Uint64(e[gptEntryLastLBA : gptEntryLastLBA+8])
		if last < first {
			return nil, fmt.Errorf("GPT entry %d: last LBA %d precedes first %d", k, last, first)
		}
		var ptype byte
		if guid == linuxFilesystemGUID {
			ptype = partitionTypeLinux
		}
		parts = append(parts, partition{
			Index:    k,
			Type:     ptype,
			FirstLBA: first,
			Sectors:  last - first + 1,
			Offset:   int64(first) * mbrSectorSize,
			Length:   int64(last-first+1) * mbrSectorSize,
			Kind:     partitionGPT,
		})
	}
	return parts, nil
}

// parsePartitionTable picks the scheme and returns the real table.
//
// A protective MBR means GPT: the 0xEE entry is compatibility scaffolding and
// is discarded, and the GPT header must parse. Otherwise the MBR's own entries
// are the table. A disk is never BOTH, so there is no merge.
func parsePartitionTable(mbr, gptHdr, gptEntries []byte) (partitionTable, error) {
	mbrParts, err := parseMBR(mbr)
	if err != nil {
		return partitionTable{}, err
	}
	if !protectiveMBRIsGPT(mbr) {
		return partitionTable{Kind: partitionMBR, Partitions: mbrParts}, nil
	}
	gptParts, err := parseGPTHeader(gptHdr, gptEntries)
	if err != nil {
		return partitionTable{}, fmt.Errorf("protective MBR present but the GPT is unreadable: %w", err)
	}
	return partitionTable{Kind: partitionGPT, Partitions: gptParts}, nil
}

// readPartitionTable reads the MBR, and for a GPT disk the header and entry
// array, from r. It reads only the sectors the format defines, so it works on
// a SectionReader over a member of a compressed archive.
func readPartitionTable(r io.ReaderAt, size int64) (partitionTable, error) {
	if size < 2*mbrSectorSize {
		return partitionTable{}, fmt.Errorf("disk image is %d bytes, too small for an MBR", size)
	}
	mbr := make([]byte, mbrSectorSize)
	if _, err := r.ReadAt(mbr, 0); err != nil {
		return partitionTable{}, fmt.Errorf("read MBR: %w", err)
	}
	if !protectiveMBRIsGPT(mbr) {
		return parsePartitionTable(mbr, nil, nil)
	}

	gptHdr := make([]byte, mbrSectorSize)
	if _, err := r.ReadAt(gptHdr, mbrSectorSize); err != nil {
		return partitionTable{}, fmt.Errorf("read GPT header at LBA 1: %w", err)
	}
	entryLBA := binary.LittleEndian.Uint64(gptHdr[gptEntryLBALow : gptEntryLBALow+gptEntryLBALen])
	numEntries := binary.LittleEndian.Uint32(gptHdr[gptNumEntriesOff : gptNumEntriesOff+4])
	entrySize := binary.LittleEndian.Uint32(gptHdr[gptEntrySizeOff : gptEntrySizeOff+4])
	if entrySize == 0 || entrySize > gptMaxEntrySize || numEntries > gptMaxEntryCount {
		return partitionTable{}, fmt.Errorf("GPT header at LBA 1 is invalid: entry size %d, %d entries", entrySize, numEntries)
	}
	entries := make([]byte, int(entrySize)*int(numEntries))
	if _, err := r.ReadAt(entries, int64(entryLBA)*mbrSectorSize); err != nil {
		return partitionTable{}, fmt.Errorf("read GPT entry array at LBA %d: %w", entryLBA, err)
	}
	return parsePartitionTable(mbr, gptHdr, entries)
}

// firstLinuxPartition returns the first entry of type 0x83 and refuses when
// there is none, naming the types it did find. It never falls back to "the
// first partition" or "the whole disk": docs/FEASIBILITY.md:1024 records that
// the whole partitioned image is not a bootable erofs, so a silent fallback
// produces a tree that looks provisioned and cannot boot.
func firstLinuxPartition(t partitionTable) (partition, error) {
	found := make([]string, 0, len(t.Partitions))
	for _, p := range t.Partitions {
		found = append(found, fmt.Sprintf("slot %d type %#02x %d bytes", p.Index, p.Type, p.Length))
		if p.Type == partitionTypeLinux {
			return p, nil
		}
	}
	if len(found) == 0 {
		return partition{}, fmt.Errorf("%s partition table in the image has no partitions", t.Kind)
	}
	return partition{}, fmt.Errorf("%s partition table has no Linux (0x83) partition; found: %v",
		t.Kind, found)
}

// checkErofsMagic verifies the erofs superblock magic (0xE0F5E1E2, little
// endian) at offset 1024 of r.
//
// 1024 is where the erofs on-disk format puts the superblock: the first 1024
// bytes are the boot area. Reading it from the CARVED file — not from the
// partition table and not from the disk image — is the check that
// docs/FEASIBILITY.md:1024 records as missing: an image attached whole reports
// a window whose first 1024 bytes are a boot area, so the kernel's own magic
// lookup fails with "cannot find valid erofs superblock". The failure here
// quotes the bytes it saw, because "not erofs" alone does not say whether the
// carve was off by a sector or the input was never erofs.
func checkErofsMagic(r io.ReaderAt) error {
	var b [4]byte
	if _, err := r.ReadAt(b[:], erofsMagicOffset); err != nil {
		return fmt.Errorf("read erofs magic at offset %d: %w (want %#08x)", erofsMagicOffset, err, erofsMagic)
	}
	got := binary.LittleEndian.Uint32(b[:])
	if got != erofsMagic {
		return fmt.Errorf("no erofs superblock: magic at offset %d is %02x%02x%02x%02x (0x%08x), want 0x%08x",
			erofsMagicOffset, b[0], b[1], b[2], b[3], got, erofsMagic)
	}
	return nil
}

// carvePartition1 carves the first Linux partition of the disk image at
// imgPath into outPath, verifies the result is erofs, and installs it with an
// atomic rename.
//
// The copy is a streaming io.CopyN over a SectionReader: the image is ~100 MiB
// and the partition ~93 MiB, so neither is ever held in memory. The temp file
// lives in the destination directory so the rename is same-filesystem and
// atomic.
//
// A refusal leaves outPath untouched. The whole-image fallback is deliberately
// absent — see firstLinuxPartition.
func carvePartition1(imgPath, outPath string) error {
	img, err := os.Open(imgPath)
	if err != nil {
		return fmt.Errorf("open disk image: %w", err)
	}
	defer img.Close()
	fi, err := img.Stat()
	if err != nil {
		return fmt.Errorf("stat disk image: %w", err)
	}

	table, err := readPartitionTable(img, fi.Size())
	if err != nil {
		return fmt.Errorf("parse partition table of %s: %w", imgPath, err)
	}
	part, err := firstLinuxPartition(table)
	if err != nil {
		return err
	}
	if part.Offset+part.Length > fi.Size() {
		return fmt.Errorf("%s partition %d spans bytes %d..%d but the image is %d bytes",
			table.Kind, part.Index, part.Offset, part.Offset+part.Length, fi.Size())
	}

	tmp, err := os.CreateTemp(filepath.Dir(outPath), ".p1.erofs.*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", outPath, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	sr := io.NewSectionReader(img, part.Offset, part.Length)
	n, err := io.CopyN(tmp, sr, part.Length)
	if err != nil {
		return fmt.Errorf("carve partition %d: %w", part.Index, err)
	}
	if n != part.Length {
		return fmt.Errorf("carve partition %d: copied %d of %d bytes", part.Index, n, part.Length)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}

	if err := verifyErofsFile(tmpName, table, part); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return fmt.Errorf("install %s: %w", outPath, err)
	}
	committed = true
	return nil
}

// verifyErofsFile reads the carved file back and checks its superblock magic.
// The error names the partition it came from, because that is the fact that
// distinguishes "wrong partition" from "wrong input".
func verifyErofsFile(path string, table partitionTable, part partition) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("reopen carved partition: %w", err)
	}
	defer f.Close()
	if err := checkErofsMagic(f); err != nil {
		return fmt.Errorf("partition 1 (%s, offset %d, %d bytes) is not an erofs filesystem: %w",
			table.Kind, part.Offset, part.Length, err)
	}
	return nil
}
