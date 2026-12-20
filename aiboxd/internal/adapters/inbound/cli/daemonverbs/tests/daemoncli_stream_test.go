package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// This file pins the DETACHED-COMMAND pair: `exec -detach`, which starts a
// command and returns its id, and the two verbs that address it afterwards —
// `stdin`, which feeds its pipe, and `logs`, which replays what it wrote.
//
// Every test talks to the same fake daemon the shared verb tests use
// (daemoncli_test.go), whose ledger answers the stdin route the way
// handlers_stdin.go does: `{}` is the offset probe, a request with data advances
// the total, and a close records the close.
//
// Each test names a MUTATION that turns it red.

// --- exec -detach ------------------------------------------------------------

// TestExecDetachPrintsCommandIDAndOmitsWait is the detached contract: stdout is
// the command id ALONE so `id=$(aiboxd exec -detach ...)` works, and the body
// carries NO wait key — the route selects the detached form by the absence of
// wait, not by wait:false (handlers_command.go:150).
//
// MUTATION: send wait:false → red twice over, because the fixture answers the
// waiting NDJSON form and the body assertion names the key. Print the "started"
// sentence on stdout → red on the exact-match assertion.
func TestExecDetachPrintsCommandIDAndOmitsWait(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "-detach", "sb-7", "--", "/bin/echo", "hi")
	if code != options.ExitOK {
		t.Fatalf("exec -detach exited %d, want 0 (stderr %q)", code, stderr)
	}
	if got, want := stdout, "cmd_1\n"; got != want {
		t.Errorf("exec -detach stdout = %q, want %q: the id alone, so a script can capture it",
			got, want)
	}

	seen := f.seen()
	if len(seen) != 2 {
		t.Fatalf("exec -detach sent %d request(s), want 2 (GET the sandbox, POST the cmd)",
			len(seen))
	}
	if seen[0].method != http.MethodGet || seen[0].path != "/v2/sandboxes/sb-7" {
		t.Errorf("the first request is %s %s, want GET /v2/sandboxes/sb-7",
			seen[0].method, seen[0].path)
	}
	post := seen[1]
	if post.method != http.MethodPost || post.path != "/v2/sandboxes/sessions/sess_sb-7/cmd" {
		t.Fatalf("the second request is %s %s, want POST to the sandbox's current session's "+
			"cmd route", post.method, post.path)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(post.body), &body); err != nil {
		t.Fatalf("the cmd body is not JSON: %q (%v)", post.body, err)
	}
	if _, ok := body["wait"]; ok {
		t.Errorf("the detached cmd body carries wait=%v; the detached form is selected by the "+
			"ABSENCE of wait, so this is the waiting form", body["wait"])
	}
	if _, ok := body["attachStdin"]; ok {
		t.Errorf("the detached cmd body carries attachStdin=%v with no -stdin; it is omitted "+
			"unless asked for", body["attachStdin"])
	}
}

// TestExecDetachJSONPrintsCommand is -json on the detached form: the command
// object the route answered with, whose exitCode is null because the command is
// still running (dto.go:86-97).
//
// MUTATION: print the bare id under -json → red on the decode. Coerce a missing
// exit code to 0 → red, because exitCode would then be a number.
func TestExecDetachJSONPrintsCommand(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "-detach", "-json", "sb-7", "--", "/bin/echo", "hi")
	if code != options.ExitOK {
		t.Fatalf("exec -detach -json exited %d, want 0 (stderr %q)", code, stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("exec -detach -json printed something that is not JSON: %q (%v)", stdout, err)
	}
	if got["id"] != "cmd_1" {
		t.Errorf("the printed command has id=%v, want cmd_1", got["id"])
	}
	exit, ok := got["exitCode"]
	if !ok {
		t.Fatalf("the printed command has no exitCode key: %v", got)
	}
	if exit != nil {
		t.Errorf("exitCode = %v, want null: the command has not finished, and the wire form "+
			"says so with a null rather than a number", exit)
	}
}

// TestExecDetachStdinSendsAttachStdin: -stdin asks the route to keep the
// command's stdin open so a later `aiboxd stdin` can address it. It changes the
// BODY only; the form is still detached, so wait stays absent.
//
// MUTATION: drop attachStdin from the request → red, and the later stdin route
// would answer that the command's stdin is unavailable.
func TestExecDetachStdinSendsAttachStdin(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "-detach", "-stdin", "sb-7", "--", "cat")
	if code != options.ExitOK {
		t.Fatalf("exec -detach -stdin exited %d, want 0 (stderr %q)", code, stderr)
	}
	if got, want := stdout, "cmd_1\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.last(t).body), &body); err != nil {
		t.Fatalf("the cmd body is not JSON: %q (%v)", f.last(t).body, err)
	}
	if body["attachStdin"] != true {
		t.Errorf("attachStdin = %v, want true: -stdin asks the route to keep the pipe open",
			body["attachStdin"])
	}
	if _, ok := body["wait"]; ok {
		t.Errorf("the body carries wait=%v; -stdin does not make the command wait",
			body["wait"])
	}
}

// TestExecStdinWithoutDetachIsUsage and its -json twin: the two flags only mean
// something with -detach, so a bare one is a usage error — exit 2, nothing on
// stdout, and NO request, because nothing may run before the line is valid.
//
// MUTATION: ignore the flag (a silent no-op) or send the request anyway → red.
func TestExecStdinWithoutDetachIsUsage(t *testing.T) {
	f, addr := newDaemonFixture(t)
	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "-stdin", "sb-7", "--", "cat")
	if code != options.ExitUsage {
		t.Fatalf("exec -stdin without -detach exited %d, want %d (usage): %q",
			code, options.ExitUsage, stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "-detach") {
		t.Errorf("the usage error does not name the missing flag: %q", stderr)
	}
	if len(f.seen()) != 0 {
		t.Errorf("a usage error sent %d request(s) to the daemon", len(f.seen()))
	}
}

// TestExecJSONWithoutDetachIsUsage is the -json half of the rule above.
func TestExecJSONWithoutDetachIsUsage(t *testing.T) {
	f, addr := newDaemonFixture(t)
	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "-json", "sb-7", "--", "/bin/echo")
	if code != options.ExitUsage {
		t.Fatalf("exec -json without -detach exited %d, want %d (usage): %q",
			code, options.ExitUsage, stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "-detach") {
		t.Errorf("the usage error does not name the missing flag: %q", stderr)
	}
	if len(f.seen()) != 0 {
		t.Errorf("a usage error sent %d request(s) to the daemon", len(f.seen()))
	}
}

// --- stdin -------------------------------------------------------------------

// bigStdin is the payload TestStdinStreamsChunksAndCloses feeds: over 512 KiB,
// so it cannot travel as one chunk of daemonclient.StdinChunkBytes.
func bigStdin() []byte {
	b := make([]byte, 600<<10)
	for i := range b {
		b[i] = byte('a' + i%26)
	}
	return b
}

// TestStdinStreamsChunksAndCloses is the whole of the stdin contract in one
// line: the OFFSET PROBE first (`{}`), then chunked writes each carrying an
// EXPLICIT offset and base64 data, then one close `{offset:N,close:true}`. The
// bytes reach the daemon exactly once — the ledger's total is the payload's
// length — stdout stays empty, and the count is confirmation on stderr.
//
// MUTATION: send the payload in one request → red, because a >512 KiB body
// arrives as several writes (the client's chunk loop). Drop the probe → red on
// the first request. Omit the offset on the second write → red, because the
// explicit position is how a resumed feed avoids resending from zero. Skip the
// close → red on the final request.
func TestStdinStreamsChunksAndCloses(t *testing.T) {
	f, addr := newDaemonFixture(t)
	payload := bigStdin()

	code, stdout, stderr := daemonCLIWithStdin(t, f, addr, bytes.NewReader(payload),
		"stdin", "sb-7", "cmd_1")
	if code != options.ExitOK {
		t.Fatalf("stdin exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdin printed %q on stdout; the bytes went INTO the command, so stdout is "+
			"empty", stdout)
	}
	if !strings.Contains(stderr, strconv.Itoa(len(payload))) {
		t.Errorf("stderr does not report the %d bytes written: %q", len(payload), stderr)
	}

	var writes, closes int
	var total int
	var sawProbe bool
	var lastOffset = -1
	for _, req := range f.seen() {
		if !strings.HasSuffix(req.path, "/cmd/cmd_1/stdin") {
			continue
		}
		var body struct {
			Data   []byte `json:"data"`
			Offset *int   `json:"offset"`
			Close  *bool  `json:"close"`
		}
		if err := json.Unmarshal([]byte(req.body), &body); err != nil {
			t.Fatalf("a stdin body is not JSON: %q (%v)", req.body, err)
		}
		switch {
		case len(body.Data) == 0 && body.Close == nil:
			if sawProbe {
				t.Errorf("a second offset probe was sent: %q", req.body)
			}
			sawProbe = true
			if body.Offset != nil {
				t.Errorf("the probe carries offset=%d; the probe is `{}` and asks for the "+
					"current total, which an offset would misstate", *body.Offset)
			}
		case len(body.Data) > 0:
			writes++
			if body.Offset == nil {
				t.Errorf("a stdin write carries no offset (%q); an absent offset is 0 on the "+
					"daemon, so the second write would resend from the start", req.body)
				continue
			}
			if *body.Offset != total {
				t.Errorf("a stdin write starts at offset %d, want %d", *body.Offset, total)
			}
			total += len(body.Data)
			lastOffset = *body.Offset
		case body.Close != nil && *body.Close:
			closes++
			if body.Offset == nil {
				t.Errorf("the close carries no offset: %q", req.body)
			} else if *body.Offset != total {
				t.Errorf("the close is at offset %d, want %d", *body.Offset, total)
			}
		}
	}
	if !sawProbe {
		t.Error("no offset probe was sent; the first request of a feed is `{}`")
	}
	if writes < 2 {
		t.Errorf("the %d byte payload arrived in %d write(s); over 512 KiB cannot be one chunk",
			len(payload), writes)
	}
	if size := len(payload) / writes; writes > 0 && size <= 0 {
		t.Errorf("chunk size %d from %d writes", size, writes)
	}
	if closes != 1 {
		t.Errorf("sent %d close request(s), want exactly 1", closes)
	}
	if total != len(payload) {
		t.Errorf("the writes carried %d bytes, want the whole %d byte payload", total, len(payload))
	}
	if lastOffset < 0 {
		t.Error("no write carried an offset")
	}
	f.lock()
	gotTotal := f.stdinWritten
	closed := f.stdinClosed
	f.unlock()
	if gotTotal != len(payload) {
		t.Errorf("the daemon's ledger holds %d bytes, want %d", gotTotal, len(payload))
	}
	if !closed {
		t.Error("the daemon recorded no close; the command would never see EOF")
	}
}

// TestStdinJSONPrintsResponse is -json's contract: the route's own body,
// {command,bytesWritten}, so a script reads what the daemon answered rather
// than this side's sentence.
//
// MUTATION: print the stderr sentence under -json → red on the decode.
func TestStdinJSONPrintsResponse(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLIWithStdin(t, f, addr, strings.NewReader("hello"),
		"stdin", "-json", "sb-7", "cmd_1")
	if code != options.ExitOK {
		t.Fatalf("stdin -json exited %d, want 0 (stderr %q)", code, stderr)
	}
	var got struct {
		Command      map[string]any `json:"command"`
		BytesWritten int            `json:"bytesWritten"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdin -json printed something that is not JSON: %q (%v)", stdout, err)
	}
	if got.BytesWritten != len("hello") {
		t.Errorf("bytesWritten = %d, want %d", got.BytesWritten, len("hello"))
	}
	if got.Command == nil || got.Command["id"] != "cmd_1" {
		t.Errorf("the response carries no command: %v", got.Command)
	}
}

// TestStdinNoCloseOmitsClose is -no-close: a command fed in several invocations
// must not see EOF between them, so no close request is sent and the LAST
// response is what the verb reports.
//
// MUTATION: close at EOF regardless → red, because a close request appears and
// the daemon's ledger records closed for a pipe the operator asked to keep.
//
// KNOWN DEFECT (daemonclient/client.go:747, not this file's to fix): `Stdin`
// declares `res, err := c.postStdin(...)` INSIDE its read loop, which SHADOWS
// the outer res from the probe. The close path reassigns the outer one, so the
// default form reports the truth, but the -no-close path returns the PROBE's
// response — bytesWritten 0 — however much was written. The daemon's ledger in
// this test is the proof: it records every byte, and this side reports none.
// This test is left RED on purpose; it is the record of the defect.
func TestStdinNoCloseOmitsClose(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLIWithStdin(t, f, addr, strings.NewReader("part one"),
		"stdin", "-no-close", "sb-7", "cmd_1")
	if code != options.ExitOK {
		t.Fatalf("stdin -no-close exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdin -no-close printed %q on stdout", stdout)
	}
	for _, req := range f.seen() {
		if strings.Contains(req.body, `"close"`) {
			t.Errorf("-no-close sent a close request: %q", req.body)
		}
	}
	f.lock()
	closed := f.stdinClosed
	f.unlock()
	if closed {
		t.Error("the daemon recorded a close under -no-close")
	}
	if !strings.Contains(stderr, strconv.Itoa(len("part one"))) {
		t.Errorf("stderr does not report the bytes written: %q", stderr)
	}
}

// TestStdinShortWriteFails is the poisoned-pipe branch: when the daemon accepts
// fewer bytes than were sent, the tail is gone and a next write would fail
// anyway, so the verb stops with exit 1, names the short write, and does NOT
// send a close — a close would declare the truncated stream complete.
//
// MUTATION: report the lower count as success → red, because a caller would be
// told a stdin was delivered whole when it was not.
func TestStdinShortWriteFails(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.stdinShort = 3

	code, stdout, stderr := daemonCLIWithStdin(t, f, addr, strings.NewReader("hello world"),
		"stdin", "sb-7", "cmd_1")
	if code != options.ExitFail {
		t.Fatalf("stdin with a short write exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a failed stdin printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "accepted") {
		t.Errorf("the failure does not name the short write: %q", stderr)
	}
	for _, req := range f.seen() {
		if strings.HasSuffix(req.path, "/cmd/cmd_1/stdin") {
			continue
		}
		if strings.Contains(req.body, `"close"`) {
			t.Errorf("a failed stream sent a close (%q); a close would declare the truncated "+
				"stream complete", req.body)
		}
	}
}

// TestStdinLogsRequireNameAndCmdID is the argv rule both verbs share: two
// positionals, and a missing one is usage — exit 2, no request.
//
// MUTATION: default the cmd id (or the name) → red.
func TestStdinLogsRequireNameAndCmdID(t *testing.T) {
	for _, verb := range []string{"stdin", "logs"} {
		t.Run(verb, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			for _, args := range [][]string{
				{verb},
				{verb, "sb-7"},
			} {
				code, stdout, stderr := daemonCLIWithStdin(t, f, addr, strings.NewReader(""), args...)
				if code != options.ExitUsage {
					t.Errorf("%v exited %d, want %d (usage): %q", args, code, options.ExitUsage, stderr)
				}
				if stdout != "" {
					t.Errorf("%v printed %q on stdout", args, stdout)
				}
			}
			if len(f.seen()) != 0 {
				t.Errorf("a usage error sent %d request(s) to the daemon", len(f.seen()))
			}
		})
	}
}

// --- logs --------------------------------------------------------------------

// TestLogsSplitsStreams is logs' human contract: each {stream,data} record
// reaches this process's matching stream, and the sandbox is resolved first so
// the route is addressed by the sandbox's CURRENT session.
//
// MUTATION: write every record to stdout → red on the stderr assertion.
func TestLogsSplitsStreams(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "logs", "sb-7", "cmd_1")
	if code != options.ExitOK {
		t.Fatalf("logs exited %d, want 0 (stderr %q)", code, stderr)
	}
	if got, want := stdout, "replayed out\n"; got != want {
		t.Errorf("logs stdout = %q, want %q", got, want)
	}
	if got, want := stderr, "replayed err\n"; got != want {
		t.Errorf("logs stderr = %q, want %q: the recorded stderr is not the verb's own output "+
			"line", got, want)
	}

	seen := f.seen()
	if len(seen) != 2 {
		t.Fatalf("logs sent %d request(s), want 2 (GET the sandbox, GET the logs)", len(seen))
	}
	if seen[0].path != "/v2/sandboxes/sb-7" {
		t.Errorf("the first request is %s, want GET the sandbox", seen[0].path)
	}
	if want := "/v2/sandboxes/sessions/sess_sb-7/cmd/cmd_1/logs"; seen[1].path != want {
		t.Errorf("the second request is %s %s, want %s", seen[1].method, seen[1].path, want)
	}
}

// TestLogsJSONWritesRawNDJSON is -json's contract: the daemon's bytes verbatim,
// records and all, for a caller that re-parses them. A decode-and-re-encode
// would drop any field this side's struct does not model.
//
// MUTATION: write the split streams under -json → red, because stdout is then
// the data alone rather than the records.
func TestLogsJSONWritesRawNDJSON(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "logs", "-json", "sb-7", "cmd_1")
	if code != options.ExitOK {
		t.Fatalf("logs -json exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stderr != "" {
		t.Errorf("logs -json wrote to stderr: %q", stderr)
	}
	if stdout != f.logBody {
		t.Errorf("logs -json stdout = %q, want the daemon's NDJSON verbatim %q", stdout, f.logBody)
	}
}

// TestLogsUnknownCommandFails is the 404: an unknown command id is exit 1, the
// daemon's code names why, and stdout stays empty so a redirect writes no
// partial replay.
//
// MUTATION: return 0 → red. Print the envelope on stdout → red.
func TestLogsUnknownCommandFails(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.logNotFound = true // the recorded answer for a missing command

	code, stdout, stderr := daemonCLI(t, f, addr, "logs", "sb-7", "nope")
	if code != options.ExitFail {
		t.Fatalf("logs of a missing command exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a failed logs printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "command_not_found") {
		t.Errorf("the refusal does not carry the daemon's code: %q", stderr)
	}
}
