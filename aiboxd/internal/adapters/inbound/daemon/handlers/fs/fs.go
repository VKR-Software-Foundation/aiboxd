package fs

import (
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/guestfs"
	"aiboxd/internal/domain/sandbox"

	"errors"
	"net/http"
	"path"
)

// The filesystem write route: POST .../fs/write.
//
// # What lives here and what lives in guestfs
//
// The RULES — the gzip'd tar decode and its size bounds, the path-escape refusal,
// the chunked install that never leaves a partial target — are internal/domain/guestfs's
// (model/write_plan.go, model/paths.go, model/limits.go). This file checks the
// request's own shape (x-cwd present and absolute), decodes the archive through
// that package, maps its typed refusals to wire codes, and renders the response.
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
// # The compressed-bound is NOT the daemon's protection
//
// lint-ignore: the caps are guestfs.MaxBody, MaxTotal and MaxEntry. The compressed
// body is bounded only as a sanity cap on the bytes this handler pulls off the
// socket; gzip's ratio is unbounded, so the bound that actually protects the heap
// is applied while DECOMPRESSING (guestfs.ReadTarGz). The daemon previously read
// each entry with an unbounded io.ReadAll from the gzip reader and could be
// OOM-killed by one request, taking every sandbox with it.

// handleFsWrite serves POST /v2/sandboxes/sessions/{sessionID}/fs/write.
//
// The order is: the typed 501 guard when no guest channel is wired, the x-cwd
// presence and absolute-path checks, the session lookup, and only then the
// archive decode. Resolving the session first refuses an unknown or stopped
// session with 404/410 without pulling or decompressing attacker-controlled
// input; leaving the request body unread is fine for net/http, which closes it
// when the handler returns.
//
// It decodes the gzip'd tar, resolves every entry against x-cwd, refuses the
// whole archive if ANY entry escapes that base, and only then writes the entries
// through the guest file channel in tar order.
//
// Refusing the whole archive before writing anything is deliberate: a traversal
// that is detected after the legitimate entries were written has already made a
// partial change to the guest, and the caller has no way to distinguish that
// from a complete one.
func (s Deps) handleFsWrite(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.FsService == nil || s.Fs == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "POST %s is registered but no guest file system is wired", r.URL.Path)
	}

	base := r.Header.Get("x-cwd")
	if base == "" {
		// The SDK always sends extractDir (write-file-archive.js). A request
		// without it is not one this backend invents a base for; falling back
		// to the session cwd would silently place files somewhere the caller
		// never named.
		return httpx.Errorf(httpx.CodeBadRequest, "x-cwd header is required")
	}
	if !path.IsAbs(base) {
		return httpx.Errorf(httpx.CodeBadRequest, "x-cwd must be an absolute path, got %q", base)
	}

	_, sessionID, err := shared.SessionLookup(s.Repo, p)
	if err != nil {
		return err
	}

	files, err := guestfs.ReadTarGz(r.Body, base)
	if err != nil {
		var escape *guestfs.PathEscapesBaseError
		if errors.As(err, &escape) {
			return httpx.Errorf(httpx.CodePathEscapesBase, "%s escapes the base %q", escape.Entry, base)
		}
		// A typed 400, not a 500: the archive is the caller's to fix, and a 500
		// would invite a retry of the same bomb. It also must not be a
		// 409/410/422 — the SDK's withResume retries those. guestfs.ErrTooLarge
		// takes this path like any other malformed archive; it exists as a
		// sentinel so the message names WHICH bound was exceeded.
		return httpx.Errorf(httpx.CodeBadRequest, "invalid tar.gz body: %v", err)
	}
	if len(files) == 0 {
		// An empty archive is a successful no-op for a session that can be
		// served: the SDK is happy with {} and the guest did not need to
		// change. The lookup above still runs first so a stopped or nonexistent
		// session answers 410/404 rather than a silent 200.
		httpx.WriteJSON(w, http.StatusOK, emptyResponse{})
		return nil
	}

	if err := s.deliverFiles(r, sessionID, files); err != nil {
		// The only size refusal left on this path is an entry over
		// guestfs.MaxEntry, and it is the archive's fault: a typed 400, and not a
		// 500 that invites a retry. An entry over ONE payload chunk is not
		// refused here — guestfs.FileWriteCommands chunks it through
		// guestfs.ChunkCount execs, staged under /tmp and installed by a single
		// rename.
		if errors.Is(err, guestfs.ErrTooLarge) {
			return httpx.Errorf(httpx.CodeBadRequest, "invalid tar.gz body: %v", err)
		}
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, emptyResponse{})
	return nil
}

// deliverFiles writes every entry into the container, in tar order, through the
// same exec channel fs/read and fs/mkdir use (fs_read_mkdir.go).
//
// Explicit directory entries are delivered too: guestfs.FileWriteCommands
// returns one mkdir/chmod command for a directory (with no staging file), so a
// directory-only archive creates its directories instead of being dropped.
// Files still carry `mkdir -p` in their first command, which is what makes an
// archive with no directory entries extract.
//
// A file is delivered by up to three kinds of exec (open, per-chunk append,
// install — see guestfs.FileWriteCommands); an entry larger than ONE CHUNK is
// therefore chunked rather than refused, which is what keeps guestfs.MaxEntry's
// 64 MiB honest. One chunk is bounded by MAX_ARG_STRLEN, not by the ttrpc frame,
// so a 64 MiB entry is ~685 appends.
//
// It STOPS at the first guest refusal: entries before it are already in the
// container, and continuing would mean a failure reported after the archive was
// mostly written. A refusal MID-file leaves the target untouched (only the final
// rename installs it) and the staging file is removed best-effort.
func (s Deps) deliverFiles(r *http.Request, sessionID string, files []guestfs.GuestFile) error {
	for _, f := range files {
		cmds, tmp, err := s.FsService.FileWriteCommands(f)
		if err != nil {
			return err
		}
		for _, cmd := range cmds {
			res, err := s.execInGuest(r, sessionID, commandFromGuestfs(cmd))
			if err != nil {
				s.discardStaging(r, sessionID, tmp)
				return err
			}
			if res.ExitCode != 0 {
				// The path resolved and was inside the sandbox, so a failure now
				// is the guest's own answer. 409 guest_command_failed, exactly as
				// fs/mkdir maps it, and never one of the SDK's resume codes.
				s.discardStaging(r, sessionID, tmp)
				target := tmp
				if target == "" {
					target = f.Path
				}
				return httpx.Errorf(httpx.CodeGuestCommandFailed, "write %s in session %q: %s",
					target, sessionID, guestfs.GuestFailureText(guestfs.ExecResult{
						ExitCode: int(res.ExitCode), Stderr: res.Stderr}))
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
func (s Deps) discardStaging(r *http.Request, sessionID, tmp string) {
	if tmp == "" {
		// A directory entry has no staging file (tmp is ""), so there is
		// nothing to remove.
		return
	}
	// Cleanup is attempted even when the error was on the open exec: a
	// transport failure can surface after the guest already ran
	// `mkdir -p && : > tmp`, so the staging file may exist. A directory entry
	// has no staging path and returns above.
	res, err := s.execInGuest(r, sessionID, commandFromGuestfs(guestfs.ShScript("rm -f -- "+guestfs.ShellQuote(tmp))))
	if err != nil || res.ExitCode != 0 {
		return
	}
}

// fsWriteError maps a use case or channel error to the client-facing one, with
// the same status reasoning as commandError.
//
// The three states that answer a request losing its race — Stopping,
// Snapshotting, and a Stopped-or-Failed sandbox with no disk to resume — and a
// vanished machine handle go through shared.RaceError, so fs cannot drift from
// command and stop about the same condition.
//
// An error that is ALREADY an *httpx.APIError is returned unchanged. This mapper
// runs twice on one failure: guestExec maps the channel error, guestfs hands that
// value back out of Mkdir/ReadFile, and the handler maps the result again. Without
// this arm the second pass wrapped the first pass's code in a CodeInternal.
func fsWriteError(err error, sessionID string) error {
	var apiErr *httpx.APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	switch {
	case errors.Is(err, sandbox.ErrSandboxStopped):
		return httpx.Errorf(httpx.CodeSandboxStopped,
			"session %q: the sandbox is stopped and cannot receive files", sessionID)
	case errors.Is(err, sandbox.ErrSandboxNotFound):
		return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
	case errors.Is(err, sandbox.ErrNotReady):
		return httpx.Errorf(httpx.CodeSandboxNotReady, "session %q: %v", sessionID, err)
	}
	if raced := shared.RaceError(err, "write files in session", sessionID); raced != nil {
		return raced
	}
	return httpx.Errorf(httpx.CodeInternal, "write files in session %q: %v", sessionID, err)
}

// emptyResponse is the fs/write success body: `{}`.
//
// The SDK parses it with EmptyResponse = z.object({}) (validators.js:164). A
// struct with no fields marshals to "{}" and, unlike `map[string]any{}`, cannot
// acquire a field later without a visible edit.
type emptyResponse struct{}
