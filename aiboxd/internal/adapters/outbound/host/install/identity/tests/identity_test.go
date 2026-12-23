package tests

import (
	"bytes"
	"os/exec"
	"os/user"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install/identity"
	"aiboxd/internal/adapters/outbound/host/install/options"
)

func TestPrintGroupInstructionNamesGroupAndUser(t *testing.T) {
	t.Setenv("SUDO_USER", "alice")
	var buf bytes.Buffer
	identity.PrintGroupInstruction(&buf)
	out := buf.String()
	for _, want := range []string{
		"sudo usermod -aG aiboxd alice",
		"newgrp aiboxd",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("PrintGroupInstruction output missing %q:\n%s", want, out)
		}
	}
}

func TestEnsureGroupReturnsExistingGroup(t *testing.T) {
	opts := &options.Opts{
		LookupGroup: func(name string) (int, error) {
			if name != "aiboxd" {
				t.Fatalf("LookupGroup(%q), want aiboxd", name)
			}
			return 42, nil
		},
	}
	gid, ready, code := identity.EnsureGroup(opts, &bytes.Buffer{})
	if code != options.ExitOK || !ready || gid != 42 {
		t.Errorf("EnsureGroup = (gid %d, ready %v, code %d), want (42, true, %d)", gid, ready, code, options.ExitOK)
	}
}

func TestEnsureGroupAddsMissingGroup(t *testing.T) {
	added := false
	opts := &options.Opts{
		LookupGroup: func(name string) (int, error) {
			if !added {
				return 0, user.UnknownGroupError("aiboxd")
			}
			return 77, nil
		},
		GroupAdd: func(name string) error {
			if name != "aiboxd" {
				t.Fatalf("GroupAdd(%q), want aiboxd", name)
			}
			added = true
			return nil
		},
	}
	gid, ready, code := identity.EnsureGroup(opts, &bytes.Buffer{})
	if code != options.ExitOK || !ready || gid != 77 || !added {
		t.Errorf("EnsureGroup = (gid %d, ready %v, code %d, added %v), want (77, true, %d, true)",
			gid, ready, code, added, options.ExitOK)
	}
}

func TestEnsureGroupWarnsWhenGroupAddMissing(t *testing.T) {
	opts := &options.Opts{
		LookupGroup: func(string) (int, error) {
			return 0, user.UnknownGroupError("aiboxd")
		},
		GroupAdd: func(string) error {
			return exec.ErrNotFound
		},
	}
	var stderr bytes.Buffer
	gid, ready, code := identity.EnsureGroup(opts, &stderr)
	if code != options.ExitOK || ready || gid != 0 {
		t.Errorf("EnsureGroup = (gid %d, ready %v, code %d), want (0, false, %d)", gid, ready, code, options.ExitOK)
	}
	if !strings.Contains(stderr.String(), "groupadd not found") {
		t.Errorf("stderr = %q, want a groupadd-not-found warning", stderr.String())
	}
}
