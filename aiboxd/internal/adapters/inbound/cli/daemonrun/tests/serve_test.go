package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/outbound/fake"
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
	err := daemonrun.ServeHTTP(context.Background(), daemonrun.ServeConfig{
		Addr:        "127.0.0.1:0",
		Images:      daemon.ImageMapSource{},
		BackendName: options.BackendReal,
		GIDPolicy:   kernel.GIDRoot,
		ChrootBase:  base,
	})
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

// TestServeHTTPRejectsGuestWiringWithoutMachines: when the chosen backend wires
// a guest fs/stdin adapter, ServeHTTP must refuse a missing machine registry
// with an error instead of panicking inside SetFileSystem/SetStdinWriter or
// silently dropping the wiring. The refusal must come before the chroot-base
// lock and before net.Listen: the address here is unlistenable, so a listener
// attempt would surface as a listen error instead of the registry error.
func TestServeHTTPRejectsGuestWiringWithoutMachines(t *testing.T) {
	base := t.TempDir()
	rec := fake.NewRecorder()
	agent := fake.NewAgent(rec)
	err := daemonrun.ServeHTTP(context.Background(), daemonrun.ServeConfig{
		Addr:        "127.0.0.1:-1",
		Images:      daemon.ImageMapSource{},
		Deps:        sandbox.Deps{},
		CmdDeps:     cmdp.Deps{Control: agent},
		SnapDeps:    snapshot.Deps{},
		BackendName: options.BackendReal,
		GIDPolicy:   kernel.GIDRoot,
		AuthToken:   "test-token",
		ChrootBase:  base,
	})
	if err == nil {
		t.Fatal("serveHTTP accepted real guest wiring with nil Machines")
	}
	if !strings.Contains(err.Error(), "machine registry") {
		t.Fatalf("serveHTTP error %q does not name the machine registry", err)
	}
	if strings.Contains(err.Error(), "listen on") {
		t.Fatalf("serveHTTP reached net.Listen before refusing the missing machine registry: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(base, options.LockFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("serveHTTP created %s before refusing the missing machine registry (stat err %v)",
			options.LockFileName, statErr)
	}
}
