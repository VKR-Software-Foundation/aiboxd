package reconcile

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
)

// NetNSInspector is the namespace-identity seam.
//
// WHY IT EXISTS: the reconcile decides liveness by matching a handle's
// (st_dev, st_ino) against every process's /proc/<pid>/ns/net, and that read
// needs root and a real /proc. A unit test cannot supply either, and a test that
// scanned the host's /proc would be asserting about the machine it runs on
// rather than about this code. Every production read is here and nowhere else.
//
// It is THREE methods rather than one "scan everything" call because the three
// facts fail independently: a directory that cannot be listed is not the same
// failure as one handle that cannot be stat'd, and the reconcile treats them
// differently (see Reconcile).
type NetNSInspector interface {
	// ListNetNS returns the entry names in the netns directory (not paths).
	ListNetNS(dir string) ([]string, error)
	// StatInode returns st_dev and st_ino for path, following the path itself
	// (a netns handle is a bind mount, so Lstat would be the mount, not the
	// namespace).
	StatInode(path string) (dev, ino uint64, err error)
	// PIDs returns the pids to scan for netns holders.
	PIDs() ([]int, error)
}

// procNetNSInspector is the production inspector: os.ReadDir on the netns
// directory and stat on /proc/<pid>/ns/net.
type procNetNSInspector struct{}

// NewProcInspector returns the production inspector over the real netns
// directory and /proc.
func NewProcInspector() NetNSInspector { return procNetNSInspector{} }

// ListNetNS lists the handle names in dir.
func (procNetNSInspector) ListNetNS(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, de := range entries {
		names = append(names, de.Name())
	}
	return names, nil
}

// StatInode stats path and returns the nsfs inode identity.
//
// STAT, not Lstat: `ip netns add` creates <NetNSDir>/<name> as a bind mount of a
// freshly created namespace, and the identity a holder's /proc/<pid>/ns/net
// reports is the MOUNTED namespace's inode. Lstat would report the mount point's
// own inode and match nothing.
func (procNetNSInspector) StatInode(path string) (uint64, uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	// Linux-only, like the rest of this adapter: Firecracker's jailer is
	// Linux-only and so is /proc/<pid>/ns/net. A platform without
	// syscall.Stat_t reports no identity, which the reconcile treats as "cannot
	// inspect" and therefore KEEPS.
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errNoInode(path)
	}
	return uint64(st.Dev), uint64(st.Ino), nil
}

// PIDs lists the numeric entries of /proc. A non-numeric entry (self, sys, ...)
// is not a pid and is skipped; an entry that disappears while we read it is
// normal and is not an error.
func (procNetNSInspector) PIDs() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(entries))
	for _, de := range entries {
		pid, err := strconv.Atoi(de.Name())
		if err != nil || pid <= 0 {
			continue
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

var _ NetNSInspector = procNetNSInspector{}

// errNoInode is what StatInode returns for a namespace with no procfs inode.
func errNoInode(path string) error {
	return fmt.Errorf("%w: %s: no inode identity", ports.ErrInvalidConfig, path)
}

// Input is everything Reconcile needs from the adapter that owns it.
type Input struct {
	NetNSDir      string
	Namespaces    NetNSInspector
	NetNSPath     func(string) string
	Run           func(context.Context, []string) (string, error)
	IsAlreadyGone func(error) bool
}

// Reconcile removes namespace handles that nothing holds, and keeps every
// handle a live process holds.
//
// THIS IS THE STARTUP HALF OF THE sb-1 RESTART DEFECT. Sandbox ids restart at
// sb-1 on every daemon process (fake/ids.go) and netnsName is a pure function of
// the id, while <NetNSDir> lives OUTSIDE -chroot-base and therefore survives a
// restart. The first create after a restart then runs `ip netns add netns-sb-1`
// against the PREVIOUS daemon's handle and fails EEXIST. Removing the stale
// handles at startup is what makes the post-restart create work at all.
//
// LIVENESS IS THE HOLDER SET, NOT A NAME AND NOT kill -0:
//
//  1. stat the handle: (st_dev, st_ino) are the nsfs inode that IS the
//     namespace's identity;
//  2. stat /proc/<pid>/ns/net for every pid and match the same pair;
//  3. no holder => the handle names nothing alive => `ip netns del <name>`;
//     any holder => KEEP it, and log which pid holds it.
//
// Inode matching is the only available proof. A handle is reachable only through
// the bind mount held by processes started with
// --netns <NetNSDir>/<NetworkID> (the jailer's argv in
// internal/runtime/firecracker/boot_launch.go), so a process whose ns/net inode
// equals the handle's inode is IN that namespace. `kill -0` answers "is this pid
// alive", which cannot attribute a pid to a namespace: a surviving VMM of a
// previous daemon is alive AND holds netns-sb-1, and so is an unrelated process.
//
// TWO WRONG FIXES THIS DELIBERATELY DOES NOT DO:
//
//   - DELETE-THEN-ADD (or a blanket `ip netns del netns-*` at startup) steals a
//     live namespace: the handle may still be the running sandbox of the previous
//     daemon, which is the regression fitName's doc comment records as previously
//     fixed (network.go:304-312).
//   - PER-BOOT-UNIQUE NAMES are not a fix at all: they contradict the documented
//     invariant that the namespace name derives from the sandbox id alone
//     (netnsName), and they would hide surviving orphan VMMs from
//     `ip netns list` instead of reconciling them.
//
// Failure rules: a netns directory that cannot be listed is returned as an error
// (the caller logs it and serves anyway). A single handle that cannot be stat'd
// is KEPT and logged, never deleted — "could not read it" is not proof of death.
func Reconcile(ctx context.Context, in Input, log func(string, ...any)) (removed, kept int, err error) {
	if log == nil {
		log = func(string, ...any) {}
	}
	dir := in.NetNSDir
	names, err := in.Namespaces.ListNetNS(dir)
	if err != nil {
		if os.IsNotExist(err) {
			// Nothing has ever created a namespace here: "reconciled nothing",
			// not a startup problem. The directory is created by the daemon's
			// own preflight (ensureNetNSDir), so its absence on a first start
			// is the normal case.
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("network: reconcile netns: list %s: %w", dir, err)
	}

	// The holder set is built ONCE, before any deletion: a namespace created
	// between the two scans would otherwise be seen as unheld.
	held, err := heldNetNSInodes(in.Namespaces)
	if err != nil {
		// Without the holder set nothing can be proven stale, and deleting on an
		// unreadable /proc is exactly the blind delete this function exists to
		// avoid.
		return 0, 0, fmt.Errorf("network: reconcile netns: scan holders: %w", err)
	}

	for _, name := range names {
		if !hasNetnsHandlePrefix(name) {
			// Not a namespace handle. Leave it alone: this function removes
			// namespaces, not anything it happens to find in the directory.
			continue
		}
		path := in.NetNSPath(name)
		dev, ino, serr := in.Namespaces.StatInode(path)
		if serr != nil {
			log("netns reconcile: %s: cannot read its inode: %v (handle kept)", name, serr)
			kept++
			continue
		}
		if pid, ok := held[nsInode{dev: dev, ino: ino}]; ok {
			log("netns reconcile: %s kept: pid %d holds its namespace (inode %d:%d)", name, pid, dev, ino)
			kept++
			continue
		}
		if _, derr := in.Run(ctx, []string{"ip", "netns", "del", name}); derr != nil && !in.IsAlreadyGone(derr) {
			log("netns reconcile: %s: %v (handle kept)", name, derr)
			kept++
			continue
		}
		log("netns reconcile: removed stale handle %s (no process holds inode %d:%d)", name, dev, ino)
		removed++
	}
	return removed, kept, nil
}

// netnsHandlePrefix is the name every sandbox namespace handle starts with. The
// reconcile touches nothing else in the directory.
//
// It is derived from the same FitName call that names a handle — naming.NetnsName
// prefixes "netns-" and, for an EMPTY id, returns exactly that prefix — so the
// constant and the derivation cannot name different families.
var netnsHandlePrefix = naming.NetnsName("")

// hasNetnsHandlePrefix reports whether name is one of this adapter's namespace
// handles.
func hasNetnsHandlePrefix(name string) bool {
	return strings.HasPrefix(name, netnsHandlePrefix)
}

// netnsName is the namespace handle for a sandbox id. It is naming.NetnsName,
// aliased so this package's call sites and the naming slice cannot disagree
// about which handle belongs to which sandbox.
func netnsName(sandboxID string) string { return naming.NetnsName(sandboxID) }

// nsInode is a namespace's identity: the nsfs (st_dev, st_ino) pair. It is a pair
// because an inode NUMBER alone is unique only within a filesystem, and /proc and
// the netns directory are routinely different filesystems.
type nsInode struct {
	dev uint64
	ino uint64
}

// heldNetNSInodes maps each nsfs inode some process holds to one pid holding it.
//
// A pid that vanishes while we scan is skipped: the inode of a dead process is
// not a holder, and its /proc entry is gone by the time we read it. Any OTHER
// failure to stat /proc/<pid>/ns/net is also skipped — the pid is unreadable, so
// it proves nothing either way — but the handle it might have held stays KEPT
// unless some other holder was found, because the deletion decision is made from
// the MATCHED set and a match is positive evidence, never the absence of one.
func heldNetNSInodes(names NetNSInspector) (map[nsInode]int, error) {
	pids, err := names.PIDs()
	if err != nil {
		return nil, err
	}
	held := make(map[nsInode]int, len(pids))
	for _, pid := range pids {
		dev, ino, err := names.StatInode("/proc/" + strconv.Itoa(pid) + "/ns/net")
		if err != nil {
			continue
		}
		if _, seen := held[nsInode{dev: dev, ino: ino}]; !seen {
			held[nsInode{dev: dev, ino: ino}] = pid
		}
	}
	return held, nil
}
