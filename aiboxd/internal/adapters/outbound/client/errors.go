package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// errNoDaemonAddress is what every verb returns when the caller never supplied a
// base address. It is a named value so the message cannot vary between paths.
var errNoDaemonAddress = errors.New("no daemon address")

// errorEnvelope is the daemon's one error body: nested under "error". A flat
// {code,message} would decode as empty and lose both.
type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// errorEntry is the {code,message} object two places on the wire carry: the
// daemon's terminal stream record (the SDK's LogError.data) and the older
// {"error":{...}} envelope's body. It is used through a pointer so an absent key
// decodes to nil rather than the zero struct, or every log line's string data
// would be "an error".
type errorEntry struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error is a failure the daemon reported, or one this client inferred from a
// status it could not read a body from.
//
// Code is the daemon's stable string (such as "sandbox_capacity_exhausted"),
// which is what a caller branches on and what a CLI prints. It is never "": a
// non-envelope body makes it "http_<status>", so an operator always has
// something to match on and never mistakes "no code" for "success".
type Error struct {
	// Status is the HTTP status the daemon answered with.
	Status int
	// Code is the daemon's error code, or "http_<status>" when the body was not
	// the daemon's envelope at all.
	Code string
	// Message is the daemon's message, or a description of the unreadable body.
	Message string
}

// Error renders as `code: message` so a CLI can print it directly.
func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is lets errors.Is(err, &Error{Code: "sandbox_not_found"}) match on the CODE
// alone. It exists so callers — and this package's own verbs — can single out one
// refusal without importing the status mapping. Matching by code rather than by a
// predicate per code keeps the daemon's vocabulary in exactly one place.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok {
		return false
	}
	return t.Code != "" && t.Code == e.Code
}

// Codes this client itself can recognise. Only the ones a VERB acts on are
// named: the rest are reported through Error.Code unchanged, which is the whole
// design — the daemon owns the vocabulary.
const (
	// CodeUnauthorized is what a request with the wrong (or no accepted)
	// credential gets. The CLI wraps this one with the chain it tried.
	CodeUnauthorized = "unauthorized"
	// CodeSandboxNotFound is the 404 for an unknown sandbox name.
	CodeSandboxNotFound = "sandbox_not_found"
	// CodeSandboxStopped is the 410 the session routes answer for a sandbox whose
	// guest is gone. It is the SDK's withResume signal, and the one code `exec`
	// auto-resumes on — see the CLI's resumeIfStopped.
	CodeSandboxStopped = "sandbox_stopped"
	// CodeCommandNotFinished is the 409 the finish marker answers while the
	// command still runs. It is the one code the poll loop RETRIES.
	CodeCommandNotFinished = "command_not_finished"
	// CodeSnapshotNotFound is the 410 a snapshot-scoped route answers for a
	// missing or already-deleted snapshot. It shares its STATUS with
	// CodeSandboxStopped, which is why a caller must branch on the code: reading
	// the 410 alone would tell an operator to resume a snapshot.
	CodeSnapshotNotFound = "snapshot_not_found"
)

// readAPIError turns a non-2xx response into *Error, preferring the daemon's own
// code and message and falling back to the status when the body is not the
// envelope.
func readAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err == nil && env.Error.Code != "" {
		return &Error{Status: resp.StatusCode, Code: env.Error.Code, Message: env.Error.Message}
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = resp.Status
	}
	return &Error{Status: resp.StatusCode, Code: fmt.Sprintf("http_%d", resp.StatusCode), Message: msg}
}
