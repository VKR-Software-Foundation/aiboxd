package guestfs

// The filesystem write route's ARGV half: where a file's bytes are staged, how
// much one exec may carry, and the execs that install the file.
//
// # The wire shape, from the SDK rather than from taste
//
//   - api-client.js:386-409 maps each file to a tar entry whose name is
//     normalizePath({filePath, extractDir, cwd}) and hands the batch to
//     writeFileArchive.
//   - write-file-archive.js posts to .../fs/write with
//     `content-type: application/gzip` and `x-cwd: extractDir`, body = gzip(tar).
//   - utils/normalizePath.js:16-21 is the decisive one: it returns a path
//     RELATIVE to extractDir ("This function always returns a path relative to
//     params.extractDir"), resolving a relative filePath against `cwd` and an
//     absolute one against extractDir first.
//   - So a tar entry name is NOT an absolute guest path. It is relative to the
//     x-cwd header, and the join is x-cwd + name. The captured exchange agrees:
//     capture.jsonl:7 sends x-cwd "/" with the single entry "tmp/hello.txt".
//   - Success is parsed as EmptyResponse (write-file-archive.js), i.e.
//     `z.object({})` (validators.js:164); capture.jsonl:8 is exactly "{}".
//
// The decode half of the route — tar entries to GuestFile values — is in
// write_decode.go.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
	"sync/atomic"
)

// writeTmp is where a file's bytes land before they are installed at the
// requested path. It is inside the container's own filesystem, so the install is
// a rename within one mount and cannot fail with EXDEV.
const writeTmp = "/tmp"

// TmpDir is writeTmp's exported name: the guest directory a file's bytes are
// staged in before the single trailing rename installs them. It is exported so a
// caller (and a test) can assert a staging path is on the container's own
// filesystem rather than restating "/tmp" and drifting from it.
const TmpDir = writeTmp

// maxArgStrLen is Linux's limit on ONE argv (or environment) string:
//
//	include/uapi/linux/binfmts.h:  #define MAX_ARG_STRLEN (PAGE_SIZE * 32)
//
// PAGE_SIZE is 4096 on both x86_64 and arm64, so the limit is 131,072 bytes —
// INCLUDING the terminating NUL, which execve counts. Measured on the build host:
// an argument of 131,072 bytes fails with E2BIG, 110,000 succeeds
// (TestFsWriteArgvBudgetHoldsOnThisHost re-measures it wherever /bin/sh exists).
const maxArgStrLen = 32 * 4096 // MAX_ARG_STRLEN, PAGE_SIZE = 4096

// writePathMax is PATH_MAX on Linux, INCLUDING the terminating NUL: the longest
// legal path is writePathMax-1 = 4095 bytes. A longer path is one the guest's
// syscalls cannot address (ENAMETOOLONG), so FileWriteCommands and ReadTarGz
// refuse it rather than handing the guest a path it cannot use.
const writePathMax = 4096

// The staging name is a fixed-length SHA-256 digest of the entry path plus a
// per-call sequence, not the hex-encoded path itself: hex-encoding a legal
// 4095-byte path would produce an 8209-byte staging path, over PATH_MAX. The
// digest keeps the collision-free property (different entry paths, and two
// calls for the same entry, give different staging names) at a constant 83
// bytes: writeTmp + chunkTmpPrefix + 64 hex chars.
const (
	chunkTmpPrefix = "/.aiboxd-write-"
	chunkTmpDigest = sha256.Size * 2 // hex chars in one SHA-256 digest
	chunkTmpMaxLen = len(writeTmp) + len(chunkTmpPrefix) + chunkTmpDigest
)

// chunkTmpSeq makes every staging name unique to the call that requested it.
// Two concurrent FileWriteCommands calls for the same target would otherwise
// share one staging file, so one call's `: >` would truncate the other's bytes
// and their chunks would interleave before the rename.
var chunkTmpSeq uint64

// writeAppendTail is the part of an append statement that is NOT the payload, with
// empty quoting around the payload and the staging path:
//
//	printf %s '' | base64 -d >> ''
//
// It is spelled out here rather than measured, because this is what
// PayloadMax is derived FROM: a derivation that measured the command it is
// defining would be circular. TestFsWriteAppendArgvFitsMaxArgStrLen checks the
// real command against the result, so the two cannot drift unnoticed.
const writeAppendTail = "printf %s '' | base64 -d >> ''"

// writeAppendOverhead is the non-payload part of the largest append argv element
// this route can build: the tail, plus the worst-case quoted staging path.
// ShellQuote's worst case is every byte a single quote, which becomes '\” (4
// bytes), so quoting can add 4 bytes per input byte; the two outer quotes are
// already counted in writeAppendTail. The staging path has a fixed maximum length
// (chunkTmpMaxLen), so 4×chunkTmpMaxLen covers any bytes in it — the bound does
// not depend on the digest being quote-free.
const writeAppendOverhead = len(writeAppendTail) + 4*chunkTmpMaxLen

// PayloadMax is the most CONTENT one exec may carry.
//
// # Which limit binds, and why it is not the one the route was built for
//
// Three limits apply to one chunk, and the SMALLEST decides:
//
//  1. ttrpc messageLengthMax = 4 MiB (channel.go:33, applied to the whole
//     proto.Marshal'd ExecProcessRequest by channel.go:145-148, which returns
//     OversizedMessageError). The chunk is one element of Args, and base64 pays
//     4/3.
//  2. MAX_ARG_STRLEN = 32 × PAGE_SIZE = 131,072 bytes (maxArgStrLen). THIS ONE
//     BINDS: it is 31.3× SMALLER than the frame, and it is a HARD execve refusal
//     — E2BIG — not a transport error.
//  3. ARG_MAX (2 MiB here, sysconf(_SC_ARG_MAX)) bounds the WHOLE argv+envp
//     block, not one string, and one exec carries one payload argument, so it
//     cannot bind before (2) does. It is listed so the choice is complete.
//
// # The defect this fixes
//
// The bound was formerly 3 MiB - 64 KiB = 3,080,192 bytes, sized ONLY by (1). One
// chunk's base64 is 4,106,924 bytes as a SINGLE argv element — 31.3× over (2) — so
// every chunk over 64 KiB of content failed execve with E2BIG before the guest
// command ran. Confirmed live: an 8 MiB fs.writeFile returned `409
// guest_command_failed … exit 7: no output`, while 5-byte writes in the same
// sandbox succeeded. The old tests only asserted the 4 MiB frame, so they stayed
// green while the route was dead on any file over one real chunk.
//
// # How the wrapper is paid for
//
// The argv element is the payload plus writeAppendOverhead, and execve counts the
// trailing NUL:
//
//	base64Max = maxArgStrLen - 1 - writeAppendOverhead     (the -1 is the NUL)
//	content   = floor(base64Max / 4) × 3                   (4 base64 chars per 3 bytes)
//
// # What the cost is, accepted deliberately
//
// MaxEntry stays 64 MiB, so a 64 MiB entry becomes ~687 exec round trips instead
// of ~22. That is the price of a route that works, and
// TestFsWriteAYearOfChunksStaysBounded pins the count so it cannot silently grow
// by another factor. TestFsWritePayloadChunksCoverOneEntry still pins that this
// bound DIVIDES MaxEntry — it no longer bounds what the route accepts, it chunks.
const PayloadMax = (maxArgStrLen - 1 - writeAppendOverhead) / 4 * 3

// ChunkCount is how many chunks of PayloadMax a file of size bytes needs. The last
// chunk carries the remainder, so it is the minimum count: N-1 chunks do not
// cover size (TestFsWritePayloadChunksCoverOneEntry asserts both halves of that).
func ChunkCount(size int) int {
	if size <= 0 {
		return 0
	}
	return (size + PayloadMax - 1) / PayloadMax
}

// ChunkTmp is the staging path for one entry: writeTmp plus a fixed-length name
// derived from the ENTRY's full path, not from its base name alone, and from a
// per-call sequence so two calls for the same entry never share a staging file.
//
// ChunkTmp("/a/x") and ChunkTmp("/b/x") must differ, or two archives writing the
// same base name concurrently would interleave their chunks into one staging file
// and the rename would install the mix. The name is the hex SHA-256 of the path
// and sequence, so it is a single [0-9a-f] word a single-quoted shell word can
// never misinterpret, it stays well under PATH_MAX for any legal entry path, and
// it still lives in /tmp — the container's own filesystem, so the final rename
// cannot be EXDEV.
func ChunkTmp(entry string) string {
	seq := atomic.AddUint64(&chunkTmpSeq, 1)
	seed := fmt.Sprintf("%s\x00%p\x00%d", entry, &chunkTmpSeq, seq)
	sum := sha256.Sum256([]byte(seed))
	return writeTmp + chunkTmpPrefix + hex.EncodeToString(sum[:])
}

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
// built, because this slice's Command value carries no stdin: it has Path, Args,
// Env and Dir only (see spec.go), and the one stdin-shaped surface,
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
func FileWriteCommands(f GuestFile) ([]Command, string, error) {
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

	tmp := ChunkTmp(f.Path)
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

// ShScript wraps one statement in the `sh -c … --` argv the agent runs. The
// trailing `--` is argv[0] for the script, so nothing depends on $0.
func ShScript(script string) Command {
	return Command{Path: "sh", Args: []string{"-c", script, "--"}}
}

// ShellQuote renders s as one single-quoted shell word. A single quote inside s is
// the one byte with meaning inside single quotes, and it is escaped by closing the
// quote, emitting a backslash-escaped one and reopening.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
