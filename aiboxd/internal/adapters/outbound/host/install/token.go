package install

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const (
	tokenRandBytes = 32
	tokenFileMode  = 0o640
)

// tokenFilePath is the token file named by the generated config.toml.
func tokenFilePath(opts *Opts) string {
	return filepath.Join(resolvedStateDir(opts), "token")
}

// ensureToken creates the token file when absent, or keeps an existing token
// and fixes its ownership/mode for group access. Every check and change is made
// on an opened descriptor (O_NOFOLLOW + fstat/fchmod/fchown), so a symlink or
// swap at the path cannot redirect the install. All operations go through the
// filesystem seam.
func ensureToken(opts *Opts, gid int, stderr io.Writer) int {
	full := opts.Under(tokenFilePath(opts))
	fs := opts.fs()
	if code := checkTokenStateDir(fs, opts.Under(resolvedStateDir(opts)), stderr); code != ExitOK {
		return code
	}
	f, err := fs.OpenNoFollow(full)
	if errors.Is(err, os.ErrNotExist) {
		return writeToken(fs, full, gid, stderr)
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			fmt.Fprintf(stderr, "aiboxd install: token file %s is a symlink; refusing to follow it\n", full)
			return ExitFail
		}
		fmt.Fprintf(stderr, "aiboxd install: open token file %s: %v\n", full, err)
		return ExitFail
	}
	defer fs.CloseFile(f)
	fi, err := fs.Fstat(f)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat token file %s: %v\n", full, err)
		return ExitFail
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "aiboxd install: token file %s is not a regular file (mode %v)\n", full, fi.Mode())
		return ExitFail
	}
	return fixTokenOwnership(fs, f, full, gid, stderr)
}

// checkTokenStateDir refuses a token directory that is not a root-owned
// directory or that is group- or world-writable, before any token is written.
func checkTokenStateDir(fs FSOps, dir string, stderr io.Writer) int {
	fi, err := fs.Lstat(dir)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat state directory %s: %v\n", dir, err)
		return ExitFail
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		fmt.Fprintf(stderr, "aiboxd install: state directory %s is not a directory (mode %v)\n", dir, fi.Mode())
		return ExitFail
	}
	uid, ok := fs.Owner(fi)
	if !ok {
		fmt.Fprintf(stderr, "aiboxd install: cannot determine the owner of state directory %s\n", dir)
		return ExitFail
	}
	if uid != 0 {
		fmt.Fprintf(stderr, "aiboxd install: state directory %s must be owned by root (uid 0), not uid %d\n", dir, uid)
		return ExitFail
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		fmt.Fprintf(stderr, "aiboxd install: state directory %s must not be group- or world-writable (mode %04o)\n", dir, perm)
		return ExitFail
	}
	return ExitOK
}

// fixTokenOwnership sets the token to mode 0640 before chowning it root:<gid>,
// so ownership never grants a group a more permissive mode than intended. The
// contents are preserved.
func fixTokenOwnership(fs FSOps, f *os.File, path string, gid int, stderr io.Writer) int {
	if err := chmodFile(fs, f, tokenFileMode); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: chmod %s: %v\n", path, err)
		return ExitFail
	}
	if err := fs.Fchown(f, 0, gid); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: chown %s: %v\n", path, err)
		return ExitFail
	}
	return ExitOK
}

// writeToken generates 32 random bytes as hex plus a newline and writes them
// atomically: temp file, mode, ownership, fsync, close, rename, directory
// fsync. Mode precedes ownership on the temp descriptor, and a failed directory
// fsync removes the renamed token so no un-durable token is left behind.
func writeToken(fs FSOps, full string, gid int, stderr io.Writer) int {
	tok, err := newToken()
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}
	dir := filepath.Dir(full)
	if err := fs.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: mkdir %s: %v\n", dir, err)
		return ExitFail
	}
	tmp, err := fs.CreateTemp(dir, ".aiboxd-token-*")
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: temp token file in %s: %v\n", dir, err)
		return ExitFail
	}
	tmpName := tmp.Name()
	defer fs.Remove(tmpName)

	if err := writeString(fs, tmp, tok+"\n"); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: write token %s: %v\n", full, err)
		return ExitFail
	}
	if err := chmodFile(fs, tmp, tokenFileMode); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: chmod token %s: %v\n", full, err)
		return ExitFail
	}
	if err := fs.Fchown(tmp, 0, gid); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: chown token %s: %v\n", full, err)
		return ExitFail
	}
	if err := fs.SyncFile(tmp); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: fsync token %s: %v\n", full, err)
		return ExitFail
	}
	if err := fs.CloseFile(tmp); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: close token %s: %v\n", full, err)
		return ExitFail
	}
	if err := fs.Rename(tmpName, full); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: rename token into %s: %v\n", full, err)
		return ExitFail
	}
	if err := fs.SyncDir(dir); err != nil {
		fs.Remove(full)
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", dir, err)
		return ExitFail
	}
	return ExitOK
}

// newToken generates 32 random bytes hex-encoded, matching the daemon's token
// format (cli/options/auth writeTokenFile appends the newline).
func newToken() (string, error) {
	raw := make([]byte, tokenRandBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate a token: %w", err)
	}
	return hex.EncodeToString(raw), nil
}
