package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"aiboxd/internal/app"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// The filesystem write route: POST .../fs/write.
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

// fsWriteMaxBody is a sanity cap on the COMPRESSED body, and it is NOT the
// bound that protects the daemon.
//
// The SDK has already read the whole tarball into memory before sending it
// (write-file-archive.js consumes the FileWriter's readable), so the body is one
// upload rather than a stream. Capping it bounds the bytes this handler pulls
// off the socket.
//
// It cannot protect the heap. gzip's ratio is unbounded — a few hundred KiB of
// it expands to hundreds of GiB of zeroes — so a limit on the compressed stream
// says nothing about what the decoder produces. That is what fsWriteMaxTotal and
// fsWriteMaxEntry bound, applied while DECOMPRESSING (see readTarGz): the daemon
// previously read each entry with an unbounded io.ReadAll from the gzip reader
// and could be OOM-killed by one request, taking every sandbox with it.
const fsWriteMaxBody = 256 << 20 // 256 MiB of gzip

// fsWriteMaxTotal is the most DECOMPRESSED tar bytes one request may produce,
// counted across every entry and every header.
const fsWriteMaxTotal = 256 << 20 // 256 MiB

// fsWriteMaxEntry is the most contiguous data one tar entry may carry, i.e. the
// largest single allocation this handler will make for a file's content. It is
// the per-allocation bound; fsWriteMaxTotal is the aggregate one. Both are
// needed: a total bound alone still permits one 256 MiB ReadAll, and a per-entry
// bound alone permits unlimited entries.
const fsWriteMaxEntry = 64 << 20 // 64 MiB

// errFSWriteTooLarge reports that the archive's decompressed size exceeded
// fsWriteMaxTotal or fsWriteMaxEntry.
//
// It is a distinct error so the handler answers it with a typed 4xx: the request
// is a client error (an archive the caller must not send), not a server fault,
// and the caller needs to be told that rather than receiving a 500 that suggests
// retrying.
var errFSWriteTooLarge = errors.New("archive expands past the size this endpoint accepts")

// handleFsWrite serves POST /v2/sandboxes/sessions/{sessionID}/fs/write.
//
// It decodes the gzip'd tar, resolves every entry against x-cwd, refuses the
// whole archive if ANY entry escapes that base, and only then writes the entries
// through the guest file channel in tar order.
//
// Refusing the whole archive before writing anything is deliberate: a traversal
// that is detected after the legitimate entries were written has already made a
// partial change to the guest, and the caller has no way to distinguish that
// from a complete one.
func (s *Server) handleFsWrite(w http.ResponseWriter, r *http.Request, p Params) error {
	if s.fs == nil {
		return errorf(CodeNotImplemented, "POST %s is registered but no guest file system is wired", r.URL.Path)
	}

	base := r.Header.Get("x-cwd")
	if base == "" {
		// The SDK always sends extractDir (write-file-archive.js). A request
		// without it is not one this backend invents a base for; falling back
		// to the session cwd would silently place files somewhere the caller
		// never named.
		return errorf(CodeBadRequest, "x-cwd header is required")
	}
	if !path.IsAbs(base) {
		return errorf(CodeBadRequest, "x-cwd must be an absolute path, got %q", base)
	}

	files, err := readTarGz(r.Body, base)
	if err != nil {
		var escape *pathEscapesBaseError
		if errors.As(err, &escape) {
			return errorf(CodePathEscapesBase, "%s escapes the base %q", escape.Entry, base)
		}
		// A typed 400, not a 500: the archive is the caller's to fix, and a 500
		// would invite a retry of the same bomb. It also must not be a
		// 409/410/422 — the SDK's withResume retries those.
		// errFSWriteTooLarge takes this path like any other malformed archive;
		// it exists as a sentinel so readTarGz's message names WHICH bound was
		// exceeded rather than a bare gzip/tar error.
		return errorf(CodeBadRequest, "invalid tar.gz body: %v", err)
	}
	if len(files) == 0 {
		// An empty archive is a successful no-op: the SDK is happy with {} and
		// the guest did not need to change.
		writeJSON(w, http.StatusOK, emptyResponse{})
		return nil
	}

	_, sessionID, err := s.sessionLookup(p)
	if err != nil {
		return err
	}
	if err := s.deliverFiles(r, sessionID, files); err != nil {
		// The only size refusal left on this path is an entry over
		// fsWriteMaxEntry, and it is the archive's fault: a typed 400, and not a
		// 500 that invites a retry. An entry over ONE payload chunk is not
		// refused here — fileWriteCommands chunks it through fsWriteChunkCount
		// execs, staged under /tmp and installed by a single rename.
		if errors.Is(err, errFSWriteTooLarge) {
			return errorf(CodeBadRequest, "invalid tar.gz body: %v", err)
		}
		return err
	}
	writeJSON(w, http.StatusOK, emptyResponse{})
	return nil
}

// fsWriteTmp is where a file's bytes land before they are installed at the
// requested path. It is inside the container's own filesystem, so the install is
// a rename within one mount and cannot fail with EXDEV.
const fsWriteTmp = "/tmp"

// maxArgStrLen is Linux's limit on ONE argv (or environment) string:
//
//	include/uapi/linux/binfmts.h:  #define MAX_ARG_STRLEN (PAGE_SIZE * 32)
//
// PAGE_SIZE is 4096 on both x86_64 and arm64, so the limit is 131,072 bytes —
// INCLUDING the terminating NUL, which execve counts. Measured on the build host:
// an argument of 131,072 bytes fails with E2BIG, 110,000 succeeds
// (TestFsWriteArgvBudgetHoldsOnThisHost re-measures it wherever /bin/sh exists).
const maxArgStrLen = 32 * 4096 // MAX_ARG_STRLEN, PAGE_SIZE = 4096

// fsWritePathMax is the longest guest path this route will build a staging name
// for. Linux allows PATH_MAX (4096) bytes for a path, but the section the append
// statement must carry is the STAGING path, and fsWriteChunkTmp expands the entry
// path to HEX — so it is twice the entry path plus its own prefix. Nothing on the
// route bounds an entry NAME (readTarGz caps entry SIZE), so PATH_MAX is what
// limits it: a longer staging path is a path the guest's syscalls cannot address.
const fsWritePathMax = 4096

// fsWriteAppendTail is the part of an append statement that is NOT the payload,
// with empty quoting around the payload and the staging path:
//
//	printf %s '' | base64 -d >> ''
//
// It is spelled out here rather than measured, because this is what
// fsWritePayloadMax is derived FROM: a derivation that measured the command it is
// defining would be circular. TestFsWriteAppendArgvFitsMaxArgStrLen checks the
// real command against the result, so the two cannot drift unnoticed.
const fsWriteAppendTail = "printf %s '' | base64 -d >> ''"

// fsWriteAppendOverhead is the non-payload part of the largest append argv
// element this route can build: the tail, plus the worst-case quoted staging path.
// shellQuote can at worst double a word (every byte a quote), and the staging path
// is at most 2×fsWritePathMax of hex plus its /tmp prefix, so 4×fsWritePathMax
// covers it with room; the bound therefore does not depend on hex bytes being
// quote-free.
const fsWriteAppendOverhead = len(fsWriteAppendTail) + 4*fsWritePathMax

// fsWritePayloadMax is the most CONTENT one exec may carry.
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
// The argv element is the payload plus fsWriteAppendOverhead, and execve counts
// the trailing NUL:
//
//	base64Max = maxArgStrLen - 1 - fsWriteAppendOverhead     (the -1 is the NUL)
//	content   = floor(base64Max / 4) × 3                     (4 base64 chars per 3 bytes)
//
// # What the cost is, accepted deliberately
//
// fsWriteMaxEntry stays 64 MiB, so a 64 MiB entry becomes ~683 exec round trips
// instead of ~22. That is the price of a route that works, and
// TestFsWriteAYearOfChunksStaysBounded pins the count so it cannot silently grow
// by another factor. TestFsWritePayloadChunksCoverOneEntry still pins that this
// bound DIVIDES fsWriteMaxEntry — it no longer bounds what the route accepts, it
// chunks.
const fsWritePayloadMax = (maxArgStrLen - 1 - fsWriteAppendOverhead) / 4 * 3

// fsWriteChunkCount is how many chunks of fsWritePayloadMax a file of size bytes
// needs. The last chunk carries the remainder, so it is the minimum count: N-1
// chunks do not cover size (TestFsWritePayloadChunksCoverOneEntry asserts both
// halves of that).
func fsWriteChunkCount(size int) int {
	if size <= 0 {
		return 0
	}
	return (size + fsWritePayloadMax - 1) / fsWritePayloadMax
}

// fsWriteChunkTmp is the staging path for one entry: fsWriteTmp plus a name
// derived from the ENTRY's full path, not from its base name alone.
//
// fsWriteChunkTmp("/a/x") and fsWriteChunkTmp("/b/x") must differ, or two
// archives writing the same base name concurrently would interleave their chunks
// into one staging file and the rename would install the mix. The encoding is hex
// of the path, so it is a single [0-9a-f] word a single-quoted shell word can
// never misinterpret, and it still lives in /tmp — the container's own
// filesystem, so the final rename cannot be EXDEV.
func fsWriteChunkTmp(entry string) string {
	return fsWriteTmp + "/.aiboxd-write-" + hex.EncodeToString([]byte(entry))
}

// fileWriteCommands builds the execs that install f inside the container, and
// returns the staging path they all address.
//
// # The shape
//
//  1. sh -c 'mkdir -p -- <parent> && : > <staging>'
//  2. sh -c "printf %s <b64 chunk k> | base64 -d >> <staging>"      (per chunk)
//  3. sh -c 'chmod -- <mode> <staging> && mv -f -- <staging> <target>'
//
// The staging file is opened with `: >`, TRUNCATING any leftover from an earlier
// interrupted attempt, which is what makes a retry start clean; every chunk is
// APPENDED; and the install is the single statement pair that makes the target
// exist.
//
// # Why the target is never partially written
//
// Only step 3 creates or replaces the target, and it does so with `mv -f`, a
// rename(2) within one filesystem (/tmp and any absolute target are on the
// container's own rootfs). rename is atomic: a concurrent reader sees the old
// inode or the complete new one, never a prefix. An interruption after any chunk
// leaves bytes at the STAGING path and NOTHING at the target — the caller gets a
// 409, and the target still holds whatever it held before (or does not exist).
// The staging file is removed best-effort on failure so a refused write does not
// litter /tmp, but its removal is not what protects the target.
//
// # Why not `cat` on stdin
//
// The obvious mechanism — `sh -c 'cat > <path>'` with the bytes on stdin — is
// NOT built, because ports.Agent.Exec carries no stdin: Command has Path, Args,
// Env and Dir only (ports/agent.go:9-15), and the one stdin-shaped surface,
// ports.StdinWriter, is keyed by an ExecID belonging to a separate streaming
// route. Whether a process started by Exec can even be addressed by an exec id
// this handler mints is unverified, so a delivery built on it would rest on a
// channel nothing in this repo has proven.
//
// # Why base64 in argv
//
// The bytes travel as a base64 element of argv. Direct hex was rejected on size:
// at 2 bytes of text per byte it would halve the content one MAX_ARG_STRLEN argv
// element can carry against base64's 4/3 — and MAX_ARG_STRLEN, not the ttrpc
// frame, is now the bound (see fsWritePayloadMax). base64 is also the only
// encoding here whose output alphabet ([A-Za-z0-9+/=]) is a subset of what a
// single-quoted shell word can never misinterpret, and each chunk is encoded
// independently so a chunk is self-contained.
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
// An entry over fsWriteMaxEntry is refused here as well as in readTarGz, so a
// caller that reached this function by another path cannot deliver a file past
// the decompression bound. That refusal is the ONLY size refusal left on this
// path: the payload bound no longer rejects, it chunks.
func fileWriteCommands(f ports.GuestFile) ([]ports.Command, string, error) {
	base := path.Base(f.Path)
	if base == "." || base == "/" || base == ".." || strings.ContainsRune(base, 0) {
		return nil, "", errUnwritableName
	}
	if len(f.Content) > fsWriteMaxEntry {
		return nil, "", fmt.Errorf("%w: file %q is %d bytes, more than the %d this endpoint "+
			"accepts per entry", errFSWriteTooLarge, f.Path, len(f.Content), int64(fsWriteMaxEntry))
	}

	tmp := fsWriteChunkTmp(f.Path)
	quotedTmp := shellQuote(tmp)
	quotedPath := shellQuote(f.Path)

	cmds := make([]ports.Command, 0, fsWriteChunkCount(len(f.Content))+2)
	cmds = append(cmds, shScript(
		"mkdir -p -- "+shellQuote(path.Dir(f.Path))+
			" && : > "+quotedTmp))

	for off := 0; off < len(f.Content); off += fsWritePayloadMax {
		end := off + fsWritePayloadMax
		if end > len(f.Content) {
			end = len(f.Content)
		}
		cmds = append(cmds, shScript(
			"printf %s "+shellQuote(base64.StdEncoding.EncodeToString(f.Content[off:end]))+
				" | base64 -d >> "+quotedTmp))
	}

	cmds = append(cmds, shScript(
		"chmod -- "+fmt.Sprintf("%04o", f.Mode&0o7777)+" "+quotedTmp+
			" && mv -f -- "+quotedTmp+" "+quotedPath))

	return cmds, tmp, nil
}

// shScript wraps one statement in the `sh -c … --` argv the agent runs. The
// trailing `--` is argv[0] for the script, so nothing depends on $0.
func shScript(script string) ports.Command {
	return ports.Command{Path: "sh", Args: []string{"-c", script, "--"}}
}

// shellQuote renders s as one single-quoted shell word. A single quote inside s
// is the one byte with meaning inside single quotes, and it is escaped by
// closing the quote, emitting a backslash-escaped one and reopening.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// deliverFiles writes every non-directory entry into the container, in tar
// order, through the same exec channel fs/read and fs/mkdir use.
//
// Directory entries are honoured by the `mkdir -p` in each file's first command,
// which is what makes an archive with no directory entries extract (the old
// CopyFile path created parents inside the agent, rpc.rs:2356-2373).
//
// A file is delivered by up to three kinds of exec (open, per-chunk append,
// install — see fileWriteCommands); an entry larger than ONE CHUNK is therefore
// chunked rather than refused, which is what keeps fsWriteMaxEntry's 64 MiB
// honest. One chunk is bounded by MAX_ARG_STRLEN, not by the ttrpc frame, so a
// 64 MiB entry is ~683 appends.
//
// It STOPS at the first guest refusal: entries before it are already in the
// container, which ports.FileWriter's contract stated rather than hid, and
// continuing would mean a failure reported after the archive was mostly written.
// A refusal MID-file leaves the target untouched (only the final rename installs
// it) and the staging file is removed best-effort.
func (s *Server) deliverFiles(r *http.Request, sessionID string, files []ports.GuestFile) error {
	for _, f := range files {
		if f.Dir {
			continue
		}
		cmds, tmp, err := fileWriteCommands(f)
		if err != nil {
			return err
		}
		for i, cmd := range cmds {
			res, err := s.execInGuest(r, sessionID, cmd)
			if err != nil {
				s.discardStaging(r, sessionID, tmp, i > 0)
				return err
			}
			if res.ExitCode != 0 {
				// The path resolved and was inside the sandbox, so a failure now
				// is the guest's own answer. 409 guest_command_failed, exactly as
				// fs/mkdir maps it, and never one of the SDK's resume codes.
				s.discardStaging(r, sessionID, tmp, true)
				return errorf(CodeGuestCommandFailed, "write %s in session %q: %v",
					tmp, sessionID, guestFailure(res))
			}
		}
	}
	return nil
}

// discardStaging removes a staging file left by an interrupted delivery.
//
// It is BEST-EFFORT and its result is deliberately ignored: the failure the
// caller is about to receive is the one that matters, and a cleanup failure must
// not replace it (the caller would then be told a 409 is a channel error). It
// also must never be the mechanism that protects the target — the target is
// protected by the single trailing rename, not by this.
func (s *Server) discardStaging(r *http.Request, sessionID, tmp string, wrote bool) {
	if !wrote {
		// Failures on the open exec wrote nothing to staging; a remove would be
		// a wasted exec on a path that does not exist.
		return
	}
	res, err := s.execInGuest(r, sessionID, shScript("rm -f -- "+shellQuote(tmp)))
	if err != nil || res.ExitCode != 0 {
		return
	}
}

// errUnwritableName reports an entry whose name the container cannot express.
var errUnwritableName = errors.New("entry name is not a path")

// pathEscapesBaseError names the entry that left the base. It is a distinct type
// so the handler can answer with a code of its own rather than folding a
// security refusal into a generic 400.
type pathEscapesBaseError struct {
	Entry string
}

func (e *pathEscapesBaseError) Error() string {
	return fmt.Sprintf("entry %q escapes the base directory", e.Entry)
}

// readTarGz decodes the archive and resolves every entry to an absolute guest
// path under base.
//
// A tar entry normally denotes a file or a directory. Anything else — a symlink,
// a hardlink, a device node — is refused rather than skipped: a skipped entry
// makes the response claim success for content that is not there, and the
// sandbox has no egress to fetch it another way.
func readTarGz(r io.Reader, base string) ([]ports.GuestFile, error) {
	gz, err := gzip.NewReader(io.LimitReader(r, fsWriteMaxBody))
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()

	// Every byte the tar layer consumes passes through counter, so the total is
	// measured on the DECOMPRESSED stream by construction: there is no second
	// path by which an entry's content can be read without being counted.
	counter := &decompressedCounter{r: gz, remaining: fsWriteMaxTotal}
	var out []ports.GuestFile
	tr := tar.NewReader(counter)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}

		// normalizePath can return "." for an entry naming the base itself;
		// the tar writer never emits it, and the base is the sandbox's own
		// directory, so there is nothing to create.
		name := path.Clean(h.Name)
		if name == "." || name == "/" {
			continue
		}

		abs, err := resolveUnderBase(base, name)
		if err != nil {
			return nil, err
		}

		switch h.Typeflag {
		case tar.TypeDir:
			out = append(out, ports.GuestFile{
				Path: abs,
				Mode: uint32(h.Mode) & 0o7777,
				Uid:  int32(h.Uid),
				Gid:  int32(h.Gid),
				Dir:  true,
			})
		case tar.TypeReg:
			// Bound the entry BEFORE allocating for it: the header's Size is
			// attacker-supplied, so a 1 TiB claim must be refused rather than
			// attempted. Then read through the total limit with a per-entry cap,
			// so neither a single huge entry nor many medium ones can exhaust
			// the heap.
			if h.Size > fsWriteMaxEntry {
				return nil, fmt.Errorf("%w: entry %q declares %d bytes, more than the %d this "+
					"endpoint accepts per entry", errFSWriteTooLarge, h.Name, h.Size, int64(fsWriteMaxEntry))
			}
			data, err := readBounded(tr, fsWriteMaxEntry)
			if err != nil {
				if errors.Is(err, errFSWriteTooLarge) {
					return nil, fmt.Errorf("%w: entry %q", err, h.Name)
				}
				return nil, err
			}
			out = append(out, ports.GuestFile{
				Path:    abs,
				Mode:    uint32(h.Mode) & 0o7777,
				Uid:     int32(h.Uid),
				Gid:     int32(h.Gid),
				Content: data,
			})
		default:
			return nil, fmt.Errorf("entry %q has unsupported tar type %q; only files and directories can be written", h.Name, h.Typeflag)
		}
	}
}

// decompressedCounter enforces fsWriteMaxTotal on the DECOMPRESSED stream.
//
// It sits between gzip and the tar reader, so it sees every decompressed byte
// in order — headers and file content alike — and refuses the archive once the
// running total would exceed the bound. Refusing in Read (rather than after the
// fact) is what makes the bound hold while memory is being allocated rather than
// after it already has been.
//
// tar.Reader propagates a Read error verbatim, so errFSWriteTooLarge reaches
// readTarGz's caller and is mapped to a 4xx.
type decompressedCounter struct {
	r         io.Reader
	remaining int
}

func (c *decompressedCounter) Read(p []byte) (int, error) {
	if c.remaining <= 0 {
		return 0, errFSWriteTooLarge
	}
	if len(p) > c.remaining {
		p = p[:c.remaining]
	}
	n, err := c.r.Read(p)
	c.remaining -= n
	return n, err
}

// readBounded is io.ReadAll with a hard cap: it returns errFSWriteTooLarge rather
// than growing past limit. It pre-sizes to the cap ONLY when the stream is
// shorter than that, so an undersized entry does not cost a full-limit
// allocation.
func readBounded(r io.Reader, limit int) ([]byte, error) {
	buf := bytes.NewBuffer(make([]byte, 0, 4096))
	written, err := io.Copy(buf, io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if written > int64(limit) {
		return nil, fmt.Errorf("%w: entry data exceeds %d bytes", errFSWriteTooLarge, int64(limit))
	}
	return buf.Bytes(), nil
}

// resolveUnderBase joins name onto base and refuses the result if it leaves base.
//
// Both the cleaned join AND the raw entry are checked. The join alone is not
// enough: Go's path.Join collapses "a/../../b" to "../b", so a single check on
// the join would catch that, but an entry that starts with "/" replaces the base
// entirely and a join check alone would then only prove the result is absolute.
func resolveUnderBase(base, name string) (string, error) {
	if path.IsAbs(name) {
		// A leading slash would make path.Join discard base.
		return "", &pathEscapesBaseError{Entry: name}
	}
	// Clean the base and make it end in "/" so the prefix test is a plain
	// string comparison. The trailing slash is what makes base "/" work: its
	// cleaned form is "/", already slash-terminated, while for any other base
	// the separator has to be added or "…/projection" would match "…/project".
	cleanBase := path.Clean(base)
	prefix := cleanBase
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	joined := path.Join(cleanBase, name)
	if !strings.HasPrefix(joined, prefix) {
		return "", &pathEscapesBaseError{Entry: name}
	}
	return joined, nil
}

// sessionLookup resolves {sessionID} to a sandbox id, or returns the error the
// client should receive.
//
// It is commandLookup: the strict parse, the epoch check and the state table. The
// fs routes serve files through a guest call, so they must refuse a sandbox the
// command route would refuse — a stopped one is the 410 resume signal, not a
// silent write into a VM that is gone.
func (s *Server) sessionLookup(p Params) (sandboxID, sessionID string, err error) {
	return s.commandLookup(p)
}

// fsWriteError maps a use case or channel error to the client-facing one, with
// the same status reasoning as commandError.
func fsWriteError(err error, sessionID string) error {
	switch {
	case errors.Is(err, app.ErrSandboxStopped):
		return errorf(CodeSandboxStopped,
			"session %q: the sandbox is stopped and cannot receive files", sessionID)
	case errors.Is(err, domain.ErrSandboxNotFound):
		return errorf(CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
	case errors.Is(err, domain.ErrNotReady):
		return errorf(CodeSandboxNotReady, "session %q: %v", sessionID, err)
	default:
		return errorf(CodeInternal, "write files in session %q: %v", sessionID, err)
	}
}

// emptyResponse is the fs/write success body: `{}`.
//
// The SDK parses it with EmptyResponse = z.object({}) (validators.js:164). A
// struct with no fields marshals to "{}" and, unlike `map[string]any{}`, cannot
// acquire a field later without a visible edit.
type emptyResponse struct{}
