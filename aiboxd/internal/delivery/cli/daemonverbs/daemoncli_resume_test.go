package daemonverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"net/http"
	"strings"
	"testing"
)

// The CLI half of resume: the `start` verb and the automatic resume `exec` performs
// ONCE when a command is refused with 410 sandbox_stopped.
//
// # Why exec resumes at all
//
// The daemon's session routes answer a stopped sandbox with 410 sandbox_stopped,
// which is the SDK's withResume signal: the client answers it by sending
// GET ?resume=true and then retrying. The CLI is the same client, so an operator
// who types `aiboxd exec sb-7 -- make test` after a stop must not have to
// remember to run `aiboxd start` first — the exec does it, once, and only for the
// one signal that means "resume me".

// resumedSessionID is the id the fixture's resume answers with. It is DIFFERENT
// from sess_sb-7 on purpose: a verb that resumed and then addressed the old id
// would land on a session that no longer exists, and the test would see it.
const resumedSessionID = "sess_sb-7_2"

// TestStartResumesAndPrintsTheNewSessionID: `aiboxd start NAME` is the explicit
// form. STDOUT CARRIES THE NEW SESSION ID ALONE so `sid=$(aiboxd start sb-7)`
// works, matching `create`.
//
// MUTATION: print the sandbox NAME on stdout → red, and the shell idiom above
// silently addresses a name no session route accepts.
func TestStartResumesAndPrintsTheNewSessionID(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.stoppedThenResumable(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "start", "sb-7")
	if code != options.ExitOK {
		t.Fatalf("start exited %d, want %d (stderr %q)", code, options.ExitOK, stderr)
	}
	if strings.TrimSpace(stdout) != resumedSessionID {
		t.Errorf("start stdout = %q, want %q: the id alone, so a script can capture it",
			stdout, resumedSessionID)
	}
	last := f.last(t)
	if last.method != http.MethodGet || last.path != "/v2/sandboxes/sb-7" {
		t.Errorf("start sent %s %s, want GET /v2/sandboxes/sb-7", last.method, last.path)
	}
	if last.query != "resume=true" {
		t.Errorf("start sent query %q, want resume=true", last.query)
	}
}

// TestStartOnARunningSandboxIsNotAnError: a resume of a running sandbox answers
// 200 resumed:false. That is not a failure — the sandbox is serving, which is
// what the caller asked for — so the verb is idempotent and exits 0, printing
// the id it already had.
//
// MUTATION: exit 1 when resumed is false → red, and `aiboxd start` in a script
// becomes unusable against a running daemon.
func TestStartOnARunningSandboxIsNotAnError(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "start", "sb-7")
	if code != options.ExitOK {
		t.Fatalf("start on running exited %d, want %d (stderr %q)", code, options.ExitOK, stderr)
	}
	if strings.TrimSpace(stdout) != "sess_sb-7" {
		t.Errorf("start stdout = %q, want the unchanged sess_sb-7", stdout)
	}
	// The human line says nothing was booted, so an operator is not told a new
	// session appeared.
	if !strings.Contains(stderr, "already running") {
		t.Errorf("stderr = %q, want a line saying it was already running", stderr)
	}
}

// TestStartRefusalCarriesTheDaemonsCode: a discarded disk is 409
// sandbox_not_resumable, and the verb must report that code rather than an
// invented message — an operator acts on "not resumable", not on "start failed".
func TestStartRefusalCarriesTheDaemonsCode(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.stoppedThenResumable(t)
	f.resumeError = func(w http.ResponseWriter) {
		respondError(w, http.StatusConflict, "sandbox_not_resumable",
			"its writable rootfs was not preserved")
	}

	code, stdout, stderr := daemonCLI(t, f, addr, "start", "sb-7")
	if code == options.ExitOK {
		t.Fatalf("start of a refused sandbox exited 0; stdout %q", stdout)
	}
	if !strings.Contains(stderr, "sandbox_not_resumable") {
		t.Errorf("stderr = %q, want the daemon's code sandbox_not_resumable", stderr)
	}
}

// TestExecResumesOnceOnTheStoppedSignal is the automatic half: the cmd route
// answers 410 sandbox_stopped, the verb resumes, and the command is retried
// against the NEW session id — once.
//
// MUTATION: retry the command against the OLD id → red, because the fixture's
// second cmd route is keyed on the resumed id and the old one keeps refusing.
// MUTATION: loop on 410 without a limit → the fixture counts the posts and the
// "exactly two" assertion fails, which is the retry loop the by-hand contract
// exists to prevent.
func TestExecResumesOnceOnTheStoppedSignal(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.stoppedThenResumable(t)
	f.refuseOldSession = true

	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "sb-7", "--", "/bin/echo", "hi")
	if code != 4 {
		t.Fatalf("exec exited %d, want 4 (the command's) after a resume; stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "host output") {
		t.Errorf("the executed command's output is missing: %q", stdout)
	}

	// Exactly one resume, and exactly two cmd posts: the refused one and the
	// retry on the new id.
	if n := f.resumes(); n != 1 {
		t.Errorf("exec sent %d ?resume=true requests, want exactly 1", n)
	}
	if n := f.cmdPosts(); n != 2 {
		t.Errorf("exec posted the command %d time(s), want 2 (the 410 and the retry)", n)
	}
	// The retry went to the RESUMED session, not the stale one.
	sawResumed := false
	for _, rq := range f.seen() {
		if rq.method == http.MethodPost && rq.path == "/v2/sandboxes/sessions/"+resumedSessionID+"/cmd" {
			sawResumed = true
		}
	}
	if !sawResumed {
		t.Error("the retried command did not go to the resumed session; it would keep " +
			"being refused")
	}
}

// TestExecDoesNotResumeTwice: if the retried command is STILL refused with 410,
// the verb must stop. A second resume would boot a third epoch and retry again —
// the unbounded loop that makes a backend bug look like a hang.
//
// MUTATION: remove the "once" guard → the fixture counts 3+ cmd posts and 2+
// resumes, and this fails.
func TestExecDoesNotResumeTwice(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.stoppedThenResumable(t)
	f.refuseOldSession = true
	// Even the resumed session refuses, which is a daemon defect; the CLI must
	// report it, not spin.
	f.refuseResumedSession = true

	code, _, stderr := daemonCLI(t, f, addr, "exec", "sb-7", "--", "/bin/echo", "hi")
	if code == 4 {
		t.Fatalf("exec reported the command's exit code after a second refusal")
	}
	if n := f.resumes(); n != 1 {
		t.Errorf("exec sent %d ?resume=true requests, want exactly 1: a second resume would "+
			"boot another epoch and retry forever", n)
	}
	if n := f.cmdPosts(); n != 2 {
		t.Errorf("exec posted the command %d time(s), want 2: one refusal and one retry", n)
	}
	if !strings.Contains(stderr, "sandbox_stopped") {
		t.Errorf("stderr = %q, want the persistent sandbox_stopped code", stderr)
	}
}

// TestExecReportsTheResumesOwnRefusal covers the gap TestStartRefusalCarriesTheDaemonsCode
// leaves: `start` surfaces the resume's refusal, and `exec` must do the same for
// BOTH of its forms.
//
// The defect this pins: `exec` first gets 410 sandbox_stopped (the resume signal),
// the CLI's one automatic resume is then REFUSED with 409 sandbox_not_resumable
// (the stop discarded the disk), and the verb reported the STALE 410 — "sandbox
// stopped: resume it or create a new one" — instead of the daemon's refusal. An
// operator acts on "not resumable"; "stopped" reads as something a resume would
// still fix, which is exactly what was just proven impossible.
//
// BOTH forms are covered: the detached and the foreground exec each carry their
// own copy of the bounded-retry block, and a fix applied to one would leave the
// other telling the wrong story.
//
// MUTATION: swallow the resume error (return "", false) → red on the code
// assertion, because stderr then says sandbox_stopped. Retry the command anyway
// → red on the cmd-post count, because the retry is against a session the daemon
// refused to mint.
func TestExecReportsTheResumesOwnRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"foreground", []string{"exec", "sb-7", "--", "/bin/echo", "hi"}},
		{"detached", []string{"exec", "-detach", "sb-7", "--", "/bin/echo", "hi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			f.stoppedThenResumable(t)
			// The FIRST exec is the 410 that starts the resume...
			f.refuseOldSession = true
			// ...and the resume itself is refused: no new session was minted.
			f.resumeError = func(w http.ResponseWriter) {
				respondError(w, http.StatusConflict, "sandbox_not_resumable",
					"its writable rootfs was not preserved")
			}

			code, stdout, stderr := daemonCLI(t, f, addr, tc.argv...)
			if code == options.ExitOK {
				t.Fatalf("exec exited 0 after the resume was refused; stdout %q", stdout)
			}
			if strings.Contains(stderr, "sandbox_stopped") {
				t.Errorf("exec reported the ORIGINAL 410 sandbox_stopped %q; the daemon's "+
					"answer to the resume was sandbox_not_resumable, and that is what an "+
					"operator acts on", stderr)
			}
			if !strings.Contains(stderr, "sandbox_not_resumable") {
				t.Errorf("stderr = %q, want the daemon's refusal code sandbox_not_resumable",
					stderr)
			}
			if n := f.resumes(); n != 1 {
				t.Errorf("exec sent %d ?resume=true requests, want exactly 1: the automatic "+
					"resume is single-shot however it ends", n)
			}
			if n := f.cmdPosts(); n != 1 {
				t.Errorf("exec posted the command %d time(s), want exactly 1: the refused "+
					"resume minted no session to retry against", n)
			}
		})
	}
}

// TestExecDoesNotResumeOnOtherRefusals: only 410 sandbox_stopped is the resume
// signal. A 409 sandbox_not_resumable means the disk is gone — resuming would
// fail the same way — and a 500 is a daemon fault. Neither may trigger a resume.
//
// MUTATION: resume on any 4xx → the 409 row reports a resume that should not
// have happened.
func TestExecDoesNotResumeOnOtherRefusals(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
	}{
		{"not resumable", http.StatusConflict, "sandbox_not_resumable"},
		{"internal", http.StatusInternalServerError, "internal_error"},
		{"not ready", http.StatusConflict, "sandbox_not_ready"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			f.stoppedThenResumable(t)
			f.cmdRefusal = func(w http.ResponseWriter) {
				respondError(w, tc.status, tc.code, "refused")
			}

			code, _, stderr := daemonCLI(t, f, addr, "exec", "sb-7", "--", "/bin/echo", "hi")
			if code == 4 {
				t.Fatalf("exec reported success for a %d %s refusal", tc.status, tc.code)
			}
			if n := f.resumes(); n != 0 {
				t.Errorf("exec sent %d ?resume=true requests for a %s refusal, want 0: only "+
					"410 sandbox_stopped means \"resume me\"", n, tc.code)
			}
			if !strings.Contains(stderr, tc.code) {
				t.Errorf("stderr = %q, want the code %q", stderr, tc.code)
			}
		})
	}
}

// TestStartIsAListedVerb: `start` is a top-level verb, so it appears in the
// listing the binary prints and in the verb page set. A verb that runs but is
// not listed is discoverable only by guessing it exists.
func TestStartIsAListedVerb(t *testing.T) {
	found := false
	for _, name := range daemonVerbNames {
		if name == "start" {
			found = true
		}
	}
	if !found {
		t.Fatalf("daemonVerbNames does not list \"start\": %v", daemonVerbNames)
	}
	if _, ok := daemonVerbDocOf["start"]; !ok {
		t.Error("start has no daemonVerbDocOf entry, so its page renders the wrong description")
	}
}
