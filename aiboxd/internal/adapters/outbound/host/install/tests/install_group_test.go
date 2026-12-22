package tests

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

// This file pins the Docker-style group access contract of a live install:
// the `aiboxd` group is created when absent, the token file is generated (or
// upgraded) root:aiboxd 0640 so group members can read it, and the operator is
// told once how to join the group. A staged -destdir install does none of it.

type chownRecord struct {
	path     string
	uid, gid int
}

type chmodRecord struct {
	path string
	mode os.FileMode
}

type groupSeam struct {
	lookupCalls []string
	addCalls    []string
	chowns      []chownRecord
	chmods      []chmodRecord
	order       []string
	gid         int
	exists      bool
	addErr      error
	lookupErr   error
	owner       func(os.FileInfo) (int, bool)
}

func (s *groupSeam) install(t *testing.T, opts *install.Opts) {
	t.Helper()
	opts.LookupGroup = func(name string) (int, error) {
		s.lookupCalls = append(s.lookupCalls, name)
		if s.exists {
			return s.gid, nil
		}
		if s.lookupErr != nil {
			return 0, s.lookupErr
		}
		return 0, os.ErrNotExist
	}
	opts.GroupAdd = func(name string) error {
		s.addCalls = append(s.addCalls, name)
		if s.addErr != nil {
			return s.addErr
		}
		s.exists = true
		return nil
	}
	opts.FS = &install.FSOps{
		Owner: func(fi os.FileInfo) (int, bool) {
			if s.owner != nil {
				return s.owner(fi)
			}
			return 0, true
		},
		Fchown: func(f *os.File, uid, gid int) error {
			path := f.Name()
			s.chowns = append(s.chowns, chownRecord{path: path, uid: uid, gid: gid})
			s.order = append(s.order, "chown:"+path)
			return nil
		},
		Chmod: func(f *os.File, mode os.FileMode) error {
			path := f.Name()
			s.chmods = append(s.chmods, chmodRecord{path: path, mode: mode})
			s.order = append(s.order, "chmod:"+path)
			return f.Chmod(mode)
		},
	}
}

func isTokenSeamPath(path, token string) bool {
	if path == token {
		return true
	}
	return filepath.Dir(path) == filepath.Dir(token) &&
		strings.HasPrefix(filepath.Base(path), ".aiboxd-token-")
}

func assertChown(t *testing.T, calls []chownRecord, token string, uid, gid int) {
	t.Helper()
	for _, c := range calls {
		if isTokenSeamPath(c.path, token) && c.uid == uid && c.gid == gid {
			return
		}
	}
	t.Errorf("chown calls = %+v, want token %s -> %d:%d", calls, token, uid, gid)
}

func assertChmod(t *testing.T, calls []chmodRecord, token string, mode os.FileMode) {
	t.Helper()
	for _, c := range calls {
		if isTokenSeamPath(c.path, token) && c.mode == mode {
			return
		}
	}
	t.Errorf("chmod calls = %+v, want token %s -> %04o", calls, token, mode)
}

func assertChmodBeforeChown(t *testing.T, events []string, token string) {
	t.Helper()
	chmodIdx, chownIdx := -1, -1
	for i, ev := range events {
		kind, path, ok := strings.Cut(ev, ":")
		if !ok || !isTokenSeamPath(path, token) {
			continue
		}
		switch kind {
		case "chmod":
			chmodIdx = i
		case "chown":
			chownIdx = i
		}
	}
	if chmodIdx < 0 || chownIdx < 0 || chmodIdx > chownIdx {
		t.Errorf("token mode/ownership order = %q, want chmod before chown", events)
	}
}

// TestInstallLiveCreatesGroupAndToken: a live install whose LookupGroup says
// the group is absent runs groupadd --force aiboxd and creates the token file
// as 32 random bytes hex-encoded with a trailing newline, chowned root:aiboxd
// and chmod 0640. The token exists before systemd activation.
func TestInstallLiveCreatesGroupAndToken(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 4242, exists: false}
	seam.install(t, opts)
	t.Setenv("SUDO_USER", "alice")

	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		if len(args) > 0 && args[0] == "enable" {
			token := filepath.Join(opts.StateDir, "token")
			if _, err := os.Stat(token); err != nil {
				t.Errorf("enable ran before the token existed at %s: %v", token, err)
			}
		}
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if !slices.Equal(seam.addCalls, []string{"aiboxd"}) {
		t.Errorf("GroupAdd calls = %q, want [aiboxd]", seam.addCalls)
	}
	if !slices.Contains(systemdCalls, "enable "+filepath.Join(opts.UnitDir, "aiboxd.service")) {
		t.Errorf("systemctl calls = %q, want enable of the installed unit", systemdCalls)
	}

	token := filepath.Join(opts.StateDir, "token")
	body := string(readFile(t, token))
	if !strings.HasSuffix(body, "\n") {
		t.Fatalf("token file %q has no trailing newline", body)
	}
	if strings.Count(body, "\n") != 1 {
		t.Errorf("token file has %d newlines, want 1: %q", strings.Count(body, "\n"), body)
	}
	hexBody := strings.TrimSuffix(body, "\n")
	if len(hexBody) != 64 {
		t.Errorf("token hex length = %d, want 64 (32 bytes): %q", len(hexBody), hexBody)
	}
	raw, err := hex.DecodeString(hexBody)
	if err != nil || len(raw) != 32 {
		t.Errorf("token is not 32 hex-encoded bytes: %q (%v)", hexBody, err)
	}
	if fi, err := os.Stat(token); err != nil {
		t.Fatalf("stat token: %v", err)
	} else if fi.Mode().Perm() != 0o640 {
		t.Errorf("token mode = %04o, want 0640", fi.Mode().Perm())
	}
	assertChown(t, seam.chowns, token, 0, 4242)
	assertChmod(t, seam.chmods, token, 0o640)
	assertChmodBeforeChown(t, seam.order, token)
}

// TestInstallLivePreservesExistingTokenAndFixesOwnershipMode: on an upgrade the
// daemon may already have generated the token 0600 root:root. Install keeps its
// contents and fixes ownership to root:aiboxd and mode 0640.
func TestInstallLivePreservesExistingTokenAndFixesOwnershipMode(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 4242, exists: true}
	seam.install(t, opts)

	token := filepath.Join(opts.StateDir, "token")
	if err := os.MkdirAll(filepath.Dir(token), 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	const existing = "existing-secret-token\n"
	if err := os.WriteFile(token, []byte(existing), 0o600); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if got := string(readFile(t, token)); got != existing {
		t.Errorf("install overwrote the existing token: %q", got)
	}
	if fi, err := os.Stat(token); err != nil {
		t.Fatalf("stat token: %v", err)
	} else if fi.Mode().Perm() != 0o640 {
		t.Errorf("token mode = %04o, want 0640", fi.Mode().Perm())
	}
	assertChown(t, seam.chowns, token, 0, 4242)
	assertChmod(t, seam.chmods, token, 0o640)
	assertChmodBeforeChown(t, seam.order, token)
	if len(seam.addCalls) != 0 {
		t.Errorf("GroupAdd called for an existing group: %q", seam.addCalls)
	}
}

// TestInstallLiveExistingGroupSkipsGroupAdd: a group that already exists is
// looked up and used as-is; groupadd is never called.
func TestInstallLiveExistingGroupSkipsGroupAdd(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 5555, exists: true}
	seam.install(t, opts)

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if len(seam.addCalls) != 0 {
		t.Errorf("GroupAdd calls = %q, want none", seam.addCalls)
	}
	assertChown(t, seam.chowns, filepath.Join(opts.StateDir, "token"), 0, 5555)
}

// TestStagedInstallSkipsGroupAndTokenWork: a -destdir install is not live and
// must not look up or create the group, write a token, or print the usermod
// instruction.
func TestStagedInstallSkipsGroupAndTokenWork(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	lookupCalled, addCalled := false, false
	opts.LookupGroup = func(string) (int, error) {
		lookupCalled = true
		return 0, os.ErrNotExist
	}
	opts.GroupAdd = func(string) error {
		addCalled = true
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("staged install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if lookupCalled || addCalled {
		t.Errorf("staged install touched group work: lookup=%v add=%v", lookupCalled, addCalled)
	}
	token := filepath.Join(dest, "var/lib/aiboxd/token")
	if _, err := os.Lstat(token); !os.IsNotExist(err) {
		t.Errorf("staged install created token %s: %v", token, err)
	}
	if strings.Contains(out.String(), "usermod") || strings.Contains(out.String(), "aiboxd group access") {
		t.Errorf("staged install printed the group instruction:\n%s", out.String())
	}
}

// TestInstallLiveMissingGroupaddWarnsAndContinues: an absent groupadd binary is
// not fatal. The install warns naming groupadd, continues to systemd
// activation, and leaves the token to the daemon (no group access possible).
func TestInstallLiveMissingGroupaddWarnsAndContinues(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{
		exists: false,
		addErr: fmt.Errorf("groupadd unavailable: %w", exec.ErrNotFound),
	}
	seam.install(t, opts)
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitOK, out.String(), errb.String())
	}
	msg := errb.String()
	if !strings.Contains(msg, "groupadd") {
		t.Errorf("warning does not name groupadd:\n%s", msg)
	}
	if len(systemdCalls) == 0 {
		t.Errorf("install did not continue to systemd activation after missing groupadd")
	}
	token := filepath.Join(opts.StateDir, "token")
	if _, err := os.Lstat(token); !os.IsNotExist(err) {
		t.Errorf("install created token %s despite skipped group setup: %v", token, err)
	}
	if strings.Contains(out.String(), "usermod") {
		t.Errorf("install printed the usermod instruction without group access:\n%s", out.String())
	}
}

// TestInstallLiveGroupaddFailureStopsBeforeSystemd: any groupadd failure other
// than a missing binary fails the install before systemctl runs and leaves no
// token.
func TestInstallLiveGroupaddFailureStopsBeforeSystemd(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{
		exists: false,
		addErr: errors.New("groupadd boom"),
	}
	seam.install(t, opts)
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	if !strings.Contains(msg, "groupadd") || !strings.Contains(msg, "groupadd boom") {
		t.Errorf("failure does not name the groupadd error:\n%s", msg)
	}
	if len(systemdCalls) != 0 {
		t.Errorf("install called systemctl despite groupadd failure: %q", systemdCalls)
	}
	token := filepath.Join(opts.StateDir, "token")
	if _, err := os.Lstat(token); !os.IsNotExist(err) {
		t.Errorf("install created token %s despite groupadd failure: %v", token, err)
	}
}

// TestInstallLiveGroupInstructionUser: the one-time instruction names SUDO_USER
// when it is a real user, and prints the literal $USER otherwise (empty or
// root), so the operator's shell expands it.
func TestInstallLiveGroupInstructionUser(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sudoUser string
		want     string
	}{
		{name: "SUDO_USER set", sudoUser: "alice", want: "alice"},
		{name: "SUDO_USER empty prints $USER", sudoUser: "", want: "$USER"},
		{name: "SUDO_USER root prints $USER", sudoUser: "root", want: "$USER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SUDO_USER", tc.sudoUser)
			assets := seedInstallAssets(t)
			bin := writeStandInBinary(t)
			opts := liveInstallOptions(t, assets, bin)
			seam := &groupSeam{gid: 4242, exists: true}
			seam.install(t, opts)

			var out, errb bytes.Buffer
			if code := install.Run(opts, &out, &errb); code != install.ExitOK {
				t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
			}
			msg := out.String()
			for _, want := range []string{
				"aiboxd group access: add your user with",
				"  sudo usermod -aG aiboxd " + tc.want,
				"then re-login (or run `newgrp aiboxd`) so client commands work without sudo.",
				"warning:",
				"bearer credential",
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("stdout does not contain %q:\n%s", want, msg)
				}
			}
		})
	}
}

// TestInstallLiveGroupLookupErrorIsFatal: only a missing group (UnknownGroupError
// or os.ErrNotExist) means "create it". Any other lookup failure must fail the
// install instead of silently attempting groupadd.
func TestInstallLiveGroupLookupErrorIsFatal(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 4242, lookupErr: errors.New("lookup boom")}
	seam.install(t, opts)
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := errb.String(); !strings.Contains(msg, "lookup boom") || !strings.Contains(msg, "aiboxd") {
		t.Errorf("failure does not name the group lookup error:\n%s", msg)
	}
	if len(seam.addCalls) != 0 {
		t.Errorf("GroupAdd called despite a non-absent lookup error: %q", seam.addCalls)
	}
	if len(systemdCalls) != 0 {
		t.Errorf("install called systemctl despite the group lookup failure: %q", systemdCalls)
	}
	token := filepath.Join(opts.StateDir, "token")
	if _, err := os.Lstat(token); !os.IsNotExist(err) {
		t.Errorf("install created token %s despite the group lookup failure: %v", token, err)
	}
}

// TestInstallLiveUnknownGroupErrorTriggersGroupAdd: os/user reports an absent
// group as user.UnknownGroupError; that specific error still triggers groupadd.
func TestInstallLiveUnknownGroupErrorTriggersGroupAdd(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 777, exists: false, lookupErr: user.UnknownGroupError("aiboxd")}
	seam.install(t, opts)

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\n%s%s", code, out.String(), errb.String())
	}
	if !slices.Equal(seam.addCalls, []string{"aiboxd"}) {
		t.Errorf("GroupAdd calls = %q, want [aiboxd]", seam.addCalls)
	}
	assertChown(t, seam.chowns, filepath.Join(opts.StateDir, "token"), 0, 777)
}

// TestInstallLiveRefusesNonRootStateDir: the token's directory must be owned by
// root; a directory owned by another uid is refused before any token write.
func TestInstallLiveRefusesNonRootStateDir(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{
		gid:    4242,
		exists: true,
		owner:  func(os.FileInfo) (int, bool) { return 1000, true },
	}
	seam.install(t, opts)
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	if !strings.Contains(msg, "root") || !strings.Contains(msg, "uid 1000") || !strings.Contains(msg, opts.StateDir) {
		t.Errorf("failure does not name the non-root state directory owner:\n%s", msg)
	}
	token := filepath.Join(opts.StateDir, "token")
	if _, err := os.Lstat(token); !os.IsNotExist(err) {
		t.Errorf("install created token %s under a non-root state dir: %v", token, err)
	}
	if len(systemdCalls) != 0 {
		t.Errorf("install called systemctl despite the unsafe state dir: %q", systemdCalls)
	}
}

// TestInstallLiveRefusesWritableStateDir: a group- or world-writable state
// directory would let other users replace or read the token; it is refused.
func TestInstallLiveRefusesWritableStateDir(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 4242, exists: true}
	seam.install(t, opts)
	if err := os.MkdirAll(opts.StateDir, 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	if err := os.Chmod(opts.StateDir, 0o775); err != nil {
		t.Fatalf("chmod state dir: %v", err)
	}
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := errb.String()
	if !strings.Contains(msg, "writable") || !strings.Contains(msg, opts.StateDir) {
		t.Errorf("failure does not name the writable state directory:\n%s", msg)
	}
	token := filepath.Join(opts.StateDir, "token")
	if _, err := os.Lstat(token); !os.IsNotExist(err) {
		t.Errorf("install created token %s in a writable state dir: %v", token, err)
	}
	if len(systemdCalls) != 0 {
		t.Errorf("install called systemctl despite the writable state dir: %q", systemdCalls)
	}
}

// TestInstallLiveRefusesSymlinkToken: an existing token path that is a symlink
// must be refused without following it or changing its target.
func TestInstallLiveRefusesSymlinkToken(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 4242, exists: true}
	seam.install(t, opts)
	if err := os.MkdirAll(opts.StateDir, 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside-token")
	if err := os.WriteFile(outside, []byte("outside-secret\n"), 0o600); err != nil {
		t.Fatalf("seed outside token: %v", err)
	}
	token := filepath.Join(opts.StateDir, "token")
	if err := os.Symlink(outside, token); err != nil {
		t.Fatalf("symlink token: %v", err)
	}
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	msg := strings.ToLower(errb.String())
	if !strings.Contains(msg, "symlink") || !strings.Contains(errb.String(), token) {
		t.Errorf("failure does not name the symlinked token:\n%s", errb.String())
	}
	if got := string(readFile(t, outside)); got != "outside-secret\n" {
		t.Errorf("install changed the symlink target: %q", got)
	}
	if len(systemdCalls) != 0 {
		t.Errorf("install called systemctl despite the symlink token: %q", systemdCalls)
	}
}

// TestInstallLiveRefusesNonRegularToken: a directory (or any non-regular file)
// at the token path is refused instead of chowned or replaced.
func TestInstallLiveRefusesNonRegularToken(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 4242, exists: true}
	seam.install(t, opts)
	token := filepath.Join(opts.StateDir, "token")
	if err := os.MkdirAll(token, 0o755); err != nil {
		t.Fatalf("seed token directory: %v", err)
	}
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := errb.String(); !strings.Contains(msg, "not a regular file") || !strings.Contains(msg, token) {
		t.Errorf("failure does not name the non-regular token:\n%s", msg)
	}
	if len(systemdCalls) != 0 {
		t.Errorf("install called systemctl despite the non-regular token: %q", systemdCalls)
	}
}

// TestInstallLiveTokenSyncDirFailureRemovesToken: if the directory fsync after
// the token rename fails, the newly renamed token is removed rather than left
// behind as if the write succeeded.
func TestInstallLiveTokenSyncDirFailureRemovesToken(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	opts := liveInstallOptions(t, assets, bin)
	seam := &groupSeam{gid: 4242, exists: true}
	seam.install(t, opts)
	opts.FS.SyncDir = func(path string) error {
		if path == opts.StateDir {
			return errTestInjected
		}
		return nil
	}
	var systemdCalls []string
	opts.Systemd = func(args ...string) error {
		systemdCalls = append(systemdCalls, strings.Join(args, " "))
		return nil
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitFail {
		t.Fatalf("install exited %d, want %d\n%s%s", code, install.ExitFail, out.String(), errb.String())
	}
	if msg := errb.String(); !strings.Contains(msg, opts.StateDir) || !strings.Contains(msg, "injected") {
		t.Errorf("failure does not name the failed directory fsync:\n%s", msg)
	}
	token := filepath.Join(opts.StateDir, "token")
	if _, err := os.Lstat(token); !os.IsNotExist(err) {
		t.Errorf("token %s survived a failed directory fsync: %v", token, err)
	}
	if len(systemdCalls) != 0 {
		t.Errorf("install called systemctl despite the token fsync failure: %q", systemdCalls)
	}
}
