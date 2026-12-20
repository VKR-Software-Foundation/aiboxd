// Package httpx is the adapter's HTTP plumbing: the dispatcher's handler
// signature, the error envelope and its code/status table, the JSON response
// helper, the shared-token gate and the strict request decoder.
//
// # Why it is a package of its own
//
// The root daemon package owns the Server, the route table and the composition
// seam; the handler subpackage owns what a route does. Both need the envelope
// and the decoder, and neither may import the other's or the root's package
// (tests/imports_test.go enforces the closed allow-lists). This package is the
// floor they share: it imports no aiboxd package at all.
//
// # What a handler is
//
// HandlerFunc is the one signature every route is served by. A handler returns
// an error and the dispatcher renders it through WriteError, which is what makes
// "one envelope" structural rather than a convention.
package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"net/http"
)

// HandlerFunc is what every route in the table is served by. A handler returns
// an error and the dispatcher renders it through WriteError. Handlers do not
// touch the response writer's error path themselves, which is what makes "one
// envelope" enforceable rather than a convention.
type HandlerFunc func(w http.ResponseWriter, r *http.Request, p Params) error

// Params carries the matched path parameters. A name absent from the pattern is
// absent from the map, so a handler that needs {name} can tell the difference
// between "" and not-this-route.
type Params map[string]string

// Name returns the function's name and whether it is a method (and so whether
// its declaration has a receiver to omit when the body is scanned).
//
// It exists for the constant-time credential audit in the root package's
// white-box tests: that audit locates a named function's body in a source
// directory and walks it, and both halves of that (find the declaration, skip
// the receiver) are properties of the signature being scanned.
func Name(fn *ast.FuncDecl) (string, bool) {
	if fn == nil || fn.Name == nil {
		return "", false
	}
	return fn.Name.Name, fn.Recv != nil
}

// APIError is the one error body this API emits.
//
// The shape is not invented: it is what the pinned SDK parses. In
// conformance/node_modules/@vercel/sandbox/dist/api-client/base-client.js:103
// the SDK declares
//
//	const ErrorResponseBody = z.object({ error: z.object({ message: z.string() }) })
//
// and base-client.js:109-112 lifts error.message into APIError.message, which is
// what a caller sees in `Status code 404 is not ok: <message>`. The envelope must
// therefore be NESTED under "error"; a flat {code,message} body would be read as
// "no message" and "no code".
//
// Code is optional there but is what the SDK actually branches on, so every
// error this adapter emits carries one:
//
//	sandbox.js:42     410 + error.code == "snapshot_not_found"
//	sandbox.js:45,48  422 + error.code == "sandbox_stopping" / "sandbox_snapshotting"
//	pipe-stdin.js:95  400 + error.code == "command_stdin_unavailable"
//
// Those strings are the SDK's resume/retry control signals; the codes.go table
// records which of them this backend emits and on which routes.
type APIError struct {
	Err ErrorBody `json:"error"`
}

// ErrorBody is the inner object. message is required by the SDK's validator, so
// it is emitted even when empty-meaning ("unsupported"). Never use omitempty on
// message: a body without it fails ErrorResponseBody.safeParse and the client
// loses the reason.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error implements the error interface so an APIError can flow as a value.
func (e *APIError) Error() string { return e.Err.Code + ": " + e.Err.Message }

// DisagreementError reports that a handler answered for a pattern that is not
// the route it is registered as. It is a programming error, not a client one,
// but it still has to leave through the envelope: the dispatcher proves that the
// route it registered is the route the handler was given.
type DisagreementError struct {
	Pattern    string
	Registered string
	Request    string
}

// Error renders the disagreement naming both patterns.
func (e *DisagreementError) Error() string {
	return fmt.Sprintf("route %s %s handled as %s %s", e.Registered, e.Pattern, e.Request, e.Pattern)
}

// WriteError is the ONLY way an error reaches a client. Handlers return an
// error and the dispatcher calls this, so no handler can invent a second shape.
func WriteError(w http.ResponseWriter, err error) {
	status, body := ErrorStatus(err)
	WriteJSON(w, status, body)
}

// Errorf builds an APIError with a formatted message.
func Errorf(code, format string, args ...any) *APIError {
	return &APIError{ErrorBody{Code: code, Message: fmt.Sprintf(format, args...)}}
}

// WriteJSON is the response helper: it sets the JSON content type the SDK
// expects (capture.jsonl:2 headers) and writes the body with a single Write so
// the status and the body cannot be split across a failed encode.
//
// An encode failure after the status is written cannot be turned into an error
// body, so it is dropped: there is no response left to correct. DTOs marshal
// only strings, numbers and pointers, so this is not reachable in practice.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":{"code":"internal_error","message":"encode failed"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// DecodeJSON reads a request body into v, rejecting unknown fields.
//
// This is STRICTER than the real API and deliberately so. The real API ignores
// what it does not understand; here a field we do not implement would otherwise
// be silently dropped and the client would learn about it much later, when the
// sandbox behaves differently from what it asked for. The SDK only sends the
// fields it means (capture.jsonl:1,3,5,9,11,13), so a rejection is a signal
// that we are missing a parameter rather than that the client is wrong.
//
// An empty body is valid: POST .../stop sends content-length 0
// (capture.jsonl:21), which is not "no JSON" and must not be a 400.
//
// A body refused by the dispatcher's RequestBodyMaxBytes surfaces here as
// *http.MaxBytesError and is reported as the same bad_request a malformed body
// gets, so a caller sees one envelope for "the body was the problem".
func DecodeJSON(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		// A refused body is the caller's error, and this is the same envelope a
		// malformed one gets. The limit is quoted so the caller knows the bound.
		return Errorf(CodeBadRequest, "request body exceeds %d bytes", tooBig.Limit)
	}
	if err != nil {
		return Errorf(CodeBadRequest, "invalid request body: %v", err)
	}
	// A second JSON value in the body means the caller sent something we would
	// silently ignore.
	if dec.More() {
		return Errorf(CodeBadRequest, "request body has trailing data after the JSON object")
	}
	return nil
}
