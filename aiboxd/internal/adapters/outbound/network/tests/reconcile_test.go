package tests

import (
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The proven values, copied field by field from demo/jailer-net/run.sh and
// written as literals here so the adapter cannot be made to pass by changing
// both sides together.
//
//	run.sh:52  NETNS=jn-demo
//	run.sh:56  TAP=tap0
//	run.sh:57  GUEST_MAC=aa:fc:00:00:00:01
//	run.sh:58  HOST_IP=10.0.0.1
//	run.sh:59  GUEST_IP=10.0.0.2
//	run.sh:60  RUN_UID=1000
//	run.sh:61  RUN_GID=1000

// Reconcile deletes an orphan namespace handle only when no process holds it, and keeps every handle it cannot prove is unused.

// fakeNamespaces is the namespace-identity seam: it replaces the real
// stat(/var/run/netns/*) + stat(/proc/<pid>/ns/net) scan, so these tests never
// depend on the host's real namespaces.
type fakeNamespaces struct {
	// handles maps a handle NAME (netns-sb-1) to its inode key ("8:12345",
	// i.e. st_dev:st_ino). A handle that cannot be read is absent here and
	// reported as os.ErrNotExist-shaped by stat below.
	handles map[string]string
	// holders maps a pid to the inode key of /proc/<pid>/ns/net.
	holders map[int]string
	// statErr, when set, makes every per-inode stat fail with it, standing in
	// for a namespace handle that cannot be read (a netfs error, a vanished
	// mount). It deliberately does NOT fail ListNetNS: "the directory lists but a
	// handle cannot be inspected" is the case that must KEEP the handle.
	statErr error
	// listErr, when set, makes listing the directory fail.
	listErr error
	// pidErr, when set, makes the process scan fail, standing in for an
	// unreadable /proc.
	pidErr error
}

// ListNetNS returns the handle names present in the directory.
func (f *fakeNamespaces) ListNetNS(string) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]string, 0, len(f.handles))
	for name := range f.handles {
		out = append(out, name)
	}
	return out, nil
}

// StatInode returns the st_dev/st_ino pair for a path.
func (f *fakeNamespaces) StatInode(path string) (uint64, uint64, error) {
	if f.statErr != nil {
		return 0, 0, f.statErr
	}
	if strings.HasSuffix(path, "net") && strings.HasPrefix(path, "/proc/") {
		// /proc/<pid>/ns/net
		pid := 0
		rest := path[len("/proc/"):]
		for i := 0; i < len(rest); i++ {
			if rest[i] < '0' || rest[i] > '9' {
				break
			}
			pid = pid*10 + int(rest[i]-'0')
		}
		if key, ok := f.holders[pid]; ok {
			return parseInode(key)
		}
		return 0, 0, errors.New("no such file or directory")
	}
	for _, dir := range []string{"/var/run/netns/"} {
		if name, ok := strings.CutPrefix(path, dir); ok {
			if key, ok := f.handles[name]; ok {
				return parseInode(key)
			}
			return 0, 0, errors.New("no such file or directory")
		}
	}
	return 0, 0, errors.New("no such file or directory")
}

// PIDs returns the pid list to scan.
func (f *fakeNamespaces) PIDs() ([]int, error) {
	if f.pidErr != nil {
		return nil, f.pidErr
	}
	out := make([]int, 0, len(f.holders))
	for pid := range f.holders {
		out = append(out, pid)
	}
	return out, nil
}

var _ network.NetNSInspector = (*fakeNamespaces)(nil)

func parseInode(key string) (uint64, uint64, error) {
	devS, inoS, ok := strings.Cut(key, ":")
	if !ok {
		return 0, 0, errors.New("bad inode key")
	}
	return uint64(atoiForTest(devS)), uint64(atoiForTest(inoS)), nil
}

func atoiForTest(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// delCommands is the `ip netns del` lines a testkit.Runner saw.
func delCommands(rec *testkit.Runner) []string {
	var out []string
	for _, l := range rec.Lines() {
		if strings.HasPrefix(l, "ip netns del ") {
			out = append(out, l)
		}
	}
	return out
}

// reconcileOver builds an adapter whose namespace inspection is names.
func reconcileOver(t *testing.T, rec *testkit.Runner, names network.NetNSInspector) *network.Network {
	t.Helper()
	return newAdapter(t, rec, func(c *network.Config) {
		c.Namespaces = names
		c.NetNSDir = "/var/run/netns"
	})
}

// TestReconcileOrphanNetNSDeletesAHandleWithNoHolder is the reconcile's reason to
// exist: the handle left by a previous daemon names nothing that is still alive,
// so it is litter and must go. Without it, the next create's `ip netns add`
// answers EEXIST and the sandbox cannot be created at all.
//
// Mutation that reddens it: making the holder scan find a holder for an empty
// /proc (returning the handle's own inode as a "holder"), i.e. keeping every
// handle. The removed count stays 0 and no `ip netns del` is recorded.
func TestReconcileOrphanNetNSDeletesAHandleWithNoHolder(t *testing.T) {
	rec := &testkit.Runner{}
	names := &fakeNamespaces{
		handles: map[string]string{
			"netns-sb-1": "8:1001",
			"other":      "8:1002", // not a netns handle: must never be touched
		},
		holders: map[int]string{},
	}
	n := reconcileOver(t, rec, names)

	var logs []string
	removed, kept, err := n.ReconcileNetNS(context.Background(), func(f string, a ...any) {
		logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
	})
	if err != nil {
		t.Fatalf("ReconcileNetNS: %v", err)
	}
	if removed != 1 || kept != 0 {
		t.Fatalf("removed=%d kept=%d, want 1/0: the only handle with no holder is stale:\n  %s",
			removed, kept, strings.Join(logs, "\n  "))
	}
	del := delCommands(rec)
	if len(del) != 1 || del[0] != "ip netns del netns-sb-1" {
		t.Fatalf("ip netns del commands = %v, want exactly [ip netns del netns-sb-1]; "+
			"a non-netns-* entry in the directory is not ours to delete", del)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "netns-sb-1") {
		t.Fatalf("logs = %v, want a line naming the removed handle", logs)
	}
}

// TestReconcileOrphanNetNSKeepsAHandleSomeProcessHolds is the rule that makes
// this safe to run as root: a handle whose inode matches a process's
// /proc/<pid>/ns/net is a LIVE namespace, and deleting it would cut a running
// sandbox's network out from under its VMM.
//
// Identity is the inode, not the name and not `kill -0`: the handle is reachable
// only through the bind mount held by processes started with
// --netns <NetNSDir>/<NetworkID> (the jailer's argv in
// internal/adapters/outbound/runtime/firecracker/boot/launch/launch.go:70), so an inode match is the only
// attribution available. `kill -0` cannot say WHICH namespace a pid belongs to.
//
// Mutation that reddens it: deleting every `netns-*` handle on sight ("simplify
// to delete-on-sight"). The live handle is then removed, removed=1/kept=0, and
// `ip netns del netns-sb-1` appears — the fitName regression, reintroduced.
func TestReconcileOrphanNetNSKeepsAHandleSomeProcessHolds(t *testing.T) {
	rec := &testkit.Runner{}
	names := &fakeNamespaces{
		handles: map[string]string{
			"netns-sb-1": "8:1001", // held by a surviving VMM
			"netns-sb-2": "8:1002", // nobody holds it
		},
		holders: map[int]string{4242: "8:1001"},
	}
	n := reconcileOver(t, rec, names)

	var logs []string
	removed, kept, err := n.ReconcileNetNS(context.Background(), func(f string, a ...any) {
		logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
	})
	if err != nil {
		t.Fatalf("ReconcileNetNS: %v", err)
	}
	if removed != 1 || kept != 1 {
		t.Fatalf("removed=%d kept=%d, want 1 removed (sb-2, no holder) and 1 kept (sb-1, held "+
			"by pid 4242):\n  %s", removed, kept, strings.Join(logs, "\n  "))
	}
	for _, l := range delCommands(rec) {
		if l == "ip netns del netns-sb-1" {
			t.Fatalf("reconcile deleted netns-sb-1 although pid 4242 holds its inode: that is a "+
				"live namespace\n  %s", strings.Join(logs, "\n  "))
		}
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "netns-sb-1") || !strings.Contains(joined, "4242") {
		t.Fatalf("logs = %v, want a line naming the KEPT handle and the pid holding it, so the "+
			"operator can see why it survived", logs)
	}
}

// TestReconcileNetNSKeepsAHandleItCannotInspect is the failure rule, the same one
// the jail sweep uses: a handle whose inode cannot be read is NOT proof of death,
// so it is kept and logged rather than deleted. A reconcile that treated "could
// not stat" as "stale" would delete a namespace precisely when the scan is
// broken.
//
// Mutation that reddens it: treating a per-handle stat error as "no holder" and
// deleting. The kept count then drops to 0 and `ip netns del netns-sb-1` runs.
func TestReconcileNetNSKeepsAHandleItCannotInspect(t *testing.T) {
	rec := &testkit.Runner{}
	// The directory LISTS (netns-sb-1 is there) but the handle cannot be
	// stat'd.
	names := &fakeNamespaces{
		handles: map[string]string{"netns-sb-1": "8:1001"},
		statErr: errors.New("permission denied"),
	}
	n := reconcileOver(t, rec, names)

	var logs []string
	removed, kept, err := n.ReconcileNetNS(context.Background(), func(f string, a ...any) {
		logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
	})
	if err != nil {
		// A directory that cannot be listed is a reconcile failure, not a crash;
		// either shape is acceptable as long as NOTHING was deleted.
		t.Logf("ReconcileNetNS returned %v (acceptable as long as nothing was deleted)", err)
	}
	if removed != 0 {
		t.Fatalf("removed=%d, want 0 when the handle cannot be inspected", removed)
	}
	if kept != 1 {
		t.Fatalf("kept=%d, want 1: the unreadable handle must be kept and logged:\n  %s",
			kept, strings.Join(logs, "\n  "))
	}
	if del := delCommands(rec); len(del) != 0 {
		t.Fatalf("deleted %v although no handle could be inspected", del)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "netns-sb-1") {
		t.Fatalf("logs = %v, want a line naming the kept handle", logs)
	}
}

// TestReconcileNetNSKeepsEverythingWhenTheHoldersCannotBeScanned: if /proc cannot
// be read at all there is no proof of staleness for ANY handle, so the reconcile
// refuses rather than deleting. This is the same rule as above at the other
// granularity, and it is what stops a broken /proc from wiping every namespace.
//
// Mutation that reddens it: ignoring the PIDs error and reconciling with an empty
// holder set, which deletes every handle.
func TestReconcileNetNSKeepsEverythingWhenTheHoldersCannotBeScanned(t *testing.T) {
	rec := &testkit.Runner{}
	names := &fakeNamespaces{
		handles: map[string]string{"netns-sb-1": "8:1001", "netns-sb-2": "8:1002"},
		pidErr:  errors.New("permission denied"),
	}
	n := reconcileOver(t, rec, names)

	removed, _, err := n.ReconcileNetNS(context.Background(), func(string, ...any) {})
	if err == nil {
		t.Fatal("ReconcileNetNS with an unreadable /proc = nil error; it cannot prove any " +
			"handle stale")
	}
	if removed != 0 {
		t.Fatalf("removed=%d with an unreadable /proc, want 0", removed)
	}
	if del := delCommands(rec); len(del) != 0 {
		t.Fatalf("deleted %v although /proc could not be scanned", del)
	}
}

// TestReconcileNetNSDoesNotTreatASubstringInodeAsAMatch pins the comparison: an
// inode is a PAIR (st_dev, st_ino). Two namespaces in different filesystems are
// different namespaces even when their inode NUMBERS agree, which is the state a
// test host's /proc and the container's netns dir routinely produce.
//
// Mutation that reddens it: comparing only st_ino (a common "simplification").
// The handle is then considered held by an unrelated namespace and kept.
func TestReconcileNetNSDoesNotTreatASubstringInodeAsAMatch(t *testing.T) {
	rec := &testkit.Runner{}
	names := &fakeNamespaces{
		handles: map[string]string{"netns-sb-1": "8:1001"},
		// Same inode NUMBER, different device: not the same namespace.
		holders: map[int]string{99: "9:1001"},
	}
	n := reconcileOver(t, rec, names)

	removed, _, err := n.ReconcileNetNS(context.Background(), func(string, ...any) {})
	if err != nil {
		t.Fatalf("ReconcileNetNS: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed=%d, want 1: st_ino 1001 on device 9 is NOT the same namespace as "+
			"st_ino 1001 on device 8", removed)
	}
	if del := delCommands(rec); len(del) != 1 {
		t.Fatalf("ip netns del commands = %v, want one", del)
	}
}

// findArg returns the index of want in args, or -1.
func findArg(args []string, want string) int {
	for i, a := range args {
		if a == want {
			return i
		}
	}
	return -1
}

func containsLine(lines []string, substr string) bool {
	for _, l := range lines {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}
