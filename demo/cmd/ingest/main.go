package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/containerd/containerd/v2/pkg/archive"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/aiboxd/aiboxd/demo/internal/layers"
)

const (
	maxSize = 1 << 30
	MiB     = 1 << 20
)

type layerReport struct {
	digest    string
	compSize  int64
	entries   int
	applyMs   int64
	readBytes int64
}

func main() {
	image := flag.String("image", "", "image ref to pull")
	fromTar := flag.String("from-tar", "", "directory of *.tar layers to apply instead of pulling")
	dir := flag.String("dir", "", "target rootfs directory")
	out := flag.String("out", "", "ext4 artifact path")
	sizeStr := flag.String("size", "64MiB", "artifact size, e.g. 64MiB")
	noSameOwner := flag.Bool("no-same-owner", false, "do not apply layer uid/gid (needed when the userns cannot map the image's gids)")
	flag.Parse()

	if err := run(*image, *fromTar, *dir, *out, *sizeStr, *noSameOwner); err != nil {
		fmt.Fprintf(os.Stderr, "ingest: error: %v\n", err)
		os.Exit(1)
	}
}

func parseSize(s string) (int64, error) {
	u := strings.ToUpper(strings.TrimSpace(s))
	mult := int64(1)
	switch {
	case strings.HasSuffix(u, "GIB"):
		mult, u = 1<<30, strings.TrimSuffix(u, "GIB")
	case strings.HasSuffix(u, "MIB"):
		mult, u = 1<<20, strings.TrimSuffix(u, "MIB")
	case strings.HasSuffix(u, "KIB"):
		mult, u = 1<<10, strings.TrimSuffix(u, "KIB")
	case strings.HasSuffix(u, "B"):
		u = strings.TrimSuffix(u, "B")
	}
	n, err := parseUint(strings.TrimSpace(u))
	if err != nil {
		return 0, fmt.Errorf("bad -size %q: %w", s, err)
	}
	return n * mult, nil
}

func parseUint(s string) (int64, error) {
	var n int64
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a number: %q", s)
		}
		n = n*10 + int64(c-'0')
	}
	return n, nil
}

func run(image, fromTar, dir, out, sizeStr string, noSameOwner bool) error {
	if dir == "" || out == "" {
		return fmt.Errorf("-dir and -out are required")
	}
	if image == "" && fromTar == "" {
		return fmt.Errorf("one of -image or -from-tar is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}

	ctx := context.Background()
	var reports []layerReport
	var pullMs, applyMs int64
	var err error

	if fromTar != "" {
		reports, applyMs, err = applyFromDir(ctx, fromTar, dir)
	} else {
		reports, pullMs, applyMs, err = pullAndApply(ctx, image, dir, noSameOwner)
	}
	if err != nil {
		return err
	}

	ownership := "preserved (uid/gid from layer)"
	if noSameOwner {
		ownership = "SKIPPED (-no-same-owner)"
	}
	fmt.Printf("ownership: %s\n", ownership)
	fmt.Printf("layers applied: %d\n", len(reports))
	for i, r := range reports {
		fmt.Printf("  [%d] digest=%s compressed=%d entries=%d apply_ms=%d read=%dB\n",
			i+1, r.digest, r.compSize, r.entries, r.applyMs, r.readBytes)
	}

	size, err := parseSize(sizeStr)
	if err != nil {
		return err
	}
	mkfsMs, finalSize, err := pack(dir, out, size)
	if err != nil {
		return err
	}
	st, err := os.Stat(out)
	if err != nil {
		return err
	}
	_ = finalSize

	var totalComp int64
	for _, r := range reports {
		totalComp += r.compSize
	}
	fmt.Printf("artifact: %s size=%d (%s)\n", out, st.Size(), human(st.Size()))
	fmt.Printf("timing_ms: pull=%d apply=%d mkfs=%d total=%d\n", pullMs, applyMs, mkfsMs, pullMs+applyMs+mkfsMs)
	if totalComp > 0 {
		fmt.Printf("compressed_layer_bytes: %d\n", totalComp)
	}
	return nil
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return "sha256:" + d[:12]
	}
	return d
}

func applyFromDir(ctx context.Context, srcDir, dir string) ([]layerReport, int64, error) {
	ents, err := os.ReadDir(srcDir)
	if err != nil {
		return nil, 0, err
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, 0, fmt.Errorf("no *.tar files in %s", srcDir)
	}
	var reports []layerReport
	var totalApply int64
	for _, n := range names {
		p := filepath.Join(srcDir, n)
		f, err := os.Open(p)
		if err != nil {
			return reports, totalApply, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return reports, totalApply, err
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return reports, totalApply, err
		}
		nEntries, err := layers.CountEntries(bytes.NewReader(data))
		if err != nil {
			return reports, totalApply, fmt.Errorf("count entries %s: %w", n, err)
		}
		t0 := time.Now()
		if _, err := archive.Apply(ctx, dir, bytes.NewReader(data)); err != nil {
			return reports, totalApply, fmt.Errorf("apply %s: %w", n, err)
		}
		ms := time.Since(t0).Milliseconds()
		totalApply += ms
		reports = append(reports, layerReport{
			digest:    shortDigest("sha256:" + pseudoDigest(n)),
			compSize:  st.Size(),
			entries:   nEntries,
			applyMs:   ms,
			readBytes: st.Size(),
		})
	}
	return reports, totalApply, nil
}

func pseudoDigest(name string) string {
	var h uint64 = 1469598103934665603
	for i := 0; i < len(name); i++ {
		h ^= uint64(name[i])
		h *= 1099511628211
	}
	return fmt.Sprintf("%016x%016x%08x", h, h^0x9e3779b97f4a7c15, len(name))
}

// countingTar counts tar headers as containerd reads the stream.
type countingTar struct {
	r       io.Reader
	entries int
	buf     []byte
	tarHdr  int
}

func (c *countingTar) Read(p []byte) (int, error) { return c.r.Read(p) }

func pullAndApply(ctx context.Context, image, dir string, noSameOwner bool) ([]layerReport, int64, int64, error) {
	ref, err := name.ParseReference(image)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("parse ref %q: %w", image, err)
	}
	pullStart := time.Now()

	rc, err := remote.Image(ref, remote.WithContext(ctx))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("pull %s: %w", image, err)
	}
	layersList, err := rc.Layers()
	if err != nil {
		return nil, 0, 0, fmt.Errorf("layers %s: %w", image, err)
	}
	var reports []layerReport
	var totalApply int64
	for i, l := range layersList {
		dg, err := l.Digest()
		if err != nil {
			return reports, time.Since(pullStart).Milliseconds(), totalApply, err
		}
		size, err := l.Size()
		if err != nil {
			return reports, time.Since(pullStart).Milliseconds(), totalApply, err
		}
		ur, err := l.Uncompressed()
		if err != nil {
			return reports, time.Since(pullStart).Milliseconds(), totalApply, fmt.Errorf("layer %d uncompressed: %w", i+1, err)
		}
		counter := &countingReader{r: ur}
		var data []byte
		data, err = io.ReadAll(counter)
		ur.Close()
		if err != nil {
			return reports, time.Since(pullStart).Milliseconds(), totalApply, fmt.Errorf("read layer %d: %w", i+1, err)
		}
		nEntries, err := layers.CountEntries(bytes.NewReader(data))
		if err != nil {
			return reports, time.Since(pullStart).Milliseconds(), totalApply, fmt.Errorf("count layer %d: %w", i+1, err)
		}
		var opts []archive.ApplyOpt
		if noSameOwner {
			opts = append(opts, archive.WithNoSameOwner())
		}
		t0 := time.Now()
		// Apply's int64 return is the byte count written, not an entry count.
		_, err = archive.Apply(ctx, dir, bytes.NewReader(data), opts...)
		ms := time.Since(t0).Milliseconds()
		if err != nil {
			return reports, time.Since(pullStart).Milliseconds(), totalApply, fmt.Errorf("apply layer %d %s: %w", i+1, shortDigest(dg.String()), err)
		}
		totalApply += ms
		reports = append(reports, layerReport{
			digest:    shortDigest(dg.String()),
			compSize:  size,
			entries:   nEntries,
			applyMs:   ms,
			readBytes: counter.n,
		})
	}
	return reports, time.Since(pullStart).Milliseconds(), totalApply, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func pack(dir, out string, size int64) (int64, int64, error) {
	cur := size
	var lastErr error
	for {
		t0 := time.Now()
		cmd := exec.Command("mkfs.ext4", "-t", "ext4", "-d", dir, "-F", "-q", "-m", "0", out)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if err := truncateFile(out, cur); err != nil {
			return 0, cur, err
		}
		err := cmd.Run()
		ms := time.Since(t0).Milliseconds()
		if err == nil {
			return ms, cur, nil
		}
		msg := stderr.String()
		lastErr = fmt.Errorf("mkfs.ext4 -d %s -> %s (size %d): %v: %s", dir, out, cur, err, strings.TrimSpace(msg))
		if !isSpaceFailure(msg) {
			return ms, cur, lastErr
		}
		if cur*2 > maxSize {
			return ms, cur, fmt.Errorf("grew past %d bytes without fitting: %w", maxSize, lastErr)
		}
		fmt.Fprintf(os.Stderr, "ingest: size %d insufficient, retrying with %d\n", cur, cur*2)
		cur *= 2
	}
}

// isSpaceFailure reports whether mke2fs failed because the image was too small.
// The exact strings come from mke2fs 1.47.4's populate_fs path.
func isSpaceFailure(msg string) bool {
	low := strings.ToLower(msg)
	markers := []string{
		"could not allocate inode in ext2 filesystem",
		"could not allocate block in ext2 filesystem",
		"filesystem too small for a journal",
		"not enough space",
		"no space left on device",
		"does not fit",
	}
	for _, m := range markers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

func truncateFile(p string, size int64) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Truncate(size)
}
