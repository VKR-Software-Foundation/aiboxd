package tests

import (
	"aiboxd/internal/adapters/outbound/client"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// This file pins client.Logs and client.LogsRaw against the logs route: GET
// .../cmd/{cmdID}/logs answers 200 with Content-Type exactly application/x-ndjson
// (handlers/command_get.go:64) and a body of PURE {stream,data} records with no
// command record (handlers/command_get.go:46-75), because getLogsStream runs every
// line through a LogLine union the SDK rejects a command record in
// (api-client.js:543). A client that wrote the raw body would deliver the JSON
// envelope rather than the command's output; client.LogsRaw exists for a caller that
// wants the envelope, and client.Logs is the one a `logs` verb prints.

// logLine is one NDJSON record as the server writes it.
func logLine(stream, data string) string {
	b := `{"stream":"` + stream + `","data":` + quoteJSON(data) + `}` + "\n"
	return b
}

// quoteJSON is a tiny helper so the fixtures stay readable; it does not have to be
// general because the test data is ASCII control-free.
func quoteJSON(s string) string {
	r := strings.NewReplacer(`"`, `\"`, `\`, `\\`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}

// logsBody is a three-record replay: stdout, stderr, stdout, in that order.
func logsBody() string {
	return logLine("stdout", "one\n") + logLine("stderr", "two\n") + logLine("stdout", "three\n")
}

// TestLogsSplitsRecordsToTheirWritersAndKeepsOrder pins the whole job: the
// {stream,data} data is written to the matching writer, and the ORDER within each
// stream is the wire order.
//
// MUTATION: write the raw body to stdout → red, because the writers then hold
// JSON. Write every record to stdout → red on the stderr assertion.
func TestLogsSplitsRecordsToTheirWritersAndKeepsOrder(t *testing.T) {
	var gotPath, gotAccept, gotMethod string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotAccept = r.URL.Path, r.Method, r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, logsBody())
	})

	var stdout, stderr bytes.Buffer
	if err := c.Logs(context.Background(), "sess_sb-7", "cmd_1", &stdout, &stderr); err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if gotMethod != http.MethodGet || gotPath != "/v2/sandboxes/sessions/sess_sb-7/cmd/cmd_1/logs" {
		t.Errorf("Logs sent %s %s, want GET .../cmd/cmd_1/logs", gotMethod, gotPath)
	}
	if !strings.Contains(gotAccept, "application/x-ndjson") {
		t.Errorf("Logs sent Accept %q, want it to include application/x-ndjson", gotAccept)
	}
	if got, want := stdout.String(), "one\nthree\n"; got != want {
		t.Errorf("stdout = %q, want %q: stdout records, in wire order", got, want)
	}
	if got, want := stderr.String(), "two\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

// TestLogsRejectsAnUnknownStream is the typo guard: a stream field the server does
// not send means this client would be guessing where a byte goes, so it says so.
//
// MUTATION: default unknown streams to stdout → red, because nothing is returned.
func TestLogsRejectsAnUnknownStream(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, logLine("console", "x")+"\n")
	})

	err := c.Logs(context.Background(), "sess_sb-7", "cmd_1", io.Discard, io.Discard)
	if err == nil {
		t.Fatal("an unknown stream was written somewhere rather than reported")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "console") {
		t.Errorf("the error does not name the unknown stream: %v", err)
	}
}

// TestLogsOnAnEmptyBodySucceeds is the empty-command case: no output means no
// records, and a body that is empty is not a malformed one.
//
// MUTATION: fail on EOF before a record → red.
func TestLogsOnAnEmptyBodySucceeds(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
	})

	var stdout, stderr bytes.Buffer
	if err := c.Logs(context.Background(), "sess_sb-7", "cmd_1", &stdout, &stderr); err != nil {
		t.Fatalf("Logs on an empty body: %v", err)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("an empty replay wrote %q / %q", stdout.String(), stderr.String())
	}
}

// TestLogsSurfaces404 keeps a missing command a *client.Error with the daemon's code, so
// a caller can tell command_not_found from an unreachable daemon.
//
// MUTATION: return the bare status → red on Code.
func TestLogsSurfaces404(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"command_not_found","message":"command \"cmd_1\" not found"}}`)
	})

	err := c.Logs(context.Background(), "sess_sb-7", "cmd_1", io.Discard, io.Discard)
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("the 404 is %T (%v), not a *client.Error", err, err)
	}
	if apiErr.Code != "command_not_found" {
		t.Errorf("Error.Code = %q, want command_not_found", apiErr.Code)
	}
}

// TestLogsRawCopiesTheBodyVerbatim is the recovery form: the caller wants the
// records themselves — the same bytes the server wrote — to re-parse or store.
//
// MUTATION: route raw through client.Logs → red, because the JSON envelope is stripped.
func TestLogsRawCopiesTheBodyVerbatim(t *testing.T) {
	body := logsBody()
	var gotAccept string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, body)
	})

	var out bytes.Buffer
	if err := c.LogsRaw(context.Background(), "sess_sb-7", "cmd_1", &out); err != nil {
		t.Fatalf("LogsRaw: %v", err)
	}
	if got, want := out.String(), body; got != want {
		t.Errorf("LogsRaw wrote %q, want the body %q", got, want)
	}
	if !strings.Contains(gotAccept, "application/x-ndjson") {
		t.Errorf("LogsRaw sent Accept %q, want application/x-ndjson", gotAccept)
	}
}

// TestLogsRawSurfaces404 is the same non-2xx rule on the raw path.
//
// MUTATION: write the error body into the writer → red, because err is nil.
func TestLogsRawSurfaces404(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"command_not_found","message":"not found"}}`)
	})

	var out bytes.Buffer
	err := c.LogsRaw(context.Background(), "sess_sb-7", "cmd_1", &out)
	if err == nil {
		t.Fatalf("a 404 was written as a success: %q", out.String())
	}
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "command_not_found" {
		t.Fatalf("LogsRaw error = %v (code %q), want command_not_found", err, codeOf(err))
	}
	if out.Len() != 0 {
		t.Errorf("LogsRaw wrote %q for a refused request", out.String())
	}
}
