package partition

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ErofsMagicOffset is where the erofs on-disk format puts its superblock: the
// first 1024 bytes are the boot area.
const (
	ErofsMagicOffset        = 1024
	erofsMagic       uint32 = 0xE0F5E1E2
)

// CheckErofsMagic verifies the erofs superblock magic (0xE0F5E1E2, little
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
func CheckErofsMagic(r io.ReaderAt) error {
	var b [4]byte
	if _, err := r.ReadAt(b[:], ErofsMagicOffset); err != nil {
		return fmt.Errorf("read erofs magic at offset %d: %w (want %#08x)", ErofsMagicOffset, err, erofsMagic)
	}
	got := binary.LittleEndian.Uint32(b[:])
	if got != erofsMagic {
		return fmt.Errorf("no erofs superblock: magic at offset %d is %02x%02x%02x%02x (0x%08x), want 0x%08x",
			ErofsMagicOffset, b[0], b[1], b[2], b[3], got, erofsMagic)
	}
	return nil
}

// CarvePartition1 carves the first Linux partition of the disk image at
// imgPath into outPath, verifies the result is erofs, and installs it with an
// atomic rename.
//
// The copy is a streaming io.CopyN over a SectionReader: the image is ~100 MiB
// and the partition ~93 MiB, so neither is ever held in memory. The temp file
// lives in the destination directory so the rename is same-filesystem and
// atomic.
//
// A refusal leaves outPath untouched. The whole-image fallback is deliberately
// absent — see FirstLinuxPartition.
func CarvePartition1(imgPath, outPath string) error {
	img, err := os.Open(imgPath)
	if err != nil {
		return fmt.Errorf("open disk image: %w", err)
	}
	defer img.Close()
	fi, err := img.Stat()
	if err != nil {
		return fmt.Errorf("stat disk image: %w", err)
	}

	table, err := ReadPartitionTable(img, fi.Size())
	if err != nil {
		return fmt.Errorf("parse partition table of %s: %w", imgPath, err)
	}
	part, err := FirstLinuxPartition(table)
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
func verifyErofsFile(path string, table PartitionTable, part Partition) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("reopen carved partition: %w", err)
	}
	defer f.Close()
	if err := CheckErofsMagic(f); err != nil {
		return fmt.Errorf("partition 1 (%s, offset %d, %d bytes) is not an erofs filesystem: %w",
			table.Kind, part.Offset, part.Length, err)
	}
	return nil
}
