package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/statuscmd"
	"aiboxd/internal/adapters/outbound/fake"
	"context"
	"os"
	"strings"
	"testing"
)

// realFlagSet parses a flag line into the options.Options registerFlags returned,
// failing the test on a parse error so an assertion is about validate and the
// wiring and not about argv.
//
// It runs the SAME post-parse resolution options.ResolveConfig runs (resolveDefaultAssets),
// because that is where a default asset path stops being root-relative
// (assetroot.go). A helper that only parsed would assert against values the
// binary never sees.
func realFlagSet(t *testing.T, args ...string) *options.Options {
	t.Helper()
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("Parse(%v): %v", args, err)
	}
	if err := o.ResolveDefaultAssets(); err != nil {
		t.Fatalf("resolveDefaultAssets(%v): %v", args, err)
	}
	return o
}

// readFile reads a repository file, failing the test when it is missing. Used
// for the assertions about files this change edits but the Go compiler never
// sees (the Makefile, the conformance driver).
func readFileTest(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// runStatus runs `aiboxd status <args...>` in-process and returns its exit code
// and streams. This package must not import the root dispatcher, so the verb is
// reached through the package that owns it.
func runStatus(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	t.Cleanup(options.SetTestDefaultConfigPath(""))
	var out, errb strings.Builder
	code = statuscmd.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// withTokenPath points the token file at a test-chosen path. The default
// (/var/lib/aiboxd/token) lives in root's state directory; a test needs the
// path inside t.TempDir().
func withTokenPath(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(options.SetTestTokenPath(path))
}

// fakeAdapters is the in-memory adapter set ONE recorder shared by all four, which
// is what the fake backend wires: ordering assertions across Adapters only work if
// every double appends to the same log.
func fakeAdapters() backend.Adapters {
	rec := fake.NewRecorder()
	return backend.Adapters{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Store:     fake.NewArtifactStore(rec),
		Agent:     fake.NewAgent(rec),
		Snapshots: fake.NewSnapshotStore(rec),
	}
}

// orphanSweeperStub is a scripted OrphanSweeper that records how often it was
// asked to sweep.
type orphanSweeperStub struct {
	calls int
	err   error
}

func (s *orphanSweeperStub) SweepOrphans(ctx context.Context, log func(string, ...any)) (int, int, int, error) {
	s.calls++
	if log != nil {
		log("stub sweep reached")
	}
	return 2, 1, 0, s.err
}

var _ backend.OrphanSweeper = (*orphanSweeperStub)(nil)
