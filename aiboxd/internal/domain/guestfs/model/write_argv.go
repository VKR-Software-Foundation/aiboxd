package model

// The filesystem write route's ARGV half: how much one exec may carry, and the
// argv helpers that install a file.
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
// decode.go; the install plan is in write_plan.go.

import "strings"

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
