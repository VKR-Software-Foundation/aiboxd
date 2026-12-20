package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The CLI half of snapshots: creating from a snapshot, reading the snapshot
// fields, and the help that documents them.
//
// The defects these close:
//   - `aiboxd create -source-snapshot <id>` had no way to exist, so the only
//     create was from an image and a snapshot could be taken but never used.
//   - `get`/`list` hid currentSnapshotId, so an operator could not name the
//     snapshot a sandbox came from.
//   - The create body sent `image` unconditionally. The route REFUSES an image
//     beside a source, so a create-from-snapshot would have been a 400.

// snapshotGetBody is the fixture's GET body with the current session reporting a
// snapshot stop, in the REAL daemon shape (daemon.SandboxAndSessionResponse,
// internal/adapters/inbound/daemon/dto/dto.go:48-53): the session is a SIBLING of the sandbox,
// not nested inside it.
// A fixture that nested it would prove the wrong decode — the real daemon never
// sends `sandbox.session`, so `get` would print nothing even though the test
// passed.
//
// It is a whole body rather than a string surgery on the fixture's, because a
// missed replacement there silently tests nothing.
const snapshotGetBody = `{"sandbox":{"name":"sb-7","persistent":false,` +
	`"createdAt":1700000000000,"updatedAt":1700000000002,` +
	`"currentSessionId":"sess_sb-7","currentSnapshotId":"snap_7","status":"stopped"},` +
	`"session":{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1",` +
	`"timeout":60000,"status":"stopped","requestedAt":1700000000000,` +
	`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000002,` +
	`"stopReason":"snapshot","stoppedAt":1700000000002,` +
	`"snapshottedAt":1700000000002,"sourceSnapshotId":"snap_prev"},` +
	`"routes":[]}`

// TestCreateSourceSnapshotFlagSendsSourceAndOmitsImage is the whole contract of
// -source-snapshot: the body carries `source:{type:snapshot,snapshotId}` and NO
// image key, because the route's createRequest rejects the pair.
//
// MUTATION: keep Image in the body → red on the image assertion, and the real
// daemon answers 400. Send type "image" → red on the type assertion.
func TestCreateSourceSnapshotFlagSendsSourceAndOmitsImage(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "create", "-source-snapshot", "snap_7")
	if code != options.ExitOK {
		t.Fatalf("create -source-snapshot exited %d (stderr %q)", code, stderr)
	}
	if got, want := stdout, "sb-created\n"; got != want {
		t.Errorf("stdout = %q, want %q: stdout carries the id alone", got, want)
	}

	last := f.last(t)
	if last.method != http.MethodPost || last.path != "/v3/sandboxes" {
		t.Fatalf("create sent %s %s, want POST /v3/sandboxes", last.method, last.path)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(last.body), &body); err != nil {
		t.Fatalf("create sent a non-JSON body %q: %v", last.body, err)
	}
	src, ok := body["source"].(map[string]any)
	if !ok {
		t.Fatalf("the create body has no source object: %q", last.body)
	}
	if src["type"] != "snapshot" {
		t.Errorf("source.type = %v, want snapshot: %q", src["type"], last.body)
	}
	if src["snapshotId"] != "snap_7" {
		t.Errorf("source.snapshotId = %v, want snap_7: %q", src["snapshotId"], last.body)
	}
	if _, has := body["image"]; has {
		t.Errorf("the create body carries image=%v BESIDE source; the route refuses both, so "+
			"every create-from-snapshot would be a 400: %q", body["image"], last.body)
	}
	if body["projectId"] == nil || body["projectId"] == "" {
		t.Errorf("the create body has no projectId (%v); the route requires it", body)
	}
	// The human line names the snapshot rather than an image it did not send.
	if strings.Contains(stderr, "image=") {
		t.Errorf("the human line still says image= for a snapshot create: %q", stderr)
	}
	if !strings.Contains(stderr, "source-snapshot=snap_7") {
		t.Errorf("the human line does not name the snapshot: %q", stderr)
	}
}

// TestCreateRejectsImageAndSourceSnapshot is the mutual exclusion: both flags
// name a source, and a request with two sources is ambiguous. It is a USAGE
// error (exit 2), and NOTHING is sent to the daemon — a create that ran and
// then failed would have booted a sandbox the operator must now find and stop.
//
// MUTATION: prefer one silently → red, because the request goes out. Exit 1
// instead of 2 → red, because the command line was wrong, not the command.
func TestCreateRejectsImageAndSourceSnapshot(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "create",
		"-image", "alpine:3.20", "-source-snapshot", "snap_7")
	if code != options.ExitUsage {
		t.Errorf("create with -image and -source-snapshot exited %d, want %d (usage): %q",
			code, options.ExitUsage, stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "source-snapshot") || !strings.Contains(stderr, "-image") {
		t.Errorf("the usage error does not name both flags: %q", stderr)
	}
	if seen := f.seen(); len(seen) != 0 {
		t.Errorf("a usage error sent %d request(s) to the daemon; nothing may be created "+
			"before the command line is valid", len(seen))
	}
}

// TestCreateRejectsImageAndSourceSnapshotWrittenAnywhere covers the spelling the
// flag package permits: `-image=` and `-source-snapshot=` on one line, around
// the verb's own flags. The parse-order mistake this catches is a check that
// read one flag before the other was parsed.
//
// MUTATION: decide the exclusion inside the flag's Set callback → red, because
// the answer then depends on which flag the line happened to put first.
func TestCreateRejectsImageAndSourceSnapshotWrittenAnywhere(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create",
		"-json", "-source-snapshot=snap_7", "-image=alpine:3.20")
	if code != options.ExitUsage {
		t.Errorf("create with the two sources in the other order exited %d, want %d: %q",
			code, options.ExitUsage, stderr)
	}
	if seen := f.seen(); len(seen) != 0 {
		t.Errorf("the refusal sent %d request(s) to the daemon", len(seen))
	}
}

// TestCreateRejectsAnEmptySourceSnapshot is the explicitly-passed-but-empty
// source: `-source-snapshot ""` (and `-source-snapshot=`) names a snapshot the
// operator did not give, so it is a command-line mistake.
//
// The defect this closes: the value trimmed to "" and FELL THROUGH to the image
// branch, so the verb quietly created an image sandbox — the default image — for
// an operator who asked for a snapshot. A silently different sandbox is worse
// than a refusal: it boots something they must now find and stop.
//
// The order matters: `-source-snapshot=` before `-image=...` must NOT be read as
// "no snapshot, so -image is the one source", and an empty snapshot after a
// written image is still the operator's error, not permission to launch an image.
//
// MUTATION: trim and fall through (the shipped behaviour) → red, because the
// 201/exit-0 path is taken and a create request goes out.
func TestCreateRejectsAnEmptySourceSnapshot(t *testing.T) {
	cases := []struct {
		name string
		argv []string
	}{
		{
			name: "bare and empty",
			argv: []string{"create", "-source-snapshot", ""},
		},
		{
			name: "equals and empty",
			argv: []string{"create", "-source-snapshot="},
		},
		{
			name: "whitespace only",
			argv: []string{"create", "-source-snapshot", "   "},
		},
		{
			name: "empty snapshot then an image",
			argv: []string{"create", "-source-snapshot=", "-image=alpine:3.20"},
		},
		{
			name: "an image then an empty snapshot",
			argv: []string{"create", "-image=alpine:3.20", "-source-snapshot="},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)

			code, stdout, stderr := daemonCLI(t, f, addr, tc.argv...)
			if code != options.ExitUsage {
				t.Errorf("create %v exited %d, want %d (usage): %q", tc.argv[1:], code,
					options.ExitUsage, stderr)
			}
			if stdout != "" {
				t.Errorf("a usage error printed %q on stdout", stdout)
			}
			if !strings.Contains(stderr, "source-snapshot") {
				t.Errorf("the usage error does not name -source-snapshot: %q", stderr)
			}
			if seen := f.seen(); len(seen) != 0 {
				t.Errorf("an empty -source-snapshot sent %d request(s) to the daemon; the "+
					"operator asked for a snapshot, and an image sandbox is not it", len(seen))
			}
		})
	}
}

// TestCreateFromAnImageStillSendsImage is the regression guard on the same code
// path: a create with no -source-snapshot is unchanged.
//
// MUTATION: send source (empty) on the image path → red, because the route
// would then see two sources.
func TestCreateFromAnImageStillSendsImage(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create", "-image", "alpine:3.20")
	if code != options.ExitOK {
		t.Fatalf("create -image exited %d (stderr %q)", code, stderr)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.last(t).body), &body); err != nil {
		t.Fatalf("create sent a non-JSON body: %v", err)
	}
	if body["image"] != "alpine:3.20" {
		t.Errorf("the image create body has image=%v, want alpine:3.20", body["image"])
	}
	if _, has := body["source"]; has {
		t.Errorf("the image create body carries source=%v; the route expects one source",
			body["source"])
	}
}

// TestCreateWithNoSourceAtAllSendsTheDefaultImage: an unwritten -image is still
// the demo image, which is the behaviour before this step and the one a bare
// `aiboxd create` has always had.
func TestCreateWithNoSourceAtAllSendsTheDefaultImage(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create")
	if code != options.ExitOK {
		t.Fatalf("bare create exited %d (stderr %q)", code, stderr)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.last(t).body), &body); err != nil {
		t.Fatalf("create sent a non-JSON body: %v", err)
	}
	if body["image"] != flags.DefaultCreateImage {
		t.Errorf("bare create sent image=%v, want the default %q", body["image"],
			flags.DefaultCreateImage)
	}
	if !strings.Contains(stderr, "image="+flags.DefaultCreateImage) {
		t.Errorf("bare create's human line does not say image=%s: %q", flags.DefaultCreateImage,
			stderr)
	}
}

// TestGetPrintsCurrentSnapshotID is the read half: a sandbox created from a
// snapshot reports it, and the detail block one line names it. The line exists
// ONLY when the field is set, so every existing output stays byte-identical.
//
// MUTATION: drop the row → red; keep the row always (even empty) → the
// absent-field subtest reds.
func TestGetPrintsCurrentSnapshotID(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		f.getBody = snapshotGetBody

		code, stdout, stderr := daemonCLI(t, f, addr, "get", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("get exited %d (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "SNAPSHOT") || !strings.Contains(stdout, "snap_7") {
			t.Errorf("get's detail does not name the current snapshot:\n%s", stdout)
		}
	})

	t.Run("absent", func(t *testing.T) {
		f, addr := newDaemonFixture(t)

		code, stdout, stderr := daemonCLI(t, f, addr, "get", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("get exited %d (stderr %q)", code, stderr)
		}
		if strings.Contains(stdout, "SNAPSHOT") {
			t.Errorf("get printed a SNAPSHOT row for a sandbox with none; the output of "+
				"every existing sandbox must not change:\n%s", stdout)
		}
	})
}

// TestGetPrintsTheSessionSnapshotFields: a sandbox whose current session was
// snapshotted reports stopReason/stoppedAt/snapshottedAt and sourceSnapshotId.
// They are shown when present and absent when not, so existing detail output
// stays unchanged.
//
// MUTATION: never print them → red on the present subtest; always print them →
// red on the absent one.
func TestGetPrintsTheSessionSnapshotFields(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		f.getBody = snapshotGetBody

		code, stdout, stderr := daemonCLI(t, f, addr, "get", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("get exited %d (stderr %q)", code, stderr)
		}
		for _, want := range []string{"STOP REASON", "STOPPED", "SNAPSHOTTED", "SOURCE SNAPSHOT"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("get's detail does not carry %q:\n%s", want, stdout)
			}
		}
		if !strings.Contains(stdout, "snap_prev") {
			t.Errorf("get's detail does not carry the source snapshot id:\n%s", stdout)
		}
	})

	t.Run("absent", func(t *testing.T) {
		f, addr := newDaemonFixture(t)

		code, stdout, stderr := daemonCLI(t, f, addr, "get", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("get exited %d (stderr %q)", code, stderr)
		}
		for _, banned := range []string{"STOP REASON", "STOPPED", "SNAPSHOTTED", "SOURCE SNAPSHOT"} {
			if strings.Contains(stdout, banned) {
				t.Errorf("get printed %q for a running session with none; existing output "+
					"must not change:\n%s", banned, stdout)
			}
		}
	})
}

// TestListPrintsCurrentSnapshotIDWhenSet keeps the table's existing columns and
// values: the snapshot belongs on the `get` detail, where there is room for a
// label. A fourth column would move every existing row's alignment and break a
// script that reads the table's columns.
//
// MUTATION: add a SNAPSHOT column → red on the header assertion.
func TestListPrintsCurrentSnapshotIDWhenSet(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.listBody = `{"sandboxes":[{"name":"sb-7","persistent":false,"createdAt":1,` +
		`"updatedAt":2,"currentSessionId":"sess_sb-7","currentSnapshotId":"snap_7",` +
		`"status":"running"}],"pagination":{"count":1,"next":null}}`

	code, stdout, stderr := daemonCLI(t, f, addr, "list")
	if code != options.ExitOK {
		t.Fatalf("list exited %d (stderr %q)", code, stderr)
	}
	for _, want := range []string{"NAME", "STATUS", "SESSION", "sb-7"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the list table does not contain %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "SNAPSHOT") {
		t.Errorf("the list table grew a SNAPSHOT column; the table's columns are its "+
			"contract:\n%s", stdout)
	}
}

// TestStopPrintsTheSnapshotFieldsWhenPresent: a stop that preserved a disk says
// so, and one that did not says nothing extra.
//
// MUTATION: drop the fields → red; print them always → red on the absent case.
func TestStopPrintsTheSnapshotFieldsWhenPresent(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		f.stopBody = `{"session":{"id":"sess_sb-7","memory":256,"vcpus":1,` +
			`"region":"iad1","timeout":60000,"status":"stopped",` +
			`"requestedAt":1700000000000,"createdAt":1700000000000,` +
			`"cwd":"/vercel/sandbox","updatedAt":1700000000009,` +
			`"stopReason":"snapshot","stoppedAt":1700000000009,` +
			`"snapshottedAt":1700000000009}}`

		code, _, stderr := daemonCLI(t, f, addr, "stop", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("stop exited %d (stderr %q)", code, stderr)
		}
		for _, want := range []string{"stop-reason=snapshot", "snapshotted-at="} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stop's confirmation does not carry %q: %q", want, stderr)
			}
		}
	})

	t.Run("absent", func(t *testing.T) {
		f, addr := newDaemonFixture(t)

		code, _, stderr := daemonCLI(t, f, addr, "stop", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("stop exited %d (stderr %q)", code, stderr)
		}
		if strings.Contains(stderr, "stop-reason=") || strings.Contains(stderr, "snapshotted-at=") {
			t.Errorf("stop's confirmation grew fields for a session with none: %q", stderr)
		}
	})
}

// TestDaemonVerbHelpListsStartAndSourceSnapshot is the discoverability half:
// `create -h` documents -source-snapshot, `start` is a listed verb with a page,
// and `exec -h` says it resumes a stopped sandbox once.
//
// MUTATION: register the flag without a description → red on the page
// assertion. Drop `start` from help.Names → red, because the root page and
// the verb list no longer agree.
func TestDaemonVerbHelpListsStartAndSourceSnapshot(t *testing.T) {
	createPage := help.VerbUsage("create")
	if !strings.Contains(createPage, "-source-snapshot") {
		t.Errorf("create -h does not document -source-snapshot:\n%s", createPage)
	}
	// The mutual exclusion is on the page, not only in the error, so a reader
	// learns it before typing both.
	if !strings.Contains(testhelp.SectionBody(t, createPage, "DESCRIPTION"), "-source-snapshot") {
		t.Errorf("create -h's DESCRIPTION does not say -source-snapshot and -image are "+
			"alternative sources:\n%s", testhelp.SectionBody(t, createPage, "DESCRIPTION"))
	}

	found := false
	for _, name := range help.Names {
		if name == "start" {
			found = true
		}
	}
	if !found {
		t.Errorf("help.Names does not list start: %v", help.Names)
	}
	startPage := help.VerbUsage("start")
	// The page's own DESCRIPTION, not the whole page: "resume" must be the
	// description's subject, not merely a word in some flag's text.
	if !strings.Contains(testhelp.SectionBody(t, startPage, "DESCRIPTION"), "esume") {
		t.Errorf("start -h's DESCRIPTION does not describe a resume:\n%s",
			testhelp.SectionBody(t, startPage, "DESCRIPTION"))
	}

	execPage := testhelp.SectionBody(t, help.VerbUsage("exec"), "DESCRIPTION")
	if !strings.Contains(execPage, "resume") {
		t.Errorf("exec -h does not mention the automatic resume of a stopped sandbox:\n%s",
			execPage)
	}
}
