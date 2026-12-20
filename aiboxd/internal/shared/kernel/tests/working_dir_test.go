package tests

import (
	"testing"

	"aiboxd/internal/shared/kernel"
)

// TestDefaultWorkingDirIsAbsolute pins the shape of the one working-directory
// constant every slice shares.
//
// The value itself is this backend's choice, not an observed Vercel response, so
// this test does not assert the literal: it asserts the two properties the rest
// of the tree depends on. It is non-empty (a guard that compared against an empty
// string would pass vacuously) and it is an absolute guest path (the artifact
// store creates it inside every image, and the SDK's default exec chdirs into
// it, both of which need a root-anchored path).
func TestDefaultWorkingDirIsAbsolute(t *testing.T) {
	if kernel.DefaultWorkingDir == "" {
		t.Fatal("DefaultWorkingDir is empty; the session default would name no directory")
	}
	if kernel.DefaultWorkingDir[0] != '/' {
		t.Fatalf("DefaultWorkingDir = %q, want an absolute path: the artifact store creates it "+
			"inside the image root and the SDK's default exec chdirs into it", kernel.DefaultWorkingDir)
	}
}
