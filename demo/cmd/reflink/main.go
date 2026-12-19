package main

import (
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	src := flag.String("src", "", "base artifact to clone")
	n := flag.Int("n", 20, "number of clones")
	work := flag.String("work", "", "directory for clones (default: alongside src)")
	flag.Parse()
	if *src == "" {
		fmt.Fprintln(os.Stderr, "reflink: -src is required")
		os.Exit(2)
	}
	if err := run(*src, *n, *work); err != nil {
		fmt.Fprintf(os.Stderr, "reflink: error: %v\n", err)
		os.Exit(1)
	}
}

const markerSize = 1 << 20

func run(src string, n int, work string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if work == "" {
		work = filepath.Join(filepath.Dir(src), "clones")
	}
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}

	var availBefore uint64
	if fs, err := statfs(work); err == nil {
		availBefore = fs
	}

	markers := make([][]byte, n)
	clones := make([]string, n)
	perClone := make([]int64, n)

	t0 := time.Now()
	for i := 0; i < n; i++ {
		dst := filepath.Join(work, fmt.Sprintf("clone-%03d.ext4", i))
		cs := time.Now()
		out, err := exec.Command("cp", "--reflink=always", src, dst).CombinedOutput()
		if err != nil {
			return fmt.Errorf("cp --reflink=always %s -> %s: %v: %s", src, dst, err, string(out))
		}
		perClone[i] = time.Since(cs).Milliseconds()
		clones[i] = dst
	}
	cloneMs := time.Since(t0).Milliseconds()

	// Give each clone a distinct 1 MiB marker so sharing bugs are visible.
	t1 := time.Now()
	for i := 0; i < n; i++ {
		m := make([]byte, markerSize)
		if _, err := rand.Read(m); err != nil {
			return err
		}
		markers[i] = m
		off := int64(markerSize * (1 + i))
		f, err := os.OpenFile(clones[i], os.O_RDWR, 0)
		if err != nil {
			return err
		}
		if off+markerSize > st.Size() {
			f.Close()
			return fmt.Errorf("marker offset %d+%d exceeds artifact size %d", off, markerSize, st.Size())
		}
		if _, err := f.WriteAt(m, off); err != nil {
			f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
		f.Close()
	}
	writeMs := time.Since(t1).Milliseconds()

	bad := 0
	for i := 0; i < n; i++ {
		back := make([]byte, markerSize)
		f, err := os.Open(clones[i])
		if err != nil {
			return err
		}
		off := int64(markerSize * (1 + i))
		if _, err := f.ReadAt(back, off); err != nil {
			f.Close()
			return err
		}
		f.Close()
		if hex.EncodeToString(back) != hex.EncodeToString(markers[i]) {
			bad++
			fmt.Printf("CONTAMINATION clone-%03d marker mismatch\n", i)
		}
	}

	var logical, reported int64
	base := st.Size()
	for _, c := range clones {
		var du int64
		if err := duAllocated(c, &du); err != nil {
			return err
		}
		reported += du
		cs, err := os.Stat(c)
		if err != nil {
			return err
		}
		logical += cs.Size()
	}
	var availAfter uint64
	if fs, err := statfs(work); err == nil {
		availAfter = fs
	}

	fmt.Printf("src: %s size=%d\n", src, st.Size())
	fmt.Printf("clones: %d in %s\n", n, work)
	fmt.Printf("reflink_total_ms=%d per_clone_ms=%v\n", cloneMs, perClone)
	fmt.Printf("marker_write_ms=%d bytes_each=%d\n", writeMs, markerSize)
	fmt.Printf("marker_verify: %d/%d distinct, %d contaminated\n", n-bad, n, bad)
	fmt.Printf("base_size=%d expected_new_bytes=%d\n", base, int64(n)*markerSize)
	fmt.Printf("logical_bytes_total=%d (n*base)\n", logical)
	fmt.Printf("st_blocks_sum=%d (btrfs reports compressed/shared allocation, not unique bytes)\n", reported)
	if availBefore >= availAfter {
		fmt.Printf("fs_avail_delta_bytes=%d\n", availBefore-availAfter)
	} else {
		fmt.Printf("fs_avail_delta_bytes=-%d (space reclaimed concurrently)\n", availAfter-availBefore)
	}
	if availBefore == availAfter {
		fmt.Println("fs_avail_note: statfs did not move; on this btrfs f_bavail is too coarse to attribute the markers' cost")
	}
	if bad > 0 {
		return fmt.Errorf("%d clone(s) showed cross-contamination", bad)
	}
	return nil
}

// statfs returns the bytes available to an unprivileged writer under p.
func statfs(p string) (uint64, error) {
	var s unix.Statfs_t
	if err := unix.Statfs(p, &s); err != nil {
		return 0, err
	}
	return uint64(s.Bavail) * uint64(s.Frsize), nil
}

// duAllocated reports real disk usage (st_blocks), not logical size.
func duAllocated(p string, out *int64) error {
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		return err
	}
	*out = st.Blocks * 512
	return nil
}
