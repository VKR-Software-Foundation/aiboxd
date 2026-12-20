package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"encoding/json"
	"net/http"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// TestDefaultWorkingDirectoryIsOneConstant pins that the working directory the
// HTTP layer SERVES is the one internal/shared/kernel defines, so there is exactly one literal
// in the module.
//
// It is asserted from the HTTP layer's own output — the session.cwd a create
// returns — and not by reading defaultCwd, because reading the identifier back
// would pass no matter which literal it held. kernel.DefaultWorkingDir is also
// what internal/adapters/outbound/artifacts materialises inside every artifact, and
// internal/adapters/inbound/daemon must not import that package (TestDaemonImportsOnlyItsAllowedSlices), so the
// constant lives in internal/shared/kernel and both reference it.
//
// The value must match domain's non-empty, or the assertion would pass on two
// empty strings. A literal duplicated as "/vercel/sandbox" elsewhere in this
// package instead of the identifier would still pass THIS test, which is why
// TestNoDuplicateWorkingDirLiteral below parses the source as well.
func TestDefaultWorkingDirectoryIsOneConstant(t *testing.T) {
	if kernel.DefaultWorkingDir == "" {
		t.Fatal("kernel.DefaultWorkingDir is empty; the assertion below would be vacuous")
	}

	h := newHarness(t)
	rec := h.post(t, "/v3/sandboxes", createBody("cwd-const"))
	if rec.Code != http.StatusOK {
		t.Fatalf("create: status = %d; body %s", rec.Code, rec.Body.String())
	}

	var body daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("create: unmarshal: %v", err)
	}
	if got := body.Session.Cwd; got != kernel.DefaultWorkingDir {
		t.Fatalf("session.cwd = %q, want kernel.DefaultWorkingDir (%q): the served default "+
			"and the directory the artifact materialises must be one value, or the SDK's "+
			"default exec chdirs into a directory the image does not contain",
			got, kernel.DefaultWorkingDir)
	}
}

// TestNoDuplicateWorkingDirLiteral is the second half of the one-constant rule:
// no non-test file in this package may spell the path out again.
//
// The served value could equal kernel.DefaultWorkingDir today and drift
// tomorrow if somebody adds a "/vercel/sandbox" literal next to it; this reads
// the package's own source, the same technique TestDaemonImportsOnlyItsAllowedSlices
// uses, and refuses any string literal equal to the path.
func TestNoDuplicateWorkingDirLiteral(t *testing.T) {
	if kernel.DefaultWorkingDir == "" {
		t.Fatal("kernel.DefaultWorkingDir is empty; this guard would compare against nothing")
	}

	files := walkNonTestGoFiles(t)
	if len(files) == 0 {
		t.Fatal("no non-test Go files found; the guard would pass on nothing")
	}

	sites := stringLiteralSites(t, files)
	if len(sites) == 0 {
		t.Fatal("no string literals parsed at all; the scanner is broken and would pass vacuously")
	}

	// Both the constant's declaration AND any other occurrence must be gone from
	// this package: a literal at a use site is a second source of truth even
	// while a constant exists.
	for _, s := range sites {
		if s.value == kernel.DefaultWorkingDir {
			t.Errorf("%s:%d hard-codes %q; use kernel.DefaultWorkingDir so the HTTP default and "+
				"the artifact's directory cannot drift", s.file, s.line, s.value)
		}
	}
}
