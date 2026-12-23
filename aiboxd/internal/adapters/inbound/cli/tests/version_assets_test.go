package tests

import (
	"testing"

	"aiboxd/internal/adapters/inbound/cli/versioncmd"
	"aiboxd/internal/adapters/outbound/host/assets"
)

// TestAssetVersionsMatchTheInstaller pins the daemon's reported asset versions to
// the installer's own.
//
// THE DRIFT IT STOPS is concrete: `aiboxd version` prints firecrackerVersion and
// kataVersion, and the installer attaches its SHA-256 pins to the SAME versions.
// If one side moves and the other does not, the report names a release whose hash
// the installer does not check — and the first symptom is a 404 or a checksum
// failure from an upstream mirror, far from the edit that caused it.
//
// The two literals stay duplicated rather than imported (see version.go: pulling
// the installer into the daemon for two strings is not worth its dependency
// surface), so this test is what makes the duplication safe: an import would make
// the drift impossible, and this makes it a red test instead of a silent one.
func TestAssetVersionsMatchTheInstaller(t *testing.T) {
	if got, want := versioncmd.FirecrackerVersion, assets.FirecrackerVersion(); got != want {
		t.Errorf("the daemon reports firecracker %s; the installer pins %s", got, want)
	}
	if got, want := versioncmd.KataVersion, assets.KataVersion(); got != want {
		t.Errorf("the daemon reports kata %s; the installer pins %s", got, want)
	}
}
