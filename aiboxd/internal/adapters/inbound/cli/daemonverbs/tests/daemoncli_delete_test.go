package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// This file pins `delete`: removing a sandbox record from the running daemon.
// The verb mirrors `stop`'s shape and adds a local guard so a RUNNING sandbox is
// refused before the daemon is asked to delete it.

// stoppedGetBody is the fixture's one-sandbox read with a STOPPED sandbox.
const stoppedGetBody = `{"sandbox":{"name":"sb-7","persistent":false,"createdAt":1700000000000,` +
	`"updatedAt":1700000000001,"currentSessionId":"sess_sb-7","status":"stopped"},` +
	`"session":{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1",` +
	`"timeout":60000,"status":"stopped","requestedAt":1700000000000,` +
	`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000001},` +
	`"routes":[]}`

// stoppedFixture is a fixture whose sb-7 reads as stopped.
func stoppedFixture(t *testing.T) (*daemonFixture, string) {
	t.Helper()
	f, addr := newDaemonFixture(t)
	f.getBody = stoppedGetBody
	return f, addr
}

// deleteCalls counts the DELETE requests the fixture answered.
func deleteCalls(f *daemonFixture) int {
	n := 0
	for _, rq := range f.seen() {
		if rq.method == http.MethodDelete {
			n++
		}
	}
	return n
}

// TestDeleteStoppedSandboxSendsDeleteAndConfirmsOnStderr pins the happy path:
// the CLI reads the sandbox first, then sends one DELETE with no query string,
// and reports the outcome on stderr with stdout left empty.
//
// MUTATION: send the query with deleteOrphanSnapshots=false → red on query.
func TestDeleteStoppedSandboxSendsDeleteAndConfirmsOnStderr(t *testing.T) {
	f, addr := stoppedFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "delete", "sb-7")
	if code != options.ExitOK {
		t.Fatalf("delete exited %d (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("delete printed %q on stdout; the confirmation belongs on stderr", stdout)
	}
	for _, want := range []string{"deleted", "sb-7", "status=stopped"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("delete confirmation does not carry %q: %q", want, stderr)
		}
	}
	seen := f.seen()
	if len(seen) == 0 || seen[0].method != http.MethodGet || seen[0].path != "/v2/sandboxes/sb-7" {
		t.Fatalf("delete did not start with GET /v2/sandboxes/sb-7: %+v", seen)
	}
	last := f.last(t)
	if last.method != http.MethodDelete || last.path != "/v2/sandboxes/sb-7" {
		t.Errorf("delete sent %s %s, want DELETE /v2/sandboxes/sb-7", last.method, last.path)
	}
	if last.query != "" {
		t.Errorf("delete sent query %q, want no query at all", last.query)
	}
}

// TestDeleteRunningSandboxRefusedBeforeDelete pins the running guard: a running
// sandbox is refused with exit 1 and a message naming the sandbox, and NO DELETE
// request is sent.
//
// MUTATION: delete before checking status → red on the zero-DELETE assertion.
func TestDeleteRunningSandboxRefusedBeforeDelete(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "delete", "sb-7")
	if code != options.ExitFail {
		t.Fatalf("delete of a running sandbox exited %d, want %d (stderr %q)",
			code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a refused delete printed %q on stdout", stdout)
	}
	want := `sandbox "sb-7" is running; stop it first or pass -force`
	if !strings.Contains(stderr, want) {
		t.Errorf("refusal = %q, want it to contain %q", stderr, want)
	}
	if n := deleteCalls(f); n != 0 {
		t.Errorf("delete sent %d DELETE request(s) for a running sandbox without -force, want 0", n)
	}
}

// TestDeleteForceAllowsRunningSandbox pins -force: the running guard is bypassed
// and the DELETE is sent, with the flag accepted on either side of NAME.
//
// MUTATION: ignore -force → red because the verb refuses.
func TestDeleteForceAllowsRunningSandbox(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"flag before name", []string{"delete", "-force", "sb-7"}},
		{"flag after name", []string{"delete", "sb-7", "-force"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)

			code, stdout, stderr := daemonCLI(t, f, addr, tc.args...)
			if code != options.ExitOK {
				t.Fatalf("%v exited %d (stderr %q)", tc.args, code, stderr)
			}
			if stdout != "" {
				t.Errorf("%v printed %q on stdout", tc.args, stdout)
			}
			if n := deleteCalls(f); n != 1 {
				t.Errorf("%v sent %d DELETE request(s), want 1", tc.args, n)
			}
			if last := f.last(t); last.method != http.MethodDelete || last.path != "/v2/sandboxes/sb-7" {
				t.Errorf("%v sent %s %s, want DELETE /v2/sandboxes/sb-7", tc.args, last.method, last.path)
			}
			if got := f.last(t).query; got != "force=true" {
				t.Errorf("%v sent query %q, want force=true", tc.args, got)
			}
		})
	}
}

// TestDeleteForceAndOrphanSnapshotsSendBothOptIns pins the combination: -force
// and -orphan-snapshots both reach the DELETE query string, so the server-side
// gate and the snapshot cleanup both see the client's intent.
func TestDeleteForceAndOrphanSnapshotsSendBothOptIns(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "delete", "-force", "-orphan-snapshots", "sb-7")
	if code != options.ExitOK {
		t.Fatalf("delete -force -orphan-snapshots exited %d (stderr %q)", code, stderr)
	}
	if got, want := f.last(t).query, "deleteOrphanSnapshots=true&force=true"; got != want {
		t.Errorf("delete query = %q, want %q", got, want)
	}
}

// TestDeleteOrphanSnapshotsFlag pins the query parameter: present when asked,
// absent (not "false") when not asked.
//
// MUTATION: always send deleteOrphanSnapshots → red on the absent case.
func TestDeleteOrphanSnapshotsFlag(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f, addr := stoppedFixture(t)

		code, _, stderr := daemonCLI(t, f, addr, "delete", "-orphan-snapshots", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("delete -orphan-snapshots exited %d (stderr %q)", code, stderr)
		}
		if got, want := f.last(t).query, "deleteOrphanSnapshots=true"; got != want {
			t.Errorf("delete query = %q, want %q", got, want)
		}
	})

	t.Run("absent", func(t *testing.T) {
		f, addr := stoppedFixture(t)

		code, _, stderr := daemonCLI(t, f, addr, "delete", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("delete exited %d (stderr %q)", code, stderr)
		}
		if got := f.last(t).query; got != "" {
			t.Errorf("delete query = %q, want no query parameter when the flag is absent", got)
		}
	})
}

// TestDeleteJsonPrintsDaemonsResponse pins -json: the deleted sandbox is printed
// on stdout as JSON and nothing goes to stderr.
//
// MUTATION: print the confirmation under -json → red on stderr/stdout.
func TestDeleteJsonPrintsDaemonsResponse(t *testing.T) {
	f, addr := stoppedFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "delete", "sb-7", "-json")
	if code != options.ExitOK {
		t.Fatalf("delete -json exited %d (stderr %q)", code, stderr)
	}
	var got struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("delete -json printed something that is not JSON: %q (%v)", stdout, err)
	}
	if got.Name != "sb-7" || got.Status != "stopped" {
		t.Errorf("delete -json printed %+v, want the deleted sandbox", got)
	}
	if stderr != "" {
		t.Errorf("delete -json wrote to stderr: %q", stderr)
	}
}

// TestDeleteUnknownSandboxFailsByTheDaemonsCode pins the missing-sandbox path:
// exit 1, the daemon's sandbox_not_found code on stderr, nothing on stdout.
//
// MUTATION: print "404 Not Found" instead of the code → red on the code assertion.
func TestDeleteUnknownSandboxFailsByTheDaemonsCode(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "delete", "sb-nope")
	if code != options.ExitFail {
		t.Fatalf("delete of a missing sandbox exited %d, want %d (stderr %q)",
			code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a failed delete printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "sandbox_not_found") {
		t.Errorf("refusal does not carry the daemon's code: %q", stderr)
	}
	if n := deleteCalls(f); n != 0 {
		t.Errorf("delete sent %d DELETE request(s) after the lookup failed, want 0", n)
	}
}

// TestDeleteRouteErrorSurfacesDaemonCode pins the DELETE route's own error path
// when the lookup succeeded and the delete was refused.
func TestDeleteRouteErrorSurfacesDaemonCode(t *testing.T) {
	f, addr := stoppedFixture(t)
	f.deleteError = func(w http.ResponseWriter) {
		respondError(w, http.StatusNotFound, "sandbox_not_found", "sandbox not found")
	}

	code, stdout, stderr := daemonCLI(t, f, addr, "delete", "sb-7")
	if code != options.ExitFail {
		t.Fatalf("delete exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a failed delete printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "sandbox_not_found") {
		t.Errorf("refusal does not carry the daemon's code: %q", stderr)
	}
}

// TestSandboxDeleteMatchesTopLevel pins the group spelling's parity: same guard,
// same wire route, same confirmation.
func TestSandboxDeleteMatchesTopLevel(t *testing.T) {
	t.Run("stopped", func(t *testing.T) {
		f, addr := stoppedFixture(t)

		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "delete", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("sandbox delete exited %d (stderr %q)", code, stderr)
		}
		if stdout != "" {
			t.Errorf("sandbox delete printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "deleted") {
			t.Errorf("sandbox delete confirmation = %q, want it to say deleted", stderr)
		}
		if last := f.last(t); last.method != http.MethodDelete || last.path != "/v2/sandboxes/sb-7" {
			t.Errorf("sandbox delete sent %s %s, want DELETE /v2/sandboxes/sb-7", last.method, last.path)
		}
	})

	t.Run("running refused", func(t *testing.T) {
		f, addr := newDaemonFixture(t)

		code, _, stderr := daemonCLI(t, f, addr, "sandbox", "delete", "sb-7")
		if code != options.ExitFail {
			t.Fatalf("sandbox delete of a running sandbox exited %d, want %d (stderr %q)",
				code, options.ExitFail, stderr)
		}
		if !strings.Contains(stderr, `sandbox "sb-7" is running`) {
			t.Errorf("refusal = %q, want it to name the running sandbox", stderr)
		}
		if n := deleteCalls(f); n != 0 {
			t.Errorf("sandbox delete sent %d DELETE request(s), want 0", n)
		}
	})

	t.Run("force", func(t *testing.T) {
		f, addr := newDaemonFixture(t)

		code, _, stderr := daemonCLI(t, f, addr, "sandbox", "delete", "-force", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("sandbox delete -force exited %d (stderr %q)", code, stderr)
		}
		if n := deleteCalls(f); n != 1 {
			t.Errorf("sandbox delete -force sent %d DELETE request(s), want 1", n)
		}
	})
}

// TestDeleteHelpPages pins the verb's page and the group's page: both document
// the verb's flags, and the DocFor table has entries under both keys.
func TestDeleteHelpPages(t *testing.T) {
	if _, ok := help.DocFor["delete"]; !ok {
		t.Error(`"delete" has no help.DocFor entry`)
	}
	if _, ok := help.DocFor["sandbox delete"]; !ok {
		t.Error(`"sandbox delete" has no help.DocFor entry`)
	}

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"top-level", []string{"delete", "-h"}, "aiboxd delete"},
		{"sandbox group", []string{"sandbox", "delete", "-h"}, "aiboxd sandbox delete"},
		{"sandbox help", []string{"sandbox", "help", "delete"}, "aiboxd sandbox delete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			code, stdout, stderr := daemonCLI(t, f, addr, tc.args...)
			if code != options.ExitOK {
				t.Fatalf("%v exited %d (stderr %q)", tc.args, code, stderr)
			}
			if got := testhelp.SectionBody(t, stdout, "NAME"); !strings.Contains(got, tc.want) {
				t.Errorf("%v NAME = %q, want %q", tc.args, got, tc.want)
			}
			opts := testhelp.SectionBody(t, stdout, "OPTIONS")
			for _, flag := range []string{"force", "orphan-snapshots", "json", "http"} {
				if !strings.Contains(opts, "-"+flag) {
					t.Errorf("%v OPTIONS does not document -%s:\n%s", tc.args, flag, opts)
				}
			}
		})
	}
}
