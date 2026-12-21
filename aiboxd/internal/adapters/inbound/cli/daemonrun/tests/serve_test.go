package tests

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/daemon"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"
)

// TestServeHTTPRefusesAnEmptyToken is the wiring assertion: serveHTTP validates
// BEFORE it binds. A server that listened first and refused later would be
// reachable during the window.
//
// It is written against the entry point rather than a source scan because the
// failure it guards (auth checked after listen) is a behaviour: the refusal must
// come back from serveHTTP with no listener opened. A nil dependency is passed
// deliberately — if the token check ran after the dependencies were touched, the
// test would panic instead of failing cleanly, which is still red.
//
// The real backend and a REAL chroot base are passed here on purpose: with the
// token empty the auth refusal must fire BEFORE the chroot-base lock is taken, so
// no lock file may be created. A reordering that locked first would leave the
// file behind and redden the assertion below.
func TestServeHTTPRefusesAnEmptyToken(t *testing.T) {
	base := t.TempDir()
	err := daemonrun.ServeHTTP(nil, "127.0.0.1:0", nil, nil, nil, nil, daemon.ImageMapSource{},
		sandbox.Deps{}, cmdp.Deps{}, snapshot.Deps{}, options.BackendReal, kernel.GIDRoot, "", base, nil, nil)
	if err == nil {
		t.Fatal("serveHTTP accepted an empty token and would have bound a listener")
	}
	if !strings.Contains(err.Error(), "-auth-token") {
		t.Fatalf("serveHTTP error %q does not name -auth-token", err)
	}
	if _, statErr := os.Stat(filepath.Join(base, options.LockFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("serveHTTP created %s before refusing the missing token (stat err %v): the "+
			"auth refusal must come first", options.LockFileName, statErr)
	}
}
