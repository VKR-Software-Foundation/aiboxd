package identity

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"aiboxd/internal/adapters/outbound/host/install/options"
)

// groupName is the group that grants client commands read access to the token.
const groupName = "aiboxd"

// defaultLookupGroup resolves a group name through the system group database.
func defaultLookupGroup(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return 0, fmt.Errorf("group %s has non-numeric gid %q: %w", name, g.Gid, err)
	}
	return gid, nil
}

// defaultGroupAdd creates a group with groupadd, directly and with no shell. A
// missing groupadd returns exec.ErrNotFound so the caller can warn and skip.
func defaultGroupAdd(name string) error {
	path, err := exec.LookPath("groupadd")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return exec.ErrNotFound
		}
		return err
	}
	return exec.Command(path, "--force", name).Run()
}

// lookupGroup resolves the group lookup dependency, defaulting to os/user.
func lookupGroup(o *options.Opts) func(string) (int, error) {
	if o.LookupGroup != nil {
		return o.LookupGroup
	}
	return defaultLookupGroup
}

// groupAdd resolves the group creation dependency, defaulting to groupadd.
func groupAdd(o *options.Opts) func(string) error {
	if o.GroupAdd != nil {
		return o.GroupAdd
	}
	return defaultGroupAdd
}

// ensureGroup makes the aiboxd group exist for a live install and returns its
// gid plus whether group access is available. A missing groupadd warns and
// continues without group access; any other groupadd failure is fatal.
func EnsureGroup(opts *options.Opts, stderr io.Writer) (int, bool, int) {
	if opts.DestDir != "" {
		return 0, false, options.ExitOK
	}
	lookup := lookupGroup(opts)
	gid, err := lookup(groupName)
	if err == nil {
		return gid, true, options.ExitOK
	}
	if !isMissingGroupError(err) {
		fmt.Fprintf(stderr, "aiboxd install: look up group %s: %v\n", groupName, err)
		return 0, false, options.ExitFail
	}
	if err := groupAdd(opts)(groupName); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			fmt.Fprintf(stderr, "aiboxd install: warning: groupadd not found; skipped creating the %s group\n", groupName)
			return 0, false, options.ExitOK
		}
		fmt.Fprintf(stderr, "aiboxd install: groupadd %s: %v\n", groupName, err)
		return 0, false, options.ExitFail
	}
	gid, err = lookup(groupName)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: look up group %s after groupadd: %v\n", groupName, err)
		return 0, false, options.ExitFail
	}
	return gid, true, options.ExitOK
}

// isMissingGroupError reports whether a group lookup failed because the group
// does not exist (the only case that should trigger groupadd).
func isMissingGroupError(err error) bool {
	var unknown user.UnknownGroupError
	if errors.As(err, &unknown) {
		return true
	}
	return errors.Is(err, os.ErrNotExist)
}

// groupInstructionUser names SUDO_USER when it is a real user, otherwise the
// literal $USER so the operator's shell expands it.
func groupInstructionUser() string {
	u := os.Getenv("SUDO_USER")
	if u != "" && u != "root" {
		return u
	}
	return "$USER"
}

// printGroupInstruction prints the one-time Docker-style instruction for
// joining the aiboxd group; it never adds a user itself.
func PrintGroupInstruction(stdout io.Writer) {
	fmt.Fprintln(stdout, "aiboxd group access: add your user with")
	fmt.Fprintf(stdout, "  sudo usermod -aG %s %s\n", groupName, groupInstructionUser())
	fmt.Fprintf(stdout, "then re-login (or run `newgrp %s`) so client commands work without sudo.\n", groupName)
	fmt.Fprintln(stdout, "warning: members of the aiboxd group can read the daemon's bearer credential; treat group membership as API access.")
}

const (
	tokenRandBytes = 32
	tokenFileMode  = 0o640
)

// tokenFilePath is the token file named by the generated config.toml.
func tokenFilePath(opts *options.Opts) string {
	return filepath.Join(options.ResolvedStateDir(opts), "token")
}

// ensureToken creates the token file when absent, or keeps an existing token
// and fixes its ownership/mode for group access. Every check and change is made
// on an opened descriptor (O_NOFOLLOW + fstat/fchmod/fchown), so a symlink or
// swap at the path cannot redirect the install. All operations go through the
// filesystem seam.
func EnsureToken(opts *options.Opts, gid int, stderr io.Writer) int {
	full := opts.Under(tokenFilePath(opts))
	fs := options.ResolveFS(opts)
	if code := checkTokenStateDir(fs, opts.Under(options.ResolvedStateDir(opts)), stderr); code != options.ExitOK {
		return code
	}
	f, err := fs.OpenNoFollow(full)
	if errors.Is(err, os.ErrNotExist) {
		return writeToken(fs, full, gid, stderr)
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			fmt.Fprintf(stderr, "aiboxd install: token file %s is a symlink; refusing to follow it\n", full)
			return options.ExitFail
		}
		fmt.Fprintf(stderr, "aiboxd install: open token file %s: %v\n", full, err)
		return options.ExitFail
	}
	defer fs.CloseFile(f)
	fi, err := fs.Fstat(f)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat token file %s: %v\n", full, err)
		return options.ExitFail
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "aiboxd install: token file %s is not a regular file (mode %v)\n", full, fi.Mode())
		return options.ExitFail
	}
	return fixTokenOwnership(fs, f, full, gid, stderr)
}

// checkTokenStateDir refuses a token directory that is not a root-owned
// directory or that is group- or world-writable, before any token is written.
func checkTokenStateDir(fs options.FSOps, dir string, stderr io.Writer) int {
	fi, err := fs.Lstat(dir)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat state directory %s: %v\n", dir, err)
		return options.ExitFail
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		fmt.Fprintf(stderr, "aiboxd install: state directory %s is not a directory (mode %v)\n", dir, fi.Mode())
		return options.ExitFail
	}
	uid, ok := fs.Owner(fi)
	if !ok {
		fmt.Fprintf(stderr, "aiboxd install: cannot determine the owner of state directory %s\n", dir)
		return options.ExitFail
	}
	if uid != 0 {
		fmt.Fprintf(stderr, "aiboxd install: state directory %s must be owned by root (uid 0), not uid %d\n", dir, uid)
		return options.ExitFail
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		fmt.Fprintf(stderr, "aiboxd install: state directory %s must not be group- or world-writable (mode %04o)\n", dir, perm)
		return options.ExitFail
	}
	return options.ExitOK
}

// fixTokenOwnership sets the token to mode 0640 before chowning it root:<gid>,
// so ownership never grants a group a more permissive mode than intended. The
// contents are preserved.
func fixTokenOwnership(fs options.FSOps, f *os.File, path string, gid int, stderr io.Writer) int {
	if err := options.ChmodFile(fs, f, tokenFileMode); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: chmod %s: %v\n", path, err)
		return options.ExitFail
	}
	if err := fs.Fchown(f, 0, gid); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: chown %s: %v\n", path, err)
		return options.ExitFail
	}
	return options.ExitOK
}

// writeToken generates 32 random bytes as hex plus a newline and writes them
// atomically: temp file, mode, ownership, fsync, close, rename, directory
// fsync. Mode precedes ownership on the temp descriptor, and a failed directory
// fsync removes the renamed token so no un-durable token is left behind.
func writeToken(fs options.FSOps, full string, gid int, stderr io.Writer) int {
	tok, err := newToken()
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return options.ExitFail
	}
	dir := filepath.Dir(full)
	if err := fs.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: mkdir %s: %v\n", dir, err)
		return options.ExitFail
	}
	tmp, err := fs.CreateTemp(dir, ".aiboxd-token-*")
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: temp token file in %s: %v\n", dir, err)
		return options.ExitFail
	}
	tmpName := tmp.Name()
	defer fs.Remove(tmpName)

	if err := options.WriteBody(fs, tmp, tok+"\n"); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: write token %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := options.ChmodFile(fs, tmp, tokenFileMode); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: chmod token %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.Fchown(tmp, 0, gid); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: chown token %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.SyncFile(tmp); err != nil {
		fs.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: fsync token %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.CloseFile(tmp); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: close token %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.Rename(tmpName, full); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: rename token into %s: %v\n", full, err)
		return options.ExitFail
	}
	if err := fs.SyncDir(dir); err != nil {
		fs.Remove(full)
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", dir, err)
		return options.ExitFail
	}
	return options.ExitOK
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
