package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/jail"
	"aiboxd/internal/domain/sandbox/model"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The confinement check reads /proc. These tests drive it against a fixture
// /proc tree through Checker.ProcRoot, so every property is exercised without
// root, a real chroot or a real VMM.

const (
	fixturePID   = 4321
	fixtureUID   = 1000
	fixtureGID   = 1000
	fixtureID    = "sb-1"
	selfMntNS    = "mnt:[4026531840]"
	processMntNS = "mnt:[4026532000]"
)

type procFixture struct {
	root     string
	pid      int
	hostTree string
}

func newProcFixture(t *testing.T) *procFixture {
	t.Helper()
	f := &procFixture{
		root:     t.TempDir(),
		pid:      fixturePID,
		hostTree: filepath.Join(t.TempDir(), "host-tree"),
	}
	if err := os.MkdirAll(f.hostTree, 0o755); err != nil {
		t.Fatalf("mkdir host tree: %v", err)
	}
	f.writeStatus(t, fixtureUID, fixtureGID)
	f.writeJailConfig(t)
	f.writeMountNS(t, processMntNS)
	f.writeSelfMountNS(t, selfMntNS)
	return f
}

func (f *procFixture) checker() *jail.Checker {
	c := jail.New(fixtureUID, fixtureGID)
	c.ProcRoot = f.root
	return c
}

func (f *procFixture) check() error {
	return f.checker().CheckConfinement(model.MachineRef(f.pid), fixtureID, f.hostTree)
}

func (f *procFixture) procDir() string {
	return filepath.Join(f.root, strconv.Itoa(f.pid))
}

func (f *procFixture) writeStatus(t *testing.T, uid, gid uint32) {
	t.Helper()
	dir := f.procDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir proc dir: %v", err)
	}
	f.writeStatusRaw(t,
		fmt.Sprintf("%d %d %d %d", uid, uid, uid, uid),
		fmt.Sprintf("%d %d %d %d", gid, gid, gid, gid))
}

// writeStatusRaw writes a /proc/<pid>/status whose Uid:/Gid: lines are the
// given strings, so a test can put a non-uniform or malformed id list there.
func (f *procFixture) writeStatusRaw(t *testing.T, uidLine, gidLine string) {
	t.Helper()
	dir := f.procDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir proc dir: %v", err)
	}
	content := fmt.Sprintf("Name:\tvmm\nUid:\t%s\nGid:\t%s\n", uidLine, gidLine)
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(content), 0o644); err != nil {
		t.Fatalf("write status: %v", err)
	}
}

func (f *procFixture) writeJailConfig(t *testing.T) {
	t.Helper()
	root := filepath.Join(f.procDir(), "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir jail root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write fc.json: %v", err)
	}
}

func (f *procFixture) writeMountNS(t *testing.T, target string) {
	t.Helper()
	nsDir := filepath.Join(f.procDir(), "ns")
	if err := os.MkdirAll(nsDir, 0o755); err != nil {
		t.Fatalf("mkdir proc ns: %v", err)
	}
	link := filepath.Join(nsDir, "mnt")
	_ = os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink process ns/mnt: %v", err)
	}
}

func (f *procFixture) writeSelfMountNS(t *testing.T, target string) {
	t.Helper()
	nsDir := filepath.Join(f.root, "self", "ns")
	if err := os.MkdirAll(nsDir, 0o755); err != nil {
		t.Fatalf("mkdir self ns: %v", err)
	}
	link := filepath.Join(nsDir, "mnt")
	_ = os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink self ns/mnt: %v", err)
	}
}

func TestCheckConfinementPassesForAConfinedProcess(t *testing.T) {
	f := newProcFixture(t)
	if err := f.check(); err != nil {
		t.Fatalf("CheckConfinement on a fully confined fixture = %v, want nil", err)
	}
}

func TestCheckConfinementRejectsBadSandboxID(t *testing.T) {
	f := newProcFixture(t)
	for _, id := range []string{"", ".", "..", "bad/id", "bad_id"} {
		err := f.checker().CheckConfinement(model.MachineRef(f.pid), id, f.hostTree)
		if err == nil {
			t.Fatalf("CheckConfinement(sandboxID=%q) = nil, want an error", id)
		}
		if !errors.Is(err, config.ErrInvalidSpec) {
			t.Fatalf("CheckConfinement(sandboxID=%q) = %v, want it to wrap config.ErrInvalidSpec", id, err)
		}
	}
}

func TestCheckConfinementRejectsDeadPid(t *testing.T) {
	f := newProcFixture(t)
	err := f.checker().CheckConfinement(model.MachineRef(f.pid+1), fixtureID, f.hostTree)
	if err == nil {
		t.Fatal("CheckConfinement(dead pid) = nil, want an error")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(dead pid) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "not confined") && !strings.Contains(err.Error(), "alive") {
		t.Fatalf("CheckConfinement(dead pid) = %v, want it to name the liveness failure", err)
	}
}

func TestCheckConfinementRejectsSelfPid(t *testing.T) {
	f := newProcFixture(t)
	err := f.checker().CheckConfinement(model.MachineRef(os.Getpid()), fixtureID, f.hostTree)
	if err == nil {
		t.Fatal("CheckConfinement(self pid) = nil, want an error")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(self pid) = %v, want jail.ErrNotConfined", err)
	}
}

func TestCheckConfinementRejectsMissingJailConfig(t *testing.T) {
	f := newProcFixture(t)
	if err := os.Remove(filepath.Join(f.procDir(), "root", "fc.json")); err != nil {
		t.Fatalf("remove fc.json: %v", err)
	}
	err := f.check()
	if err == nil {
		t.Fatal("CheckConfinement(no fc.json) = nil, want an error")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(no fc.json) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "fc.json") {
		t.Fatalf("CheckConfinement(no fc.json) = %v, want it to name fc.json", err)
	}
}

func TestCheckConfinementRejectsReachableHostTree(t *testing.T) {
	f := newProcFixture(t)
	reachable := filepath.Join(f.procDir(), "root", f.hostTree)
	if err := os.MkdirAll(reachable, 0o755); err != nil {
		t.Fatalf("make host tree reachable in fixture: %v", err)
	}
	err := f.check()
	if err == nil {
		t.Fatal("CheckConfinement(reachable host tree) = nil, want an error")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(reachable host tree) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), f.hostTree) {
		t.Fatalf("CheckConfinement(reachable host tree) = %v, want it to name %s", err, f.hostTree)
	}
}

func TestCheckConfinementRejectsWrongUID(t *testing.T) {
	f := newProcFixture(t)
	f.writeStatus(t, fixtureUID+1, fixtureGID)
	err := f.check()
	if err == nil {
		t.Fatal("CheckConfinement(wrong uid) = nil, want an error")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(wrong uid) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "uid") {
		t.Fatalf("CheckConfinement(wrong uid) = %v, want it to name the uid mismatch", err)
	}
}

func TestCheckConfinementRejectsWrongGID(t *testing.T) {
	f := newProcFixture(t)
	f.writeStatus(t, fixtureUID, fixtureGID+1)
	err := f.check()
	if err == nil {
		t.Fatal("CheckConfinement(wrong gid) = nil, want an error")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(wrong gid) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "gid") {
		t.Fatalf("CheckConfinement(wrong gid) = %v, want it to name the gid mismatch", err)
	}
}

func TestCheckConfinementRejectsRootUID(t *testing.T) {
	f := newProcFixture(t)
	f.writeStatus(t, 0, 0)
	c := jail.New(0, 0)
	c.ProcRoot = f.root
	err := c.CheckConfinement(model.MachineRef(f.pid), fixtureID, f.hostTree)
	if err == nil {
		t.Fatal("CheckConfinement(uid 0) = nil, want an error: the jailer must drop to a non-root uid")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(uid 0) = %v, want jail.ErrNotConfined", err)
	}
}

func TestCheckConfinementRejectsSameMountNamespace(t *testing.T) {
	f := newProcFixture(t)
	f.writeMountNS(t, selfMntNS)
	err := f.check()
	if err == nil {
		t.Fatal("CheckConfinement(same mount namespace) = nil, want an error")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(same mount namespace) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "mount namespace") {
		t.Fatalf("CheckConfinement(same mount namespace) = %v, want it to name the mount namespace", err)
	}
}

func TestCheckConfinementRejectsPrivilegedEffectiveUID(t *testing.T) {
	f := newProcFixture(t)
	f.writeStatusRaw(t, "1000 0 0 0", "1000 1000 1000 1000")
	err := f.check()
	if err == nil {
		t.Fatal("CheckConfinement(real uid 1000, effective uid 0) = nil, want an error: every uid must match the run uid")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(effective uid 0) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "effective uid") {
		t.Fatalf("CheckConfinement(effective uid 0) = %v, want it to name the effective uid", err)
	}
}

func TestCheckConfinementRejectsPrivilegedEffectiveGID(t *testing.T) {
	f := newProcFixture(t)
	f.writeStatusRaw(t, "1000 1000 1000 1000", "1000 0 0 0")
	err := f.check()
	if err == nil {
		t.Fatal("CheckConfinement(real gid 1000, effective gid 0) = nil, want an error: every gid must match the run gid")
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("CheckConfinement(effective gid 0) = %v, want jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "effective gid") {
		t.Fatalf("CheckConfinement(effective gid 0) = %v, want it to name the effective gid", err)
	}
}

func TestCheckConfinementRejectsAnyMismatchedID(t *testing.T) {
	f := newProcFixture(t)
	cases := []struct {
		name    string
		uidLine string
		gidLine string
		label   string
	}{
		{"effective uid", "1000 0 1000 1000", "1000 1000 1000 1000", "effective uid"},
		{"saved uid", "1000 1000 0 1000", "1000 1000 1000 1000", "saved uid"},
		{"filesystem uid", "1000 1000 1000 0", "1000 1000 1000 1000", "filesystem uid"},
		{"effective gid", "1000 1000 1000 1000", "1000 0 1000 1000", "effective gid"},
		{"saved gid", "1000 1000 1000 1000", "1000 1000 0 1000", "saved gid"},
		{"filesystem gid", "1000 1000 1000 1000", "1000 1000 1000 0", "filesystem gid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.writeStatusRaw(t, tc.uidLine, tc.gidLine)
			err := f.check()
			if err == nil {
				t.Fatalf("CheckConfinement(%s mismatch) = nil, want an error", tc.label)
			}
			if !errors.Is(err, jail.ErrNotConfined) {
				t.Fatalf("CheckConfinement(%s mismatch) = %v, want jail.ErrNotConfined", tc.label, err)
			}
			if !strings.Contains(err.Error(), tc.label) {
				t.Fatalf("CheckConfinement(%s mismatch) = %v, want it to name %q", tc.label, err, tc.label)
			}
		})
	}
}

func TestCheckConfinementRejectsMalformedStatusIDs(t *testing.T) {
	f := newProcFixture(t)
	cases := []struct {
		name    string
		uidLine string
		gidLine string
	}{
		{"too few uid values", "1000 1000 1000", "1000 1000 1000 1000"},
		{"too many uid values", "1000 1000 1000 1000 1000", "1000 1000 1000 1000"},
		{"non-numeric uid value", "1000 1000 1000 nope", "1000 1000 1000 1000"},
		{"too few gid values", "1000 1000 1000 1000", "1000 1000 1000"},
		{"too many gid values", "1000 1000 1000 1000", "1000 1000 1000 1000 1000"},
		{"non-numeric gid value", "1000 1000 1000 1000", "1000 1000 nope 1000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.writeStatusRaw(t, tc.uidLine, tc.gidLine)
			err := f.check()
			if err == nil {
				t.Fatalf("CheckConfinement(%s) = nil, want an error", tc.name)
			}
			if !errors.Is(err, jail.ErrNotConfined) {
				t.Fatalf("CheckConfinement(%s) = %v, want jail.ErrNotConfined", tc.name, err)
			}
		})
	}
}
