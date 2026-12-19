package httpapi

import (
	"fmt"
	"net/http"
	"path"
	"strings"

	"aiboxd/internal/ports"
)

// The filesystem read and mkdir routes: POST .../fs/read and POST .../fs/mkdir.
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
// fs/write now joins them rather than using CopyFile (handlers_fs.go). Adding a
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
func (s *Server) handleFsMkdir(w http.ResponseWriter, r *http.Request, p Params) error {
	if s.fs == nil {
		return errorf(CodeNotImplemented, "POST %s is registered but no guest file system is wired", r.URL.Path)
	}
	req, sessionID, err := s.fsRequest(r, p)
	if err != nil {
		return err
	}
	resolved, err := resolveGuestPath(req.Path, req.Cwd)
	if err != nil {
		return err
	}

	res, err := s.execInGuest(r, sessionID,
		ports.Command{Path: "mkdir", Args: []string{"-p", resolved}})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		// The path resolved and was inside the sandbox, so a failure now is the
		// guest's own answer about a path it will not create. A typed 4xx says
		// so without claiming the daemon broke; a 409/410/422 would invite the
		// SDK's withResume to retry it (sandbox.js:35-49).
		return errorf(CodeGuestCommandFailed, "mkdir -p %q in session %q: %v",
			resolved, sessionID, guestFailure(res))
	}
	writeJSON(w, http.StatusOK, emptyResponse{})
	return nil
}

// handleFsRead serves POST /v2/sandboxes/sessions/{sessionID}/fs/read.
//
// It answers the raw bytes with a content-type the SDK accepts
// (api-client.js:420-421), a 404 when the file is not there (:419), and an
// empty 200 for an empty file (:435-436).
func (s *Server) handleFsRead(w http.ResponseWriter, r *http.Request, p Params) error {
	if s.fs == nil {
		return errorf(CodeNotImplemented, "POST %s is registered but no guest file system is wired", r.URL.Path)
	}
	req, sessionID, err := s.fsRequest(r, p)
	if err != nil {
		return err
	}
	resolved, err := resolveGuestPath(req.Path, req.Cwd)
	if err != nil {
		return err
	}

	// Two commands, deliberately, and neither is cat alone:
	//
	//  1. `test -f <path>` distinguishes "not a readable file" (exit 1 for a
	//     missing path, 2 for an unreadable one) from cat's OWN nonzero exits,
	//     which can mean a broken fd or an I/O error rather than ENOENT. The
	//     SDK's 404 is specifically "the file is not there", and answering 404
	//     for a file that exists but could not be read would tell the client
	//     something false.
	//  2. `cat` emits the bytes. Its stdout is ExecResult.Stdout, a []byte
	//     (ports/agent.go:21), and the path is passed as an ARGV element rather
	//     than spliced into a shell command, so a file containing \x00, \xff or
	//     \xfe survives the round trip: nothing here decodes the bytes, and the
	//     wire body is written with a single Write. cat was chosen over a
	//     second port method (there is none available) and over base64 (which
	//     would add an encode/decode step that must itself be proven lossless).
	if res, err := s.execInGuest(r, sessionID,
		ports.Command{Path: "test", Args: []string{"-f", resolved}}); err != nil {
		return err
	} else if res.ExitCode != 0 {
		if res.ExitCode == 1 {
			// api-client.js:419: the SDK returns null for a 404, so this is the
			// designed path for a missing file.
			return errorf(CodeFileNotFound, "session %q: no such file %q", sessionID, resolved)
		}
		return errorf(CodeGuestCommandFailed, "inspect %q in session %q: %v",
			resolved, sessionID, guestFailure(res))
	}

	res, err := s.execInGuest(r, sessionID, ports.Command{Path: "cat", Args: []string{"--", resolved}})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return errorf(CodeGuestCommandFailed, "read %q in session %q: %v",
			resolved, sessionID, guestFailure(res))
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
	if len(res.Stdout) > 0 {
		_, _ = w.Write(res.Stdout)
	}
	return nil
}

// fsRequest decodes the body and resolves the session, in that order: a
// malformed body is the caller's error whether or not the sandbox exists, and
// decoding first keeps the lookup out of the path of an unparseable request.
func (s *Server) fsRequest(r *http.Request, p Params) (fsPathRequest, string, error) {
	var req fsPathRequest
	body := http.MaxBytesReader(nil, r.Body, fsRequestMaxBytes)
	if err := decodeJSON(body, &req); err != nil {
		return req, "", err
	}
	_, sessionID, err := s.sessionLookup(p)
	if err != nil {
		return req, "", err
	}
	if req.Path == "" {
		return req, "", errorf(CodeBadRequest, "path is required")
	}
	return req, sessionID, nil
}

// execInGuest runs one command in the session's guest, applying the same state
// rules as every other session route and mapping a channel failure the same
// way fs/write does.
//
// It is the single place a guest command is issued for the filesystem routes,
// so the epoch and state checks cannot drift between read and mkdir: both come
// from commandLookup, which is sessionForServing.
func (s *Server) execInGuest(r *http.Request, sessionID string, cmd ports.Command) (ports.ExecResult, error) {
	sandboxID, _, err := s.commandLookup(Params{"sessionID": sessionID})
	if err != nil {
		return ports.ExecResult{}, err
	}
	sb, err := s.repo.Get(sandboxID)
	if err != nil {
		return ports.ExecResult{}, fsWriteError(err, sessionID)
	}
	machine, err := s.machines.Get(sb.MachineRef())
	if err != nil {
		return ports.ExecResult{}, fsWriteError(err, sessionID)
	}
	res, err := s.fs.Exec(r.Context(), machine, cmd)
	if err != nil {
		return ports.ExecResult{}, fsWriteError(err, sessionID)
	}
	return res, nil
}

// guestFailure renders a non-zero exec result for an error message, preferring
// the guest's stderr and never dropping the exit code.
func guestFailure(res ports.ExecResult) string {
	msg := strings.TrimSpace(string(res.Stderr))
	if msg == "" {
		msg = "no output"
	}
	return fmt.Sprintf("exit %d: %s", res.ExitCode, msg)
}

// resolveGuestPath resolves {path, cwd} to one absolute guest path, refusing
// one that leaves the sandbox.
//
// # Resolution
//
// It follows normalizePath.js:19 exactly: an absolute path is normalized and
// used; a relative path is joined onto cwd. cwd must be absolute, because the
// SDK itself refuses to send anything else (normalizePath.js:17 throws
// "cwd dir must be absolute" before a request exists), so an absolute cwd is
// the only value that can arrive from this client.
//
// An ABSENT cwd is refused for a RELATIVE path only. The SDK's filesystem API
// passes just a path (filesystem.js:132 `{ path }`), so readFile and mkdir send
// cwd-less bodies; when that path is absolute normalizePath never consults cwd
// (normalizePath.js:19), so refusing it would reject the SDK's own documented
// call (conformance/driver.mjs:85). A RELATIVE path with no cwd has no meaning
// the SDK defines, and this backend will not invent one: fs/write takes the same
// stance for a missing x-cwd (handlers_fs.go:107-114). Both refusals are 400s
// and reach no guest.
//
// # Containment
//
// The sandbox's root IS the container root "/" (the guest agent's namespace is
// mounted there — the same fact that makes CopyFile to
// /run/kata-containers/rootfs+<path> address every container path). The rule is
// therefore, in this order:
//
//  1. The RAW join must not climb above "/". This is checked before Clean,
//     because Clean folds "/../../etc" to "/etc" — an ordinary absolute path
//     whose cleaned form proves nothing about the climb.
//  2. The cleaned path must still be absolute.
//  3. The cleaned path must not climb either (a no-op after 1, kept as a
//     belt-and-braces check on the value actually handed to the guest).
//
// Once resolved, the path is the guest path itself; no further join happens, and
// every command passes it as a separate argv element, so it cannot be
// re-interpreted by a shell.
//
// resolveUnderBase (handlers_fs.go:292-311) is not reused: its base is the
// caller's x-cwd and its input is a tar entry NAME that must stay relative to
// that base. Here the base is the fixed container root and the input is already
// one path, so copying it would apply a base that does not exist on this route.
func resolveGuestPath(p, cwd string) (string, error) {
	var raw, cleaned string
	switch {
	case path.IsAbs(p):
		// normalizePath.js:19: an absolute path is normalized and used, and cwd
		// is never read — so a body with an absolute path and no cwd is exactly
		// what the SDK sends for `sandbox.readFile({path:"/tmp/hello.txt"})`
		// (conformance/driver.mjs:85).
		raw = p
		cleaned = path.Clean(p)
	case cwd == "":
		return "", errorf(CodeBadRequest,
			"cwd is required for a relative path: the SDK's filesystem calls send only a "+
				"path (filesystem.js:132), and this backend will not choose a directory the "+
				"caller did not name")
	case !path.IsAbs(cwd):
		return "", errorf(CodeBadRequest, "cwd must be an absolute path, got %q", cwd)
	default:
		// path.Join cleans as it joins (normalizePath.js:19 uses posix.join for
		// the relative case), so raw is the join WITHOUT a second clean step:
		// the climb is judged on what the caller asked for, not on what Clean
		// made of it.
		cleaned = path.Join(cwd, p)
		raw = strings.TrimSuffix(cwd, "/") + "/" + p
	}

	// The climb test runs on the RAW join, before Clean can fold it: Clean
	// turns "/../../etc" and "/vercel/../../etc" into "/etc", which is a
	// perfectly ordinary absolute path — so checking the cleaned form alone
	// would accept a path that climbed above "/" and hand the guest a command
	// the caller never legitimately named.
	if escapesRoot(raw) {
		return "", errorf(CodePathEscapesBase, "path %q escapes the sandbox root", p)
	}
	if !path.IsAbs(cleaned) {
		return "", errorf(CodePathEscapesBase, "path %q resolves to %q, which is outside the sandbox", p, cleaned)
	}
	if escapesRoot(cleaned) {
		return "", errorf(CodePathEscapesBase, "path %q escapes the sandbox root", p)
	}
	return cleaned, nil
}

// escapesRoot reports whether a "/"-separated path walks above the root.
//
// It tracks depth rather than trusting Clean: every ".." segment decrements,
// every other non-empty non-"." segment increments, and a ".." seen at depth 0
// is a climb out of "/". That is the one property the sandbox root has — it is
// the top of the tree the guest sees — so it is checked directly instead of
// being inferred from a prefix comparison against a base that is "/".
func escapesRoot(p string) bool {
	depth := 0
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			if depth == 0 {
				return true
			}
			depth--
		default:
			depth++
		}
	}
	return false
}
