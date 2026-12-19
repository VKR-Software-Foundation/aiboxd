package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"aiboxd/internal/app"
	"aiboxd/internal/domain"
)

// APIError is the one error body this API emits.
//
// The shape is not invented: it is what the pinned SDK parses. In
// conformance/node_modules/@vercel/sandbox/dist/api-client/base-client.js:103
// the SDK declares
//
//	const ErrorResponseBody = z.object({ error: z.object({ message: z.string() }) })
//
// and base-client.js:109-112 lifts error.message into APIError.message, which
// is what a caller sees in `Status code 404 is not ok: <message>`. The
// envelope must therefore be NESTED under "error"; a flat {code,message} body
// is read as "no message" and "no code".
//
// Code is optional there but is what the SDK actually branches on, so every
// error we emit carries one:
//
//	sandbox.js:42     410 + error.code == "snapshot_not_found"
//	sandbox.js:45,48  422 + error.code == "sandbox_stopping" / "sandbox_snapshotting"
//	pipe-stdin.js:95  400 + error.code == "command_stdin_unavailable"
//
// Those four strings are the SDK's resume/retry control signals and are
// deliberately NOT emitted here: we serve no snapshot, so promising one would
// send Sandbox.withResume into a retry that cannot succeed.
type APIError struct {
	Err ErrorBody `json:"error"`
}

// ErrorBody is the inner object. message is required by the SDK's validator,
// so it is emitted even when empty-meaning ("unsupported"). Never use
// omitempty on message: a body without it fails ErrorResponseBody.safeParse and
// the client loses the reason.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error implements the error interface so an APIError can flow as a value.
func (e *APIError) Error() string { return e.Err.Code + ": " + e.Err.Message }

// DisagreementError reports that a handler answered for a pattern that is not
// the route it is registered as. It is a programming error, not a client one,
// but it still has to leave through the envelope: the dispatcher proves that
// the route it registered is the route the handler was given.
type DisagreementError struct {
	Pattern    string
	Registered string
	Request    string
}

func (e *DisagreementError) Error() string {
	return fmt.Sprintf("route %s %s handled as %s %s", e.Registered, e.Pattern, e.Request, e.Pattern)
}

// Error codes. Each is a stable string a client or a test can match on.
//
// The sandbox/session codes are this backend's own; they exist so a client (and
// this package's tests) can tell WHICH refusal it received.
//
// The SDK's withResume (sandbox.js:35-49,649-660) treats three strings as
// resume/retry signals — sandbox_stopped (410), sandbox_stopping and
// sandbox_snapshotting (422) — and snapshot_not_found shares the 410. Resume
// now exists, so those strings ARE emitted, by design: the older rule that
// forbade them (because there was nothing to resume) is reversed. The invariant
// that survives is scoping, not absence: a 410/422 carries one of those codes
// and nothing else (TestResumeSignalsAreScoped), sandbox_stopped is the resume
// signal on sandbox routes, and snapshot_not_found appears only on the
// snapshot-scoped routes withResume does not wrap.
const (
	CodeNotFound         = "not_found"
	CodeNotImplemented   = "not_implemented"
	CodeBadRequest       = "bad_request"
	CodeMethodNotAllowed = "method_not_allowed"
	CodeInternal         = "internal_error"

	// CodeSandboxNotFound is the 404 for an unknown sandbox NAME. The SDK's
	// Sandbox.getOrCreate treats 404 as "create one" (sandbox.js:557-564), so
	// this is the designed path for a name that has never existed.
	CodeSandboxNotFound = "sandbox_not_found"
	// CodeSandboxStopped is the 410 for a sandbox whose guest is gone: the
	// resume signal. It is 410 and not 409 because the SDK's withResume catches
	// exactly this (sandbox.js:35-36,649-660) and boots a new epoch. The
	// distinguisher is that 410 MEANS "resume me", while 409
	// sandbox_not_resumable means this sandbox's rootfs was discarded and
	// retrying cannot help.
	CodeSandboxStopped = "sandbox_stopped"
	// CodeSandboxStopping is the 422 for a sandbox whose stop is in flight: the
	// same signal as sandbox_stopping in the SDK (sandbox.js:44-49), which
	// retries rather than surfacing an error.
	CodeSandboxStopping = "sandbox_stopping"
	// CodeSandboxSnapshotting is the 422 for a sandbox capturing its writable
	// rootfs, the step between Stopping and Stopped. A resume that arrives
	// while it runs must wait for the capture to finish (sandbox.js:44-49).
	CodeSandboxSnapshotting = "sandbox_snapshotting"
	// CodeSnapshotNotFound is the 410 for a snapshot-scoped route naming a
	// snapshot that is not there (create source snapshot, Snapshot.get/delete/
	// list). It is emitted ONLY on those routes, which are not wrapped by
	// withResume: on a sandbox route it would claim a snapshot was lost when
	// the truth is that the sandbox is stopped, and sandbox_stopped is the code
	// for that.
	CodeSnapshotNotFound = "snapshot_not_found"
	// CodeSandboxNotResumable is the 409 for an explicit resume=true on a
	// sandbox that is stopped and has no preserved writable rootfs. Resume is
	// implemented now, so this is no longer "we cannot resume at all": it is
	// "this particular sandbox was stopped before its rootfs was kept", which
	// retrying cannot fix and withResume must not loop on.
	CodeSandboxNotResumable = "sandbox_not_resumable"
	// CodeSandboxNotReady is the 409 for a command aimed at a sandbox that still
	// exists but has no usable guest (booting, stopping, snapshotting, failed).
	// It is separate from sandbox_stopped because the client's next move is
	// different: wait, or give up — and it is 409 rather than 422 because
	// withResume does not retry it.
	CodeSandboxNotReady = "sandbox_not_ready"
	// CodeCommandNotFinished is the 409 for GET .../cmd/{id}?wait=true on a
	// command that is still running. The SDK's validator requires a NUMBER exit
	// code at that path (validators.js:163), so answering null would be rejected;
	// a 409 says "not yet" without lying.
	CodeCommandNotFinished = "command_not_finished"
	// CodeUnsupportedParameter is the 400 for a parameter we accept in the
	// schema but cannot honour (persistent). Failing at the call that asks for
	// the guarantee beats failing silently later.
	CodeUnsupportedParameter = "unsupported_parameter"
	// CodeSandboxExists is the 409 for a create naming a sandbox that already
	// exists, where the caller asked for a specific one. 409 and not 404: the
	// SDK's getOrCreate reads 404 as "create one", so 404 here would be the
	// create signal for a name that is already taken.
	CodeSandboxExists = "sandbox_exists"
	// CodeCommandNotFound is the 404 for a command id the registry does not
	// hold. It is a 404 rather than a 501 because the client named a specific
	// command, not an unimplemented feature: it is the same class of error as
	// an unknown sandbox name.
	CodeCommandNotFound = "command_not_found"
	// CodePathEscapesBase is the 400 for an fs/write entry that would land
	// outside the x-cwd base. It is a named code rather than a generic
	// bad_request because a caller needs to tell "your archive tried to escape"
	// from "your archive was not a tar.gz": the first is a client bug to fix,
	// the second is often a transport problem.
	CodePathEscapesBase = "path_escapes_base"
	// CodeUnauthorized is the 401 for a request that did not present the
	// configured shared bearer token.
	//
	// It is a named code for the same reason as the others: a client needs to
	// tell "I am not authenticated" from "I asked for something that does not
	// exist". The message is deliberately the SAME for a missing credential, a
	// wrong scheme and a wrong token, and it carries no part of what was
	// presented (auth.go, errUnauthenticated).
	//
	// 401 is not one of the SDK's resume signals: withResume retries on 410 and
	// the two 422 codes only (sandbox.js:35-48), so this code cannot start a
	// retry loop (TestResumeSignalsAreScoped).
	CodeUnauthorized = "unauthorized"
	// CodeFileNotFound is the 404 for an fs/read of a path the guest does not
	// have.
	//
	// It is a distinct code from CodeSandboxNotFound because the two answer
	// different client mistakes. The SDK branches on the STATUS here — a 404
	// from this route becomes `null` (api-client.js:419), so the status alone
	// is what the pinned client acts on — but a client reading error.code must
	// not be told the SANDBOX is missing when the sandbox was just created and
	// answered: the file is missing.
	CodeFileNotFound = "file_not_found"
	// CodeGuestCommandFailed is the 409 for an in-guest command the filesystem
	// routes issued (mkdir, cat, test) whose exit code was non-zero for a reason
	// other than "the file is not there". The path resolved and was inside the
	// sandbox; the guest refused.
	//
	// 409 rather than 500: the guest's answer is a RESULT of this request, not a
	// failure of the daemon, and a 500 would invite `with-retry` to retry it. It
	// is not one of the resume codes (sandbox.js:35-49), so withResume leaves it
	// alone (TestResumeSignalsAreScoped).
	CodeGuestCommandFailed = "guest_command_failed"
	// CodeCommandStdinUnavailable is the 400 for stdin that can never be
	// delivered: the command has finished, its stdin was closed, or a partial
	// write left a hole a resend cannot fill.
	//
	// THE EXACT PAIR IS THE CONTRACT. utils/pipe-stdin.js:93-97 is
	//
	//	return error.response.status === 404 ||
	//	  (error.response.status === 400 && code === "command_stdin_unavailable");
	//
	// and that predicate is what makes the SDK treat this as "the pipe is closed"
	// — it stops piping instead of retrying. It is NOT a resume code: nothing in
	// sandbox.js:35-49 matches it, and it must not be moved onto 409/410/422,
	// where the client would keep writing to a dead pipe.
	//
	// 400 and not 404: a 404 here is ALSO "no longer accepted" to the SDK
	// (pipe-stdin.js:96), but it would collide with command_not_found, and a
	// client reading error.code must be able to tell "unknown command" from
	// "this command's stdin is done".
	CodeCommandStdinUnavailable = "command_stdin_unavailable"

	// CodeSandboxCapacityExhausted is the 503 for a create that would exceed the
	// operator's -max-sandboxes limit. The use case refuses it before any
	// provisioning (app.ErrAtCapacity), so nothing was booted and nothing must be
	// compensated.
	//
	// # 503, AND WHAT WAS VERIFIED ABOUT THE RETRY LAYERS
	//
	// This status is a considered trade, not an accident, and the reasoning
	// differs from the first specification of it. Verified against the pinned
	// @vercel/sandbox dist:
	//
	//   - withRetry (api-client/base-client.js:49) retries 429 and EVERY 5xx
	//     (with-retry.js:34-51: `status >= 500 && status < 600`), and not 4xx
	//     otherwise. Sandbox.create goes through it (api-client.js:169-198 ->
	//     base-client.js:55-71), and createSandbox passes no `retry` override, so
	//     the default {minTimeout: 400, retries: 2, factor: 2} (with-retry.js:19-23)
	//     applies: a 503 here means THREE POSTs of the create, not one.
	//   - withResume (sandbox.js:649-660) is a DIFFERENT layer with a different
	//     signal set: 410, and 422 carrying sandbox_stopping or sandbox_snapshotting
	//     (sandbox.js:35-48). It is not what retries a create.
	//
	// So the honest statement is: 503 IS retried, by a bounded transport layer,
	// and it is chosen anyway because (a) it is the only status whose MEANING is
	// "valid request, cannot be served now, may succeed later" — 409 would mean
	// "this sandbox already exists" (the SDK's own Sandbox.getOrCreate path reads
	// 404 as create-me, not 409) and 429 would engage the Retry-After branch; (b)
	// the retries are bounded, and each POST either boots one sandbox or is
	// refused, so the amplification is three cheap refusals, not three VMs; (c) the
	// SDK surfaces the LAST response (with-retry.js:67-75), so the client receives
	// this code and message rather than an exhaustion. The cost is recorded here
	// so it is a decision and not a later surprise.
	CodeSandboxCapacityExhausted = "sandbox_capacity_exhausted"
)

// App sentinels are mapped here, on the DISPATCHER, so a sentinel can only ever
// reach a client as the code and status the resume contract assigns it — a
// handler that forgets to translate gets the right envelope, not a 500.

// writeError is the ONLY way an error reaches a client. Handlers return an
// error and the dispatcher calls this, so no handler can invent a second
// shape.
func writeError(w http.ResponseWriter, err error) {
	status, body := errorStatus(err)
	writeJSON(w, status, body)
}

// errorStatus maps an error to its HTTP status and envelope. A nil error is a
// server bug; it is rendered as a 500 rather than panicking mid-response.
func errorStatus(err error) (int, *APIError) {
	var (
		apiErr   *APIError
		disagree *DisagreementError
	)
	switch {
	case err == nil:
		return http.StatusInternalServerError, &APIError{ErrorBody{CodeInternal, "no error was supplied"}}
	case errors.As(err, &apiErr):
		return statusForCode(apiErr.Err.Code), apiErr
	case errors.Is(err, app.ErrSandboxStopping):
		// A sentinel that reached the dispatcher unmapped: render the code and
		// status the resume contract assigns it rather than a 500. The handler
		// that should have translated it is still responsible for the message,
		// but a missed translation must not become "server bug".
		return http.StatusUnprocessableEntity, &APIError{ErrorBody{CodeSandboxStopping, err.Error()}}
	case errors.Is(err, app.ErrSandboxSnapshotting):
		return http.StatusUnprocessableEntity, &APIError{ErrorBody{CodeSandboxSnapshotting, err.Error()}}
	case errors.Is(err, app.ErrSandboxFailed):
		// The teardown that moved it there did not finish. 409, not 500: the
		// daemon is fine and the sandbox is addressable — a stop of it retries the
		// cleanup.
		return http.StatusConflict, &APIError{ErrorBody{CodeSandboxNotReady, err.Error()}}
	case errors.Is(err, app.ErrSnapshotNotFound):
		return http.StatusGone, &APIError{ErrorBody{CodeSnapshotNotFound, err.Error()}}
	case errors.Is(err, app.ErrSandboxNotResumable):
		return http.StatusConflict, &APIError{ErrorBody{CodeSandboxNotResumable, err.Error()}}
	case errors.Is(err, domain.ErrMachineNotFound):
		// The aggregate says Ready while its handle is gone: a wiring fault, and
		// a conflict the client can wait out or repair. 409 and not 422: not one
		// of the SDK's retry signals, and a 500 would invite a retry of a
		// condition only the daemon can clear.
		return http.StatusConflict, &APIError{ErrorBody{CodeSandboxNotReady, err.Error()}}
	case errors.Is(err, app.ErrSandboxExists):
		return http.StatusConflict, &APIError{ErrorBody{CodeSandboxExists, err.Error()}}
	case errors.As(err, &disagree):
		return http.StatusInternalServerError, &APIError{ErrorBody{CodeInternal, disagree.Error()}}
	default:
		return http.StatusInternalServerError, &APIError{ErrorBody{CodeInternal, err.Error()}}
	}
}

// statusForCode is the single place a code acquires an HTTP status, so the two
// cannot drift. Codes that the SDK treats as control signals carry a status
// here, which keeps the mapping auditable in one screen.
//
// # 410 and 422 ARE the resume contract
//
// 410 sandbox_stopped is the resume contract: a client answers it with GET
// ?resume=true, which boots a new epoch. snapshot_not_found is the same 410 on
// the snapshot-scoped routes (create source snapshot, Snapshot.get/delete/list),
// which withResume does not wrap. 422 carries the two "try again in a moment"
// codes (sandbox_stopping, sandbox_snapshotting).
//
// Everything else that means "this sandbox cannot serve you" is 409, including
// sandbox_not_resumable (the rootfs was discarded, so a resume would fail the
// same way): withResume does NOT retry 409, so those are answers, not signals.
func statusForCode(code string) int {
	switch code {
	case CodeNotFound, CodeSandboxNotFound, CodeCommandNotFound, CodeFileNotFound:
		return http.StatusNotFound
	case CodeNotImplemented:
		return http.StatusNotImplemented
	case CodeBadRequest, CodeUnknownImage, CodeUnsupportedImageArch,
		CodeInvalidImage, CodeUnsupportedParameter, CodePathEscapesBase,
		// 400 is REQUIRED here, not chosen: pipe-stdin.js:93-97 matches
		// (400, command_stdin_unavailable) and nothing else.
		CodeCommandStdinUnavailable:
		return http.StatusBadRequest
	case CodeMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case CodeUnauthorized:
		// 401, not 403: the request carried no credential this server accepts,
		// and the remedy is to present one. It is the only code that maps here.
		return http.StatusUnauthorized
	case CodeSandboxStopped, CodeSnapshotNotFound:
		// 410: the SDK's isSandboxStoppedError / snapshot-not-found signal
		// (sandbox.js:42,45). On a sandbox route it says "resume me"; on a
		// snapshot route it says "that snapshot is gone" and nothing retries.
		return http.StatusGone
	case CodeSandboxStopping, CodeSandboxSnapshotting:
		// 422: the SDK's two transient signals (sandbox.js:47-48), retried.
		return http.StatusUnprocessableEntity
	case CodeSandboxNotResumable, CodeSandboxNotReady, CodeSandboxExists, CodeCommandNotFinished,
		CodeGuestCommandFailed:
		return http.StatusConflict
	case CodeSandboxCapacityExhausted:
		// 503, the one status meaning "valid request, cannot be served now". It
		// is in withRetry's 5xx set (with-retry.js:47), which is a known and
		// bounded cost — see the code's own comment for the verification and the
		// reasoning.
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// errorf builds an APIError with a formatted message.
func errorf(code, format string, args ...any) *APIError {
	return &APIError{ErrorBody{Code: code, Message: fmt.Sprintf(format, args...)}}
}

// writeJSON is the response helper: it sets the JSON content type the SDK
// expects (capture.jsonl:2 headers) and writes the body with a single Write so
// the status and the body cannot be split across a failed encode.
//
// An encode failure after the status is written cannot be turned into an error
// body, so it is dropped: there is no response left to correct. DTOs marshal
// only strings, numbers and pointers, so this is not reachable in practice.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":{"code":"internal_error","message":"encode failed"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
