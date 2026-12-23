package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// daemonFixture is the fake daemon the verb tests point the CLI at: one named
// sandbox for get/exec/stop, a two-item list, and a create that answers with a
// fresh name. It records what it was asked, so a test can assert the verb's
// request as well as its output.
type daemonFixture struct {
	t        *testing.T
	token    string
	mu       chan struct{} // a one-token mutex; see lock/unlock
	requests []recordedRequest

	// createName is what POST /v3/sandboxes answers with.
	createName string
	// listBody and getBody are the list and one-sandbox bodies. They are the
	// server's shapes (dto.go), written by hand so this test does not depend on
	// the adapter package's types.
	listBody string
	getBody  string
	// execPoll, when set, is called for every GET of the finish marker instead of
	// the default (which answers a finished exitCode 4).
	execPoll func(n int) (status int, body string)

	// # The detached-command pair and the filesystem routes
	//
	// stdinWritten is the fixture's stdin ledger: the running total the probe
	// reports and the writes advance. stdinShort, when set, is how many of a
	// write's bytes the route accepts instead of all of them, which is the
	// poisoned-pipe answer (handlers/stdin.go:119-125); the total becomes
	// stdinOffset+accepted so a test can drive the short-write branch.
	stdinWritten int
	stdinClosed  bool
	stdinShort   int
	// stdinWrites is how many requests carried data (the probe and the close do
	// not), so a test asserts that a >512 KiB body was sent in chunks rather than
	// as one write.
	stdinWrites int
	// logBody is GET .../cmd/{id}/logs's answer; logNotFound answers the 404
	// command_not_found instead (an empty body is a legitimate, empty replay).
	logBody     string
	logNotFound bool
	// missingPath is the fs/read path that answers 404 file_not_found.
	missingPath string
	// fsWriteError, when set, is the (status, code, message) fs/write answers
	// instead of the empty object.
	fsWriteError struct {
		status int
		code   string
		msg    string
	}
	// fsReadBody is the bytes fs/read answers with.
	fsReadBody string

	// # The resume hooks
	//
	// stoppedThenResumable makes GET ?resume=true answer the NEXT epoch
	// (resumedSessionID) instead of the current one, and reports resumed:true.
	resumeResumed bool
	// resumeError, when set, is the body GET ?resume=true answers INSTEAD of a
	// resume result (a refusal).
	resumeError func(w http.ResponseWriter)
	// refuseOldSession makes the OLD session's cmd route answer 410
	// sandbox_stopped, which is the signal exec auto-resumes on.
	refuseOldSession bool
	// refuseResumedSession makes even the resumed session's cmd route refuse,
	// which is a daemon defect the CLI must report rather than spin on.
	refuseResumedSession bool
	// cmdRefusal, when set, is the body the OLD cmd route answers instead of
	// running (a non-resume refusal).
	cmdRefusal func(w http.ResponseWriter)

	// stopBody is POST .../stop's answer. It defaults to the session-only body
	// the daemon answers today; a test about the snapshot fields replaces it.
	stopBody string

	// deleteBody is DELETE /v2/sandboxes/sb-7's answer, and deleteError, when
	// set, answers that route instead of the body.
	deleteBody  string
	deleteError func(w http.ResponseWriter)
}

// stoppedThenResumable scripts the fixture so GET ?resume=true boots a new
// epoch.
func (f *daemonFixture) stoppedThenResumable(t *testing.T) {
	t.Helper()
	f.lock()
	defer f.unlock()
	f.resumeResumed = true
}

// resumeBody is GET ?resume=true's answer: the current body when nothing was
// booted, and the NEW epoch's body when the fixture was scripted to resume.
func (f *daemonFixture) resumeBody() string {
	f.lock()
	resumed := f.resumeResumed
	f.unlock()
	if !resumed {
		return f.getBody
	}
	return `{"sandbox":{"name":"sb-7","persistent":false,"createdAt":1700000000000,` +
		`"updatedAt":1700000000050,"currentSessionId":"` + resumedSessionID + `","status":"running"},` +
		`"session":{"id":"` + resumedSessionID + `","memory":256,"vcpus":1,"region":"iad1",` +
		`"timeout":60000,"status":"running","requestedAt":1700000000000,` +
		`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000050},` +
		`"routes":[],"resumed":true}`
}

// resumes counts the GET ?resume=true requests the fixture answered.
func (f *daemonFixture) resumes() int {
	n := 0
	for _, rq := range f.seen() {
		if rq.method == http.MethodGet && strings.HasSuffix(rq.path, "/sb-7") &&
			rq.query == "resume=true" {
			n++
		}
	}
	return n
}

// cmdPosts counts the POSTs to any session's cmd route.
func (f *daemonFixture) cmdPosts() int {
	n := 0
	for _, rq := range f.seen() {
		if rq.method == http.MethodPost && strings.HasSuffix(rq.path, "/cmd") {
			n++
		}
	}
	return n
}

// recordedRequest is one request the fixture answered.
type recordedRequest struct {
	method      string
	path        string
	query       string
	body        string
	auth        string
	contentType string
	xcwd        string
	accept      string
}

// newDaemonFixture starts the fixture server and returns it with its address.
func newDaemonFixture(t *testing.T) (*daemonFixture, string) {
	t.Helper()
	f := &daemonFixture{
		t:          t,
		token:      "the-daemons-token",
		mu:         make(chan struct{}, 1),
		createName: "sb-created",
		listBody: `{"sandboxes":[{"name":"sb-7","persistent":false,"createdAt":1,` +
			`"updatedAt":2,"currentSessionId":"sess_sb-7","status":"running"},` +
			`{"name":"sb-8","persistent":false,"createdAt":3,"updatedAt":4,` +
			`"currentSessionId":"sess_sb-8","status":"stopped"}],` +
			`"pagination":{"count":2,"next":null}}`,
		getBody: `{"sandbox":{"name":"sb-7","persistent":false,"createdAt":1700000000000,` +
			`"updatedAt":1700000000001,"currentSessionId":"sess_sb-7","status":"running"},` +
			`"session":{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1",` +
			`"timeout":60000,"status":"running","requestedAt":1700000000000,` +
			`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000001},` +
			`"routes":[]}`,
		logBody:     `{"stream":"stdout","data":"replayed out\n"}` + "\n" + `{"stream":"stderr","data":"replayed err\n"}` + "\n",
		missingPath: "/vercel/sandbox/absent.txt",
		fsReadBody:  "guest file bytes\n",
		stopBody: `{"session":{"id":"sess_sb-7","memory":256,"vcpus":1,` +
			`"region":"iad1","timeout":60000,"status":"stopped",` +
			`"requestedAt":1700000000000,"createdAt":1700000000000,` +
			`"cwd":"/vercel/sandbox","updatedAt":1700000000009}}`,
		deleteBody: `{"sandbox":{"name":"sb-7","persistent":false,"createdAt":1700000000000,` +
			`"updatedAt":1700000000009,"currentSessionId":"sess_sb-7","status":"stopped"}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// lock and unlock are a one-token mutex. It is not a sync.Mutex because the
// handler and the test share the fixture's fields across goroutines and -race
// runs every one of these tests.
func (f *daemonFixture) lock()   { f.mu <- struct{}{} }
func (f *daemonFixture) unlock() { <-f.mu }

// seen returns the requests answered so far.
func (f *daemonFixture) seen() []recordedRequest {
	f.lock()
	defer f.unlock()
	return append([]recordedRequest(nil), f.requests...)
}

// last returns the most recent recorded request, failing when there is none.
func (f *daemonFixture) last(t *testing.T) recordedRequest {
	t.Helper()
	seen := f.seen()
	if len(seen) == 0 {
		t.Fatalf("the verb sent no request at all")
	}
	return seen[len(seen)-1]
}

// serve is the fake daemon.
func (f *daemonFixture) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.lock()
	f.requests = append(f.requests, recordedRequest{
		method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
		body: string(body), auth: r.Header.Get("Authorization"),
		contentType: r.Header.Get("Content-Type"),
		xcwd:        r.Header.Get("x-cwd"),
		accept:      r.Header.Get("Accept"),
	})
	polls := 0
	for _, q := range f.requests {
		if r.Method == http.MethodGet && strings.HasSuffix(q.path, "/cmd/cmd_1") {
			polls++
		}
	}
	f.unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v3/sandboxes":
		io.WriteString(w, `{"sandbox":{"name":"`+f.createName+`","persistent":false,`+
			`"createdAt":5,"updatedAt":6,"currentSessionId":"sess_`+f.createName+`",`+
			`"status":"running"},"session":{"id":"sess_`+f.createName+`","memory":256,`+
			`"vcpus":1,"region":"iad1","timeout":60000,"status":"running",`+
			`"requestedAt":5,"createdAt":5,"cwd":"/vercel/sandbox","updatedAt":6},"routes":[]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes":
		io.WriteString(w, f.listBody)
	case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes/sb-7":
		// The RESUME call is the same route with ?resume=true, and a fixture that
		// answers the plain body to both would make every resume look like a no-op
		// and hide the epoch change.
		if r.URL.Query().Get("resume") == "true" {
			if f.resumeError != nil {
				f.resumeError(w)
				return
			}
			io.WriteString(w, f.resumeBody())
			return
		}
		io.WriteString(w, f.getBody)
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/cmd":
		if f.cmdRefusal != nil {
			f.cmdRefusal(w)
			return
		}
		if f.refuseOldSession {
			respondError(w, http.StatusGone, "sandbox_stopped",
				"the session ended; resume it or create a new one")
			return
		}
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "bad_request", "the cmd body is not JSON")
			return
		}
		if _, waiting := req["wait"]; !waiting {
			// DETACHED. The route selects this form by the ABSENCE of wait
			// (handlers/command_exec.go:108) and answers plain JSON with a null
			// exitCode (CommandResponse, dto.go:190).
			io.WriteString(w, `{"command":`+detachedCommandJSON+`}`)
			return
		}
		// The waiting form: metadata, one log record, the finish record.
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, `{"command":{"id":"cmd_1","name":"/bin/echo","args":["hi"],`+
			`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":null,"startedAt":1}}`+"\n")
		io.WriteString(w, `{"stream":"stdout","data":"host output\n"}`+"\n")
		io.WriteString(w, `{"stream":"stderr","data":"host warning\n"}`+"\n")
		io.WriteString(w, `{"command":{"id":"cmd_1","name":"/bin/echo","args":["hi"],`+
			`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":4,"startedAt":1}}`+"\n")
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/"+resumedSessionID+"/cmd":
		// The command retried after a resume. Only this route answers the
		// finish record, so a verb that retried against the STALE id would keep
		// being refused and the test would see it.
		if f.refuseResumedSession {
			respondError(w, http.StatusGone, "sandbox_stopped", "the session ended again")
			return
		}
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "bad_request", "the cmd body is not JSON")
			return
		}
		if _, waiting := req["wait"]; !waiting {
			io.WriteString(w, `{"command":`+detachedCommandJSON+`}`)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, `{"command":{"id":"cmd_1","name":"/bin/echo","args":["hi"],`+
			`"cwd":"/vercel/sandbox","sessionId":"`+resumedSessionID+`","exitCode":null,"startedAt":1}}`+"\n")
		io.WriteString(w, `{"stream":"stdout","data":"host output\n"}`+"\n")
		io.WriteString(w, `{"stream":"stderr","data":"host warning\n"}`+"\n")
		io.WriteString(w, `{"command":{"id":"cmd_1","name":"/bin/echo","args":["hi"],`+
			`"cwd":"/vercel/sandbox","sessionId":"`+resumedSessionID+`","exitCode":4,"startedAt":1}}`+"\n")
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/cmd/cmd_1/stdin":
		// The ledger: {} is the probe (current total, nothing written), a request
		// with a DATA KEY advances the total — an empty data string advances it by
		// zero, which is what the real route does — and close records the close.
		//
		// The decode target is the ROUTE's own request (commandStdinRequest,
		// dto.go:234-238): []byte decodes from base64, so a fixture that used *string
		// would count the ENCODED bytes.
		var req struct {
			Data   []byte `json:"data"`
			Offset *int   `json:"offset"`
			Close  *bool  `json:"close"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "bad_request", "the stdin body is not JSON")
			return
		}
		// The data KEY's presence is what distinguishes a write from the probe and
		// the close: an empty string is a zero-byte write, not a probe.
		var hasData struct {
			Data json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal(body, &hasData)
		f.lock()
		switch {
		case hasData.Data != nil:
			start := f.stdinWritten
			if req.Offset != nil {
				start = *req.Offset
			}
			accepted := len(req.Data)
			if f.stdinShort > 0 && f.stdinShort < accepted {
				accepted = f.stdinShort
			}
			f.stdinWritten = start + accepted
			f.stdinWrites++
			total := f.stdinWritten
			f.unlock()
			io.WriteString(w, `{"command":`+detachedCommandJSON+
				`,"bytesWritten":`+strconv.Itoa(total)+`}`)
			return
		case req.Close != nil && *req.Close:
			f.stdinClosed = true
		}
		total := f.stdinWritten
		f.unlock()
		io.WriteString(w, `{"command":`+detachedCommandJSON+
			`,"bytesWritten":`+strconv.Itoa(total)+`}`)
		return
	case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/cmd/cmd_1/logs":
		// BEFORE the generic cmd/ catch-all below: /logs is a replay, not the
		// finish marker (handlers/command_get.go:53).
		if f.logNotFound {
			respondError(w, http.StatusNotFound, "command_not_found",
				`command \"nope\" not found`)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, f.logBody)
		return
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/sessions/sess_sb-7/cmd/"):
		// The finish marker, answered AFTER /logs. A /logs GET that is not
		// cmd_1's — TestLogsUnknownCommandFails asks for a name the record does
		// not hold — is a command_not_found, not a finish marker whose body
		// happens to be empty (handlers/command_get.go:59-61).
		if strings.HasSuffix(r.URL.Path, "/logs") {
			respondError(w, http.StatusNotFound, "command_not_found",
				`command not found in this session`)
			return
		}
		if f.execPoll != nil {
			status, b := f.execPoll(polls)
			w.WriteHeader(status)
			io.WriteString(w, b)
			return
		}
		io.WriteString(w, `{"command":{"id":"cmd_1","name":"/bin/echo","args":["hi"],`+
			`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":4,"startedAt":1}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/fs/write":
		if f.fsWriteError.status != 0 {
			respondError(w, f.fsWriteError.status, f.fsWriteError.code, f.fsWriteError.msg)
			return
		}
		io.WriteString(w, `{}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/fs/read":
		var req struct {
			Path string `json:"path"`
			Cwd  string `json:"cwd"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "bad_request", "the read body is not JSON")
			return
		}
		if req.Path == f.missingPath {
			respondError(w, http.StatusNotFound, "file_not_found", "no such file")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, f.fsReadBody)
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/fs/mkdir":
		io.WriteString(w, `{}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes/sessions/sess_sb-7/stop":
		io.WriteString(w, f.stopBody)
	case r.Method == http.MethodDelete && r.URL.Path == "/v2/sandboxes/sb-7":
		if f.deleteError != nil {
			f.deleteError(w)
			return
		}
		io.WriteString(w, f.deleteBody)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/sessions/"):
		// A SESSION GET that reached here names a route this fixture does not
		// implement, not a sandbox. Told apart from the sandbox lookup so a missing
		// route reads as "no route" rather than "sandbox not found", which would
		// send a reader after the wrong defect.
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"not_found","message":"no route for `+
			r.Method+` `+r.URL.Path+`"}}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/"):
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"sandbox_not_found","message":"sandbox not found"}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"not_found","message":"no route for `+
			r.Method+` `+r.URL.Path+`"}}`)
	}
}

// respondError writes the daemon's error envelope.
func respondError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, `{"error":{"code":"`+code+`","message":"`+msg+`"}}`)
}

// runVerb runs one daemon verb in-process, clearing the chain's environment first
// and applying env, so a test states which rung it is on.
func runVerb(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	testhelp.ClearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
	for name, value := range env {
		t.Setenv(name, value)
	}
	args = injectNoConfig(args)
	var out, errb bytes.Buffer
	code = dispatch(args, nil, &out, &errb)
	return code, out.String(), errb.String()
}

// dispatch runs one daemon verb by NAME against the exported production entry
// points. The binary's root dispatch table calls the same entry points directly;
// this package cannot import the root, so the switch lives here.
func dispatch(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "FAILED: a daemon verb was dispatched with no argv\n")
		return 2
	}
	rest := args[1:]
	switch args[0] {
	case "create":
		return daemonverbs.CreateCmd(rest, stdout, stderr)
	case "list":
		return daemonverbs.ListCmd(rest, stdout, stderr)
	case "get":
		return daemonverbs.GetCmd(rest, stdout, stderr)
	case "exec":
		return daemonverbs.ExecCmd(rest, stdout, stderr)
	case "stop":
		return daemonverbs.StopCmd(rest, stdout, stderr)
	case "delete":
		return daemonverbs.DeleteCmd(rest, stdout, stderr)
	case "start":
		return daemonverbs.StartCmd(rest, stdout, stderr)
	case "stdin":
		return daemonverbs.StdinCmd(rest, stdin, stdout, stderr)
	case "logs":
		return daemonverbs.LogsCmd(rest, stdout, stderr)
	case "fs":
		return daemonverbs.FSCmd(rest, stdin, stdout, stderr)
	case "sandbox":
		return daemonverbs.SandboxCmd(rest, stdin, stdout, stderr)
	}
	_, _ = io.WriteString(stderr, "FAILED: unknown daemon verb "+args[0]+"\n")
	return 2
}

// injectNoConfig disables default-config discovery for a dispatched verb without
// disturbing the verb/group split.
func injectNoConfig(args []string) []string {
	if len(args) < 1 {
		return args
	}
	out := make([]string, 0, len(args)+2)
	out = append(out, args[0], "-config", "")
	out = append(out, args[1:]...)
	return out
}

// daemonCLI runs the binary against the fixture: the address comes from
// AIBOXD_HTTP and the token from AIBOXD_AUTH_TOKEN, which is the chain an
// operator's shell actually uses.
func daemonCLI(t *testing.T, f *daemonFixture, addr string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	env := map[string]string{options.HTTPEnvName(): addr, options.AuthTokenEnvName(): f.token}
	return runVerb(t, env, args...)
}

// daemonCLIWithStdin is daemonCLI with an INJECTED stdin: the commands that read
// this process's stdin (`stdin`, `fs write -source -`) take the reader as a
// parameter, and this is the one place a test hands its own. The binary's root
// entry point threads os.Stdin; this helper calls the exported verb entry points
// with its own reader, because a test that fed the real stdin would be feeding
// the test binary's.
func daemonCLIWithStdin(t *testing.T, f *daemonFixture, addr string, stdin io.Reader, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	testhelp.ClearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
	t.Setenv(options.HTTPEnvName(), addr)
	t.Setenv(options.AuthTokenEnvName(), f.token)
	args = injectNoConfig(args)
	var out, errb bytes.Buffer
	code = dispatch(args, stdin, &out, &errb)
	return code, out.String(), errb.String()
}

// detachedCommandJSON is the command object the detached forms answer with: a
// RUNNING command, so exitCode is null (dto.go:174-186).
const detachedCommandJSON = `{"id":"cmd_1","name":"/bin/echo","args":["hi"],` +
	`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":null,"startedAt":1}`

// resumedSessionID is the id the fixture's resume answers with. It is DIFFERENT
// from sess_sb-7 on purpose: a verb that resumed and then addressed the old id
// would land on a session that no longer exists, and the test would see it.
const resumedSessionID = "sess_sb-7_2"
