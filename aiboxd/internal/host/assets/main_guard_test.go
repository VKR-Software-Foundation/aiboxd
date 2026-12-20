package assetscmd

import (
	"os"
	"testing"
)

// TestMain makes it STRUCTURALLY IMPOSSIBLE for this package's tests to touch the
// operator's asset tree.
//
// The incident it exists for: a defect made parseGlobal return the -dir FLAG'S
// DEFAULT instead of its parsed value, so every test that passed `-dir
// <t.TempDir()>` ran against the relative path `assets` — the real tree — and
// TestFetchDryRunDownloadsNothing downloaded 1 GiB over it while a clean test
// removed it. The tests were correct; the subject was not; and nothing in the
// test process objected because the working directory was the package's.
//
// The fix is not "be careful": the test binary is moved into a throwaway
// directory before any test runs, so the RELATIVE default `assets` can only ever
// name a path under it. A relative path is still exactly as wrong as it was —
// the tests that assert -dir is honoured still catch that — but the blast radius
// is now an empty temp dir instead of the operator's tree.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "assets-test-cwd.")
	if err != nil {
		panic("create an isolated working directory for the test binary: " + err.Error())
	}
	if err := os.Chdir(dir); err != nil {
		panic("chdir to the isolated test working directory: " + err.Error())
	}

	code := m.Run()

	// Best-effort cleanup; a stray tree under /tmp is not worth failing a run
	// over, and the binary is about to exit anyway.
	os.RemoveAll(dir)
	os.Exit(code)
}
