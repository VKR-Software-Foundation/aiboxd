package model

import (
	"encoding/base64"
	"fmt"
	"path"
	"strings"
)

// FileWriteCommands builds the execs that install f inside the container, and
// returns the staging path they all address.
//
// # The shape
//
//  1. sh -c 'mkdir -p -- <parent> && : > <staging>'
//  2. sh -c "printf %s <b64 chunk k> | base64 -d >> <staging>"      (per chunk)
//  3. sh -c '[chown -- <uid>:<gid> <staging> &&] chmod -- <mode> <staging> && mv -f -- <staging> <target>'
//
// A directory entry has no content and no staging file: it is one exec,
//
//	sh -c 'mkdir -p -- <dir> && [chown -- <uid>:<gid> <dir> &&] chmod -- <mode> <dir>'
//
// The staging file is opened with `: >`, TRUNCATING any leftover from an earlier
// interrupted attempt, which is what makes a retry start clean; every chunk is
// APPENDED; and the install is the single statement pair that makes the target
// exist. A non-zero uid/gid is applied with chown before chmod (chown can clear
// mode bits); the default 0:0 entry emits no chown, so an unprivileged exec user
// is not asked to change ownership it cannot change.
//
// next supplies the staging path for a file entry. It is called ONLY after f has
// been validated, so a refused entry never consumes a staging sequence number.
//
// # Why the target is never partially written
//
// Only step 3 creates or replaces the target, and it does so with `mv -f`, a
// rename(2) within one filesystem (/tmp and any absolute target are on the
// container's own rootfs). rename is atomic: a concurrent reader sees the old
// inode or the complete new one, never a prefix. An interruption after any chunk
// leaves bytes at the STAGING path and NOTHING at the target — the caller gets a
// 409, and the target still holds whatever it held before (or does not exist). The
// staging file is removed best-effort on failure so a refused write does not
// litter /tmp, but its removal is not what protects the target.
//
// # Why not `cat` on stdin
//
// The obvious mechanism — `sh -c 'cat > <path>'` with the bytes on stdin — is NOT
// built, because this slice's Command value carries no stdin: it has Path and
// Args only (see spec.go), and the one stdin-shaped surface,
// command.StdinWriter, is keyed by an ExecID belonging to a separate streaming
// route. Whether a process started by Exec can even be addressed by an exec id
// this route mints is unverified, so a delivery built on it would rest on a
// channel nothing in this repo has proven.
//
// # Why base64 in argv
//
// The bytes travel as a base64 element of argv. Direct hex was rejected on size:
// at 2 bytes of text per byte it would halve the content one MAX_ARG_STRLEN argv
// element can carry against base64's 4/3 — and MAX_ARG_STRLEN, not the ttrpc
// frame, is now the bound (see PayloadMax). base64 is also the only encoding here
// whose output alphabet ([A-Za-z0-9+/=]) is a subset of what a single-quoted
// shell word can never misinterpret, and each chunk is encoded independently so a
// chunk is self-contained.
//
// # Binary safety
//
// base64 is a bijection on arbitrary bytes, and the guest decodes it with a tool
// rather than by the shell: `base64 -d`. Every payload, path and mode is a
// single-quoted shell word, so no byte in them — `$`, backtick, `;`, a newline, a
// quote — is interpreted. Nothing anywhere decodes the content as text.
//
// # The size bound
//
// An entry over MaxEntry is refused here as well as in ReadTarGz, so a caller that
// reached this function by another path cannot deliver a file past the
// decompression bound. That refusal is the ONLY size refusal left on this path:
// the payload bound no longer rejects, it chunks.
func FileWriteCommands(f GuestFile, next func(entry string) string) ([]Command, string, error) {
	if len(f.Path) >= writePathMax {
		return nil, "", fmt.Errorf("%w: path %q is %d bytes; the guest PATH_MAX is %d bytes "+
			"including its NUL", ErrBadPath, f.Path, len(f.Path), writePathMax)
	}
	base := path.Base(f.Path)
	if base == "." || base == "/" || base == ".." || strings.ContainsRune(base, 0) {
		return nil, "", ErrUnwritableName
	}
	quotedPath := ShellQuote(f.Path)
	mode := fmt.Sprintf("%04o", f.Mode&0o7777)
	owner := ""
	if f.Uid != 0 || f.Gid != 0 {
		owner = fmt.Sprintf("chown -- %d:%d %s && ", f.Uid, f.Gid, quotedPath)
	}

	if f.Dir {
		return []Command{ShScript(
			"mkdir -p -- " + quotedPath + " && " + owner +
				"chmod -- " + mode + " " + quotedPath)}, "", nil
	}

	if len(f.Content) > MaxEntry {
		return nil, "", fmt.Errorf("%w: file %q is %d bytes, more than the %d this endpoint "+
			"accepts per entry", ErrTooLarge, f.Path, len(f.Content), int64(MaxEntry))
	}

	tmp := next(f.Path)
	quotedTmp := ShellQuote(tmp)
	fileOwner := ""
	if f.Uid != 0 || f.Gid != 0 {
		fileOwner = fmt.Sprintf("chown -- %d:%d %s && ", f.Uid, f.Gid, quotedTmp)
	}

	cmds := make([]Command, 0, ChunkCount(len(f.Content))+2)
	cmds = append(cmds, ShScript(
		"mkdir -p -- "+ShellQuote(path.Dir(f.Path))+
			" && : > "+quotedTmp))

	for off := 0; off < len(f.Content); off += PayloadMax {
		end := off + PayloadMax
		if end > len(f.Content) {
			end = len(f.Content)
		}
		cmds = append(cmds, ShScript(
			"printf %s "+ShellQuote(base64.StdEncoding.EncodeToString(f.Content[off:end]))+
				" | base64 -d >> "+quotedTmp))
	}

	cmds = append(cmds, ShScript(
		fileOwner+"chmod -- "+mode+" "+quotedTmp+
			" && mv -f -- "+quotedTmp+" "+quotedPath))

	return cmds, tmp, nil
}
