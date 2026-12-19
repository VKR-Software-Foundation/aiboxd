package network

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// THE DEFECT THESE TESTS PREVENT, recorded at the call sites as well
// (reconcile.go, Attach's step table):
//
// Sandbox ids restart at sb-1 on every daemon process (fake/ids.go), and the
// netns name is a pure function of the id (netnsName). /var/run/netns is NOT
// under -chroot-base, so it survives a restart. The first create after a
// restart therefore runs `ip netns add netns-sb-1`, which fails EEXIST against
// the handle the PREVIOUS daemon left behind.
//
// The dangerous half is what happens next: the handle may still name a LIVE
// namespace held by a surviving VMM. Deleting it steals a running sandbox's
// network. So there are exactly two ways out, and both are pinned below:
//
//  1. at startup, delete a handle ONLY when no process holds its inode;
//  2. inside Attach, delete a namespace ONLY when this Attach created it.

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

var _ NetNSInspector = (*fakeNamespaces)(nil)

// delCommands is the `ip netns del` lines a recorder saw.
func delCommands(rec *recorder) []string {
	var out []string
	for _, l := range rec.lines() {
		if strings.HasPrefix(l, "ip netns del ") {
			out = append(out, l)
		}
	}
	return out
}

// reconcileOver builds an adapter whose namespace inspection is names.
func reconcileOver(t *testing.T, rec *recorder, names NetNSInspector) *Network {
	t.Helper()
	return newAdapter(t, rec, func(c *Config) {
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
	rec := &recorder{}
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
// --netns <NetNSDir>/<NetworkID> (boot.go:387), so an inode match is the only
// attribution available. `kill -0` cannot say WHICH namespace a pid belongs to.
//
// Mutation that reddens it: deleting every `netns-*` handle on sight ("simplify
// to delete-on-sight"). The live handle is then removed, removed=1/kept=0, and
// `ip netns del netns-sb-1` appears — the fitName regression, reintroduced.
func TestReconcileOrphanNetNSKeepsAHandleSomeProcessHolds(t *testing.T) {
	rec := &recorder{}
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
	rec := &recorder{}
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
	rec := &recorder{}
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
	rec := &recorder{}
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

// TestAttachDoesNotDeleteANetnsItDidNotCreate is Part 2 of the same defect, at
// the point of use.
//
// Before this rule, Attach's failure path ran `n.cleanup`, which unconditionally
// ran `ip netns del <name>`. When `ip netns add` itself fails EEXIST, the
// namespace it collided with is BY DEFINITION not this call's, and it may be
// live: cleanup then deletes a running sandbox's namespace — the exact bug
// fitName's doc comment records as previously fixed (network.go:304-312).
//
// The error must stay ErrNetNSCreate and must SAY that the name already exists;
// masking it as "the create failed" leaves the operator with no way to know the
// namespace was not ours.
//
// Mutation that reddens it: removing the created-by-us tracking (calling cleanup
// unconditionally on the add failure). `ip netns del netns-sb-1` then appears.
func TestAttachDoesNotDeleteANetnsItDidNotCreate(t *testing.T) {
	rec := &recorder{}
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		if c.name == "ip" && hasPrefixArgs(c.args, "netns", "add") {
			return nil, &CmdError{
				Cmd:    append([]string{c.name}, c.args...),
				Code:   1,
				Stderr: "Cannot create namespace file \"/var/run/netns/netns-sb-1\": File exists",
				Err:    errors.New("exit status 1"),
			}
		}
		return nil, errNoOpinion
	}
	n := newAdapter(t, rec, nil)

	_, err := n.Attach(context.Background(), "sb-1")
	if err == nil {
		t.Fatal("Attach with an EEXIST netns creation = nil error")
	}
	if !errors.Is(err, ErrNetNSCreate) {
		t.Fatalf("err = %v, want ErrNetNSCreate (the wrap must not be dropped)", err)
	}
	// Plainly, not masked: the operator has to understand the namespace is not
	// this daemon's to remove.
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error %q does not say the namespace already exists; an EEXIST here means "+
			"another owner (possibly a live one) holds the name", err)
	}
	if del := delCommands(rec); len(del) != 0 {
		t.Fatalf("Attach ran %v after its own `ip netns add` failed; a namespace it did not "+
			"create may be live", del)
	}
	// And nothing else was attempted either: there is no namespace to work in.
	for _, l := range rec.lines() {
		if strings.HasPrefix(l, "ip netns exec ") {
			t.Fatalf("Attach ran %q after the netns creation failed", l)
		}
	}
}

// TestAttachStillDeletesANetnsItDidCreate is the other half of the same rule: when
// `ip netns add` DID succeed and a later step fails, the namespace is this call's
// own litter and must be removed, or every failed create leaks one — and the next
// create for that id collides with it.
//
// Mutation that reddens it: clearing the created flag after the add step succeeds
// (i.e. never cleaning up). No `ip netns del` appears and the leak is silent.
func TestAttachStillDeletesANetnsItDidCreate(t *testing.T) {
	rec := &recorder{}
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		if c.name == "ip" && hasPrefixArgs(c.args, "netns", "exec") && findArg(c.args, "tuntap") >= 0 {
			return nil, errors.New("RTNETLINK answers: Operation not permitted")
		}
		return nil, errNoOpinion
	}
	n := newAdapter(t, rec, nil)

	_, err := n.Attach(context.Background(), "sb-1")
	if err == nil {
		t.Fatal("Attach with a failing TAP creation = nil error")
	}
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig for a non-netns step", err)
	}
	del := delCommands(rec)
	if len(del) != 1 || del[0] != "ip netns del netns-sb-1" {
		t.Fatalf("ip netns del commands = %v, want [ip netns del netns-sb-1]: the namespace this "+
			"Attach created must not leak", del)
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
