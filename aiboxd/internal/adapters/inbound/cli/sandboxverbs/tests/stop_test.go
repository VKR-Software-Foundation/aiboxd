package tests

import (
	"context"
	"io"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	root "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	svdeps "aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	svinvoke "aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
	svverbs "aiboxd/internal/adapters/inbound/cli/sandboxverbs/verbs"
	"aiboxd/internal/domain/sandbox"
)

// TestDemoStopRefusesNilWiring: the exported demo seam must answer a nil wiring
// with the missing-use-case error, not a panic, so a caller that forgets to bind
// the stop use case gets a clean failure instead of crashing the process.
func TestDemoStopRefusesNilWiring(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)
	for name, w := range map[string]*svinvoke.DemoWiring{
		"nil wiring": nil,
		"nil Stop":   {},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errb strings.Builder
			code, err := root.DemoStop(t.Context(), &options.Options{}, *deps, repo, w, sb.ID(), &out, &errb)
			if code != options.ExitFail {
				t.Fatalf("DemoStop with %s exited %d, want %d", name, code, options.ExitFail)
			}
			if err == nil {
				t.Fatalf("DemoStop with %s returned no error", name)
			}
			if !strings.Contains(err.Error(), "has no use case bound") {
				t.Errorf("DemoStop error = %q, want the missing-use-case message", err)
			}
		})
	}
}

// TestSandboxStopAnswersAnUnknownNameFromTheRepo is stop's contract for a name
// this process does not hold. Because the repo is process-local, `sandbox stop`
// on any name from an earlier invocation is exactly this case, and the answer
// must be the repo's not-found rather than a failure of the wiring: spawning
// nothing and naming the sandbox.
//
// The use case is bound on the invocation, not built by the body, so the test
// proves the body never called it by failing the seam.
//
// MUTATION: call the use case before the repo lookup -> red, because nothing
// exists to acquire a lock on and the body reports the seam instead of the name.
func TestSandboxStopAnswersAnUnknownNameFromTheRepo(t *testing.T) {
	prevRepo := svdeps.GroupRepo
	t.Cleanup(func() { svdeps.GroupRepo = prevRepo })
	svdeps.GroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }

	inv := &svinvoke.Invocation{
		Verb:    "stop",
		Options: &options.Options{},
		Repo:    sandbox.NewRepo(),
		Args:    []string{"sb-missing"},
		Stdout:  io.Discard,
		Stderr:  io.Discard,
		Stop: func(context.Context, string) error {
			t.Error("the stop use case ran for a name the repo does not hold")
			return nil
		},
	}
	_, err := svverbs.RunStop(context.Background(), inv)
	if err == nil {
		t.Fatal("stop of an unknown name returned no error")
	}
	if !strings.Contains(err.Error(), "sb-missing") {
		t.Errorf("stop's error does not name the sandbox: %v", err)
	}
}

// TestSandboxStopWritesNothingToStdout is the same rule at stop: a stop is a
// state change a script re-runs, and the confirmation is for the person, so stdout
// stays empty.
//
// MUTATION: write "stopped sb-1" to stdout -> red. Write nothing anywhere -> red
// on the stderr half.
func TestSandboxStopWritesNothingToStdout(t *testing.T) {
	_, sb := seededSandbox(t)
	code, out, stderr := runSandbox(t, "sandbox-dev", "stop", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("stop exited %d (stdout %q stderr %q)", code, out, stderr)
	}
	if out != "" {
		t.Errorf("stop wrote %q to stdout; stdout carries only what a script consumes", out)
	}
	if !strings.Contains(stderr, sb.ID()) {
		t.Errorf("stop's stderr does not name the sandbox it stopped: %q", stderr)
	}
}

// TestSandboxStopJSONEmitsTheRecord is stop's -json: the same record shape list and
// get emit, so a script has one shape to parse across the group.
//
// MUTATION: emit nothing under -json -> red on the decode. Emit the record on
// stderr -> red, because stdout is empty. Drop `-json` from the stop verb's
// registration -> the invocation is a usage error and reds.
func TestSandboxStopJSONEmitsTheRecord(t *testing.T) {
	_, sb := seededSandbox(t)
	want := jsonRecord{
		ID:     sb.ID(),
		State:  sandbox.StateStopped.String(),
		Image:  sb.Image().String(),
		IP:     sb.Attachment().IP(),
		Memory: int(sb.MemoryMiB()),
		VCPUs:  int(sb.VCPUs()),
	}

	code, out, stderr := runSandbox(t, "sandbox-dev", "stop", sb.ID(), "-json")
	if code != options.ExitOK {
		t.Fatalf("stop -json exited %d (stdout %q stderr %q)", code, out, stderr)
	}
	got := decodeRecord(t, out)
	if got.ID != want.ID || got.State != want.State {
		t.Errorf("stop -json = %+v, want id %q in state %q", got, want.ID, want.State)
	}
	if got != want {
		t.Errorf("stop -json = %+v, want the record list would print for this sandbox: %+v",
			got, want)
	}
}

// TestSandboxStopIsIdempotent is the other invariant the old demo proved. The
// SECOND stop must be a no-op that succeeds, because a retried stop is not an
// error.
//
// Both stops go through the VERB. The earlier version called
// sandbox.NewStopSandbox directly for both, which proved the use case and not the
// verb: a verb that always printed state=stopped, or that re-read the aggregate
// before stopping, stayed green.
//
// THE ASSERTION IS ON STDERR, and that is the S5 change: stop's stdout is empty so
// a script can treat it as data, and the sentence that names the state it reached
// is human confirmation, so it goes to stderr. The claim itself is unchanged —
// state=stopped after the first stop AND the second — only the stream it is read
// from.
//
// MUTATION: refuse a stop of an already-stopped sandbox -> red on the second
// invocation. Read the sandbox BEFORE running the use case -> the first
// invocation reports state=ready and reds. Put that sentence back on stdout -> red
// on the empty-stdout assertion.
func TestSandboxStopIsIdempotent(t *testing.T) {
	_, sb := seededSandbox(t)

	code, stdout, stderr := runSandbox(t, "sandbox-dev", "stop", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("the first stop exited %d (stdout %q stderr %q)", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("the first stop wrote %q to stdout; the confirmation belongs on stderr", stdout)
	}
	if !strings.Contains(stderr, "state=stopped") {
		t.Fatalf("the first stop reported %q on stderr, want the reached state=stopped", stderr)
	}
	code, stdout, stderr = runSandbox(t, "sandbox-dev", "stop", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("the second stop exited %d, want %d: stop is idempotent (stdout %q stderr %q)",
			code, options.ExitOK, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("the second stop wrote %q to stdout; the confirmation belongs on stderr", stdout)
	}
	if !strings.Contains(stderr, "state=stopped") {
		t.Errorf("the second stop reported %q on stderr, want the reached state=stopped", stderr)
	}
	if got := sb.State(); got != sandbox.StateStopped {
		t.Errorf("the sandbox is %v after two stops, want stopped", got)
	}
}
