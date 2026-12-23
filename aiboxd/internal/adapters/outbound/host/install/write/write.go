package write

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/adapters/outbound/host/install/options"
)

// file copies src to dst with mode, streaming through the seam so a large asset
// (p1.erofs is ~97.5 MB) is never buffered whole in memory.
func File(opts *options.Opts, src, dst string, mode os.FileMode, stderr io.Writer) int {
	fs := options.ResolveFS(opts)
	srcFile, err := fs.Open(src)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read %s: %v\n", src, err)
		return options.ExitFail
	}
	defer fs.CloseFile(srcFile)
	var total int64
	if fi, serr := fs.Fstat(srcFile); serr == nil {
		total = fi.Size()
	}
	cfg := opts.Progress
	if cfg.Writer == nil {
		cfg.Writer = stderr
	}
	progress := fetch.NewProgress(filepath.Base(dst), total, cfg)
	code := writeAtomic(opts, opts.Under(dst), mode, "copy", func(tmp *os.File) error {
		_, err := fs.CopyProgress(tmp, srcFile, progress)
		return err
	}, stderr)
	if code == options.ExitOK {
		progress.Done()
	}
	return code
}

// Content writes body to dst atomically: a temp file in the destination
// directory, fsync'd and renamed, so an interrupted install cannot leave a
// half-written file a service would try to execute. The destination directory is
// fsync'd after the rename, so the new NAME is durable too and not only the file
// it points at.
func Content(opts *options.Opts, dst, body string, mode os.FileMode, stderr io.Writer) int {
	return ContentAt(opts, opts.Under(dst), body, mode, stderr)
}

// ContentAt is Content for an already-resolved path under DESTDIR, used when
// the destination is a symlink's target rather than an install path.
func ContentAt(opts *options.Opts, full, body string, mode os.FileMode, stderr io.Writer) int {
	fs := options.ResolveFS(opts)
	return writeAtomic(opts, full, mode, "write", func(tmp *os.File) error {
		return options.WriteBody(fs, tmp, body)
	}, stderr)
}

// writeAtomic is the shared atomic-write path for string bodies and streamed
// file copies. full is the destination path (already under DESTDIR). The temp
// file is always removed on failure.
func writeAtomic(opts *options.Opts, full string, mode os.FileMode, verb string, fill func(tmp *os.File) error, stderr io.Writer) int {
	fs := options.ResolveFS(opts)
	if err := fs.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: mkdir %s: %v\n", filepath.Dir(full), err)
		return options.ExitFail
	}
	tmp, err := fs.CreateTemp(filepath.Dir(full), ".aiboxd-install-*")
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: temp file: %v\n", err)
		return options.ExitFail
	}
	defer fs.Remove(tmp.Name())

	if err := fill(tmp); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: %s %s: %v\n", verb, full, err)
		return options.ExitFail
	}
	if err := options.ChmodFile(fs, tmp, mode); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: chmod %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.SyncFile(tmp); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.CloseFile(tmp); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: close %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.Rename(tmp.Name(), full); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: rename into %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.SyncDir(filepath.Dir(full)); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", filepath.Dir(full), err)
		return options.ExitFail
	}
	return options.ExitOK
}

// symlinkTempSeq makes temp link names unique within this process; the pid
// keeps concurrent processes apart.
var symlinkTempSeq atomic.Uint64

func tempLinkPath(full string) string {
	n := symlinkTempSeq.Add(1)
	return filepath.Join(filepath.Dir(full), fmt.Sprintf(".%s.link-%d-%d", filepath.Base(full), os.Getpid(), n))
}

// Symlink writes linkPath as a symlink to target, replacing whatever was there.
// -f semantics: a second install overwrites rather than failing.
//
// THE REPLACEMENT IS ATOMIC: a temp link in the same directory is created and
// renamed over the destination, so there is no window in which the path does not
// exist (the previous unlink-then-symlink pair had one, and a reader during it saw
// ENOENT rather than the old or the new link). The directory is fsync'd after the
// rename for the same reason content's is.
//
// The temp link is created directly with symlink(2) at a unique non-existent
// name, retrying on EEXIST; no temp file is pre-created at that name.
func Symlink(opts *options.Opts, linkPath, target string) error {
	full := opts.Under(linkPath)
	dir := filepath.Dir(full)
	fs := options.ResolveFS(opts)
	if err := fs.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var tmp string
	var err error
	const maxAttempts = 100
	for i := 0; i < maxAttempts; i++ {
		tmp = tempLinkPath(full)
		err = fs.Symlink(target, tmp)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if err != nil {
		return err
	}
	if err := fs.Rename(tmp, full); err != nil {
		fs.Remove(tmp)
		return err
	}
	return fs.SyncDir(dir)
}
