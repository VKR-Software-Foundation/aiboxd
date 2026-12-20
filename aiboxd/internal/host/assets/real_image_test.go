package assetscmd

import (
	"fmt"
	"os"
	"testing"
)

// TestRealImageCarveProvesThePath is a manual, opt-in check against the real
// kata disk image extracted from the on-disk tarball. It is skipped unless
// KATA_REAL_IMG names that file: it is evidence for a human, not a CI gate, and
// a CI runner has no such image.
func TestRealImageCarveProvesThePath(t *testing.T) {
	img := os.Getenv("KATA_REAL_IMG")
	if img == "" {
		t.Skip("KATA_REAL_IMG not set")
	}
	size, err := fileSize(img)
	if err != nil {
		t.Fatal(err)
	}
	table, err := readTableOf(img, size)
	if err != nil {
		t.Fatal(err)
	}
	part, err := firstLinuxPartition(table)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("image=%s size=%d scheme=%s firstLinux: index=%d type=%#02x lba=%d sectors=%d bytes=%d",
		img, size, table.Kind, part.Index, part.Type, part.FirstLBA, part.Sectors, part.Length)

	out := t.TempDir() + "/p1.erofs"
	if err := carvePartition1(img, out); err != nil {
		t.Fatalf("carve: %v", err)
	}
	sum, err := fileSHA256(out)
	if err != nil {
		t.Fatal(err)
	}
	carvedSize, _ := fileSize(out)
	fmt.Printf("CARVE-RESULT scheme=%s index=%d type=%#02x lba=%d sectors=%d bytes=%d carved=%d sha256=%s\n",
		table.Kind, part.Index, part.Type, part.FirstLBA, part.Sectors, part.Length, carvedSize, sum)
}
