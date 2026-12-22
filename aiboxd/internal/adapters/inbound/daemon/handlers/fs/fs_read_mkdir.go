package fs

import (
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/guestfs"

	"context"
	"errors"
	"net/http"
	"path"
)

// The filesystem read and mkdir routes: POST .../fs/read and POST .../fs/mkdir.
//
// # What lives here and what lives in guestfs
//
// The RULES — that mkdir is idempotent, that a missing file and an unreadable one
// are different answers, that the bytes come back undecoded, and that a path may
// not leave the sandbox root — are internal/domain/guestfs's (usecase/service.go,
// model/mkdir.go, model/paths.go). This file resolves the session, decodes the
// body, supplies the exec seam, and renders the status each refusal maps to.
//
// # The wire shape, from the SDK rather than from taste
//
// Both routes take the same body — `{path, cwd}` (api-client.js:341-344 for
// mkDir, :413-416 for readFile) — and both resolve `path` by
// normalizePath.js:19:
//
//	isAbsolute(path) ? normalize(path) : join(cwd, path)
//
// with cwd required to be absolute by the SDK itself (normalizePath.js:17). The
// two routes differ in their RESPONSES, and the difference is decisive:
//
//   - mkdir is parsed as EmptyResponse = z.object({}) (api-client.js:339,
//     validators.js:164), i.e. success body exactly `{}`.
//   - read is NOT parsed as JSON at all. api-client.js:419 returns null for a
//     404, :420-421 THROWS unless content-type includes application/octet-stream,
//     :435-436 returns null for a null body, and the body itself is the raw
//     file bytes. So a success is octet-stream + bytes, an empty file is a legal
//     empty 200, and a missing file is a 404.
//
// # Why there is no ReadFile/Mkdir port
//
// The kata protocol has no RPC that reads a file or creates a directory:
// agent_ttrpc.pb.go exposes CopyFile (write-only, and rooted in the GUEST's
// shared dir, so not usable from a container) and the exec/process calls. Both
// routes are therefore served through the exec path, which is the mechanism a
// live run already proved: `sh -c 'cat <path>'` returned a file's exact bytes.
// fs/write joins them rather than using CopyFile (fs.go). Adding a
// second port method to express one exec would put the command construction in an
// adapter and leave the containment and resolution rules here anyway.

// fsPathRequest is the {path, cwd} body both routes take.
//
// Cwd is a plain string because "absent" and "empty" are the same on this wire:
// the SDK sends the property only when the caller set it (api-client.js:343-344,
// :415-416 — JSON.stringify drops undefined), and an empty string is not an
// absolute path, so it is refused by exactly the check that refuses a bad one.
type fsPathRequest struct {
	Path string `json:"path"`
	Cwd  string `json:"cwd"`
}

// fsRequestMaxBytes bounds the request body. The body is two short strings, so
// anything larger is not a request this endpoint serves; the bound keeps a
// client from making the daemon buffer an arbitrarily large body to decode a
// struct that cannot hold it.
const fsRequestMaxBytes = 64 << 10

// handleFsMkdir serves POST /v2/sandboxes/sessions/{sessionID}/fs/mkdir.
//
// The guest command is `mkdir -p <path>`. -p is the contract, not a
// convenience: the SDK's mkDir is used for a directory that may already exist, and
// an EEXIST failure would turn a successful request into an error
// (TestMkdirIsIdempotentOnAnExistingDirectory).
func (s Deps) handleFsMkdir(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.FsService == nil || s.Fs == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "POST %s is registered but no guest file system is wired", r.URL.Path)
	}
	req, sessionID, err := s.fsRequest(r, p)
	if err != nil {
		return err
	}
	resolved, err := resolveGuestPath(req.Path, req.Cwd)
	if err != nil {
		return err
	}

	if err := s.FsService.Mkdir(s.guestExec(r, sessionID), resolved); err != nil {
		var gf *guestfs.GuestFailure
		switch {
		case errors.As(err, &gf):
			// The path resolved and was inside the sandbox, so a failure now is
			// the guest's own answer about a path it will not create. A typed 4xx
			// says so without claiming the daemon broke; a 409/410/422 would
			// invite the SDK's withResume to retry it (sandbox.js:35-49).
			return httpx.Errorf(httpx.CodeGuestCommandFailed, "%s in session %q", gf.Error(), sessionID)
		default:
			return fsWriteError(err, sessionID)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, emptyResponse{})
	return nil
}

// handleFsRead serves POST /v2/sandboxes/sessions/{sessionID}/fs/read.
//
// It answers the raw bytes with a content-type the SDK accepts
// (api-client.js:420-421), a 404 when the file is not there (:419), and an
// empty 200 for an empty file (:435-436). Which command produces those answers,
// and why a probe precedes the cat, is guestfs.ReadFile's.
func (s Deps) handleFsRead(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.FsService == nil || s.Fs == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "POST %s is registered but no guest file system is wired", r.URL.Path)
	}
	req, sessionID, err := s.fsRequest(r, p)
	if err != nil {
		return err
	}
	resolved, err := resolveGuestPath(req.Path, req.Cwd)
	if err != nil {
		return err
	}

	content, err := s.FsService.ReadFile(s.guestExec(r, sessionID), resolved)
	if err != nil {
		var gf *guestfs.GuestFailure
		switch {
		case errors.Is(err, guestfs.ErrNotFound):
			// api-client.js:419: the SDK returns null for a 404, so this is the
			// designed path for a missing file.
			return httpx.Errorf(httpx.CodeFileNotFound, "session %q: no such file %q", sessionID, resolved)
		case errors.As(err, &gf):
			return httpx.Errorf(httpx.CodeGuestCommandFailed, "%s in session %q", gf.Error(), sessionID)
		default:
			return fsWriteError(err, sessionID)
		}
	}

	h := w.Header()
	// The SDK checks `contentType.includes("application/octet-stream")`
	// (api-client.js:421), so the exact spelling below only has to contain it.
	// application/octet-stream is the value the captured exchange shows for
	// this route (capture.jsonl:10).
	h.Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	// An empty file writes nothing and is still a 200 with an empty body: the
	// SDK takes a null body as null (api-client.js:435), which is the same
	// answer as an empty file.
	if len(content) > 0 {
		_, _ = w.Write(content)
	}
	return nil
}

// fsRequest resolves the session and decodes the body, in that order: an
// unknown or stopped session answers 404/410 before the request body is read,
// so a state refusal never depends on decoding caller input. The body stays
// bounded by fsRequestMaxBytes, and a malformed body on an active session is
// still the caller's 400.
func (s Deps) fsRequest(r *http.Request, p httpx.Params) (fsPathRequest, string, error) {
	var req fsPathRequest
	_, sessionID, err := shared.SessionLookup(s.Repo, p)
	if err != nil {
		return req, "", err
	}
	body := http.MaxBytesReader(nil, r.Body, fsRequestMaxBytes)
	if err := httpx.DecodeJSON(body, &req); err != nil {
		return req, "", err
	}
	if req.Path == "" {
		return req, "", httpx.Errorf(httpx.CodeBadRequest, "path is required")
	}
	return req, sessionID, nil
}

// guestExec adapts the server's guest channel to guestfs's exec seam.
//
// It is the single place a guest command is issued for the filesystem routes, so
// the epoch and state checks cannot drift between read and mkdir: both come from
// shared.SessionLookup, which is shared.SessionForServing. The context is the
// REQUEST's, so a client hang-up stops the guest call — the same rule the routes
// had before the rules moved out.
func (s Deps) guestExec(r *http.Request, sessionID string) guestfs.ExecFunc {
	return func(cmd guestfs.Command) (guestfs.ExecResult, error) {
		sandboxID, _, err := shared.SessionLookup(s.Repo, httpx.Params{"sessionID": sessionID})
		if err != nil {
			return guestfs.ExecResult{}, err
		}
		sb, err := s.Repo.Get(sandboxID)
		if err != nil {
			return guestfs.ExecResult{}, fsWriteError(err, sessionID)
		}
		machine, err := s.Machines.Get(sb.MachineRef())
		if err != nil {
			return guestfs.ExecResult{}, fsWriteError(err, sessionID)
		}
		res, err := s.Fs.Exec(r.Context(), machine, commandFromGuestfs(cmd))
		if err != nil {
			return guestfs.ExecResult{}, fsWriteError(err, sessionID)
		}
		return guestfs.ExecResult{ExitCode: int(res.ExitCode), Stderr: res.Stderr, Stdout: res.Stdout}, nil
	}
}

// execInGuest runs one command in the session's guest through the same adapter
// seam guestExec builds, with the CALLER's context. It exists for the routes
// that still issue their commands here (fs/write's chunked delivery).
func (s Deps) execInGuest(r *http.Request, sessionID string, cmd command.Command) (command.ExecResult, error) {
	return s.execInGuestContext(r.Context(), sessionID, cmd)
}

// execInGuestContext is execInGuest for a caller that has only a context.
func (s Deps) execInGuestContext(ctx context.Context, sessionID string, cmd command.Command) (command.ExecResult, error) {
	sandboxID, _, err := shared.SessionLookup(s.Repo, httpx.Params{"sessionID": sessionID})
	if err != nil {
		return command.ExecResult{}, err
	}
	sb, err := s.Repo.Get(sandboxID)
	if err != nil {
		return command.ExecResult{}, fsWriteError(err, sessionID)
	}
	machine, err := s.Machines.Get(sb.MachineRef())
	if err != nil {
		return command.ExecResult{}, fsWriteError(err, sessionID)
	}
	res, err := s.Fs.Exec(ctx, machine, cmd)
	if err != nil {
		return command.ExecResult{}, fsWriteError(err, sessionID)
	}
	return res, nil
}

// commandFromGuestfs converts the slice's plain command into the one the guest
// channel speaks. The conversion is one loop, which is the price of the slice not
// importing the command package.
func commandFromGuestfs(cmd guestfs.Command) command.Command {
	args := make([]string, len(cmd.Args))
	copy(args, cmd.Args)
	return command.Command{Path: cmd.Path, Args: args}
}

// guestFailure renders a non-zero exec result for an error message, preferring
// the guest's stderr and never dropping the exit code.
func guestFailure(res command.ExecResult) string {
	return guestfs.GuestFailureText(guestfs.ExecResult{ExitCode: int(res.ExitCode), Stderr: res.Stderr})
}

// resolveGuestPath resolves {path, cwd} to one absolute guest path, refusing one
// that leaves the sandbox.
//
// The rule is internal/domain/guestfs's (model/paths.go, ResolveGuestPath); this function only
// maps its typed refusals to the wire codes. Both refusals are 400s and reach no
// guest.
func resolveGuestPath(p, cwd string) (string, error) {
	resolved, err := guestfs.ResolveGuestPath(p, cwd)
	if err == nil {
		return resolved, nil
	}
	var escapes *guestfs.PathEscapesBaseError
	switch {
	case errors.As(err, &escapes):
		// ResolveGuestPath reports every escape as *PathEscapesBaseError, whose
		// only exported field is Entry (the caller's path). An absolute path
		// that climbs above "/" escapes the root itself; a relative path that
		// resolves outside does so through cwd.
		if path.IsAbs(escapes.Entry) {
			return "", httpx.Errorf(httpx.CodePathEscapesBase, "path %q escapes the sandbox root", escapes.Entry)
		}
		return "", httpx.Errorf(httpx.CodePathEscapesBase, "path %q resolves outside the sandbox", escapes.Entry)
	case errors.Is(err, guestfs.ErrCwdRequired):
		return "", httpx.Errorf(httpx.CodeBadRequest,
			"cwd is required for a relative path: the SDK's filesystem calls send only a "+
				"path (filesystem.js:132), and this backend will not choose a directory the "+
				"caller did not name")
	case errors.Is(err, guestfs.ErrBadPath):
		return "", httpx.Errorf(httpx.CodeBadRequest, "cwd must be an absolute path, got %q", cwd)
	default:
		return "", httpx.Errorf(httpx.CodeBadRequest, "%v", err)
	}
}
