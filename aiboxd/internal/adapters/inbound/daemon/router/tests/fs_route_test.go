package tests

import (
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/domain/sandbox"
)

// TestFsRoutesAreMarkedInTheRouteTable pins the single source of "this route's
// body is a guest file-system payload": the FS field on the route table entry.
// Every registered route whose path is one of the three fs paths must report
// IsFsRoute true, and every other route false, because IsFsRoute gates the
// router's body cap and read deadline.
func TestFsRoutesAreMarkedInTheRouteTable(t *testing.T) {
	srv := daemon.NewSandboxServer(
		new(sandbox.CreateSandbox),
		sandbox.NewRepo(),
		daemon.ImageMapSource{Images: map[string]string{"universal:latest": "alpine:3.20"}},
		daemon.ServerOptions{AuthToken: testToken},
	)
	fsPatterns := map[string]bool{
		"/v2/sandboxes/sessions/{sessionID}/fs/write": true,
		"/v2/sandboxes/sessions/{sessionID}/fs/read":  true,
		"/v2/sandboxes/sessions/{sessionID}/fs/mkdir": true,
	}
	seenFs := 0
	seenNonFs := 0
	for _, rt := range srv.Routes() {
		if fsPatterns[rt.Pattern] {
			if !rt.IsFsRoute() {
				t.Errorf("route %s %s: IsFsRoute() = false, want true", rt.Method, rt.Pattern)
			}
			seenFs++
			continue
		}
		if rt.IsFsRoute() {
			t.Errorf("route %s %s: IsFsRoute() = true, want false", rt.Method, rt.Pattern)
		}
		seenNonFs++
	}
	if seenFs != len(fsPatterns) {
		t.Fatalf("found %d of the %d fs routes in the table", seenFs, len(fsPatterns))
	}
	if seenNonFs == 0 {
		t.Fatal("no non-fs routes in the table; the false half would pass vacuously")
	}
}
