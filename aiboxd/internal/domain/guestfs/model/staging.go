package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

// StagingName returns the staging path for entry at sequence number seq.
//
// ChunkTmp("/a/x") and ChunkTmp("/b/x") must differ, or two archives writing the
// same base name concurrently would interleave their chunks into one staging file
// and the rename would install the mix. The name is the hex SHA-256 of the path
// and sequence, so it is a single [0-9a-f] word a single-quoted shell word can
// never misinterpret, it stays well under PATH_MAX for any legal entry path, and
// it still lives in /tmp — the container's own filesystem, so the final rename
// cannot be EXDEV.
func StagingName(entry string, seq uint64) string {
	seed := fmt.Sprintf("%s\x00%d", entry, seq)
	sum := sha256.Sum256([]byte(seed))
	return writeTmp + chunkTmpPrefix + hex.EncodeToString(sum[:])
}
