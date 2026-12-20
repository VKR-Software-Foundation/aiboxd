package partition

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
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
)

// PartitionTable.Kind values, as an operator would say them.
const (
	PartitionMBR = "MBR"
	PartitionGPT = "GPT"
)

// Partition is one entry of a partition table, in absolute byte terms so a
// caller never has to remember the sector size.
type Partition struct {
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
	// Kind is PartitionMBR or PartitionGPT.
	Kind string
}

// PartitionTable is the parsed result plus which scheme produced it.
type PartitionTable struct {
	Kind       string
	Partitions []Partition
}

// ParseMBR reads the four entries of a legacy MBR sector.
//
// It refuses a missing 0x55 0xAA signature and drops empty slots: a zeroed
// entry is not a 0-byte partition, and reporting it as one would let the
// "first Linux partition" pick land on slot 2 of every real MBR.
//
// The protective entry (type 0xEE) is returned as ordinary data here; deciding
// that it MEANS "look at the GPT" is ParsePartitionTable's job, so this
// function stays a faithful table reader.
func ParseMBR(sector []byte) ([]Partition, error) {
	if len(sector) < mbrSectorSize {
		return nil, fmt.Errorf("MBR sector is %d bytes, need %d", len(sector), mbrSectorSize)
	}
	if sector[mbrSignatureOff] != 0x55 || sector[mbrSignatureOff+1] != 0xAA {
		return nil, fmt.Errorf("not an MBR: signature at %d is %02x%02x, want 55aa",
			mbrSignatureOff, sector[mbrSignatureOff], sector[mbrSignatureOff+1])
	}

	parts := make([]Partition, 0, mbrEntryCount)
	for k := 0; k < mbrEntryCount; k++ {
		e := sector[mbrEntryBase+mbrEntrySize*k : mbrEntryBase+mbrEntrySize*(k+1)]
		ptype := e[mbrTypeOff]
		lba := uint64(binary.LittleEndian.Uint32(e[mbrFirstLBAOff : mbrFirstLBAOff+4]))
		sectors := uint64(binary.LittleEndian.Uint32(e[mbrSectorsOff : mbrSectorsOff+4]))
		if ptype == 0 && lba == 0 && sectors == 0 {
			continue
		}
		parts = append(parts, Partition{
			Index:    k,
			Type:     ptype,
			Status:   e[0],
			FirstLBA: lba,
			Sectors:  sectors,
			Offset:   int64(lba) * mbrSectorSize,
			Length:   int64(sectors) * mbrSectorSize,
			Kind:     PartitionMBR,
		})
	}
	return parts, nil
}

// ProtectiveMBRIsGPT reports whether the MBR is the protective stub a GPT disk
// carries. The whole-disk entry of type 0xEE is the marker; LBA 1 must then
// carry the GPT header, which ParsePartitionTable verifies separately.
func ProtectiveMBRIsGPT(sector []byte) bool {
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

// ParseGPTHeader reads the GPT header and its entry array into partitions.
//
// A zero type GUID is an unused slot and is dropped. A non-Linux type GUID
// yields Type 0, so the caller's "first Linux partition" rule cannot mistake a
// Microsoft or BIOS-boot partition for one.
func ParseGPTHeader(hdr, entries []byte) ([]Partition, error) {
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

	parts := make([]Partition, 0, numEntries)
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
		parts = append(parts, Partition{
			Index:    k,
			Type:     ptype,
			FirstLBA: first,
			Sectors:  last - first + 1,
			Offset:   int64(first) * mbrSectorSize,
			Length:   int64(last-first+1) * mbrSectorSize,
			Kind:     PartitionGPT,
		})
	}
	return parts, nil
}

// ParsePartitionTable picks the scheme and returns the real table.
//
// A protective MBR means GPT: the 0xEE entry is compatibility scaffolding and
// is discarded, and the GPT header must parse. Otherwise the MBR's own entries
// are the table. A disk is never BOTH, so there is no merge.
func ParsePartitionTable(mbr, gptHdr, gptEntries []byte) (PartitionTable, error) {
	mbrParts, err := ParseMBR(mbr)
	if err != nil {
		return PartitionTable{}, err
	}
	if !ProtectiveMBRIsGPT(mbr) {
		return PartitionTable{Kind: PartitionMBR, Partitions: mbrParts}, nil
	}
	gptParts, err := ParseGPTHeader(gptHdr, gptEntries)
	if err != nil {
		return PartitionTable{}, fmt.Errorf("protective MBR present but the GPT is unreadable: %w", err)
	}
	return PartitionTable{Kind: PartitionGPT, Partitions: gptParts}, nil
}

// ReadPartitionTable reads the MBR, and for a GPT disk the header and entry
// array, from r. It reads only the sectors the format defines, so it works on
// a SectionReader over a member of a compressed archive.
func ReadPartitionTable(r io.ReaderAt, size int64) (PartitionTable, error) {
	if size < 2*mbrSectorSize {
		return PartitionTable{}, fmt.Errorf("disk image is %d bytes, too small for an MBR", size)
	}
	mbr := make([]byte, mbrSectorSize)
	if _, err := r.ReadAt(mbr, 0); err != nil {
		return PartitionTable{}, fmt.Errorf("read MBR: %w", err)
	}
	if !ProtectiveMBRIsGPT(mbr) {
		return ParsePartitionTable(mbr, nil, nil)
	}

	gptHdr := make([]byte, mbrSectorSize)
	if _, err := r.ReadAt(gptHdr, mbrSectorSize); err != nil {
		return PartitionTable{}, fmt.Errorf("read GPT header at LBA 1: %w", err)
	}
	entryLBA := binary.LittleEndian.Uint64(gptHdr[gptEntryLBALow : gptEntryLBALow+gptEntryLBALen])
	numEntries := binary.LittleEndian.Uint32(gptHdr[gptNumEntriesOff : gptNumEntriesOff+4])
	entrySize := binary.LittleEndian.Uint32(gptHdr[gptEntrySizeOff : gptEntrySizeOff+4])
	if entrySize == 0 || entrySize > gptMaxEntrySize || numEntries > gptMaxEntryCount {
		return PartitionTable{}, fmt.Errorf("GPT header at LBA 1 is invalid: entry size %d, %d entries", entrySize, numEntries)
	}
	entries := make([]byte, int(entrySize)*int(numEntries))
	if _, err := r.ReadAt(entries, int64(entryLBA)*mbrSectorSize); err != nil {
		return PartitionTable{}, fmt.Errorf("read GPT entry array at LBA %d: %w", entryLBA, err)
	}
	return ParsePartitionTable(mbr, gptHdr, entries)
}

// FirstLinuxPartition returns the first entry of type 0x83 and refuses when
// there is none, naming the types it did find. It never falls back to "the
// first partition" or "the whole disk": docs/FEASIBILITY.md:1024 records that
// the whole partitioned image is not a bootable erofs, so a silent fallback
// produces a tree that looks provisioned and cannot boot.
func FirstLinuxPartition(t PartitionTable) (Partition, error) {
	found := make([]string, 0, len(t.Partitions))
	for _, p := range t.Partitions {
		found = append(found, fmt.Sprintf("slot %d type %#02x %d bytes", p.Index, p.Type, p.Length))
		if p.Type == partitionTypeLinux {
			return p, nil
		}
	}
	if len(found) == 0 {
		return Partition{}, fmt.Errorf("%s partition table in the image has no partitions", t.Kind)
	}
	return Partition{}, fmt.Errorf("%s partition table has no Linux (0x83) partition; found: %v",
		t.Kind, found)
}

// ReadTableOf opens path and parses its partition table.
func ReadTableOf(path string, size int64) (PartitionTable, error) {
	f, err := os.Open(path)
	if err != nil {
		return PartitionTable{}, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	return ReadPartitionTable(f, size)
}
