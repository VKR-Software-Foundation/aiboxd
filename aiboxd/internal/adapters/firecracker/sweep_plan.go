package firecracker

import (
	"errors"
	"fmt"
)

// sweepVerdict is what the sweep should do with one jail directory.
type sweepVerdict int

const (
	// sweepRemove: the jail is litter. No pid is signalled — either there is no
	// usable pid, or the pid names a process that is already dead.
	sweepRemove sweepVerdict = iota

	// sweepKillThenRemove: a LIVE process this adapter has PROVEN owns the jail.
	// The pid is signalled and, once it is gone, the tree is removed.
	//
	// It is unreachable unless ProveOwns returned nil for that exact pid and
	// jail root: that is the safety property of the whole change.
	sweepKillThenRemove

	// sweepKeepAndLog: a live pid whose ownership cannot be proven. The
	// directory is kept and one line is logged. The sweep never deletes an
	// unproven jail and never signals an unproven pid.
	sweepKeepAndLog
)

func (v sweepVerdict) String() string {
	switch v {
	case sweepRemove:
		return "sweepRemove"
	case sweepKillThenRemove:
		return "sweepKillThenRemove"
	case sweepKeepAndLog:
		return "sweepKeepAndLog"
	default:
		return fmt.Sprintf("sweepVerdict(%d)", int(v))
	}
}

// jailEntry is one per-sandbox directory found under <ChrootBase>/<exec-base>.
type jailEntry struct {
	// Dir is <ChrootBase>/<exec-base>/<id>: the level the sweep removes.
	Dir string
	// JailRoot is Dir/root: the chroot the VMM sees as "/".
	JailRoot string
	// PidFile is JailRoot/<exec-base>.pid: the jailer's record of its child.
	PidFile string
}

// sweepProbes is everything decideSweep is allowed to know about the host. It
// is an interface so the decision table is drivable by a stub: a table test that
// needed /proc and a real chroot could not run unprivileged, and one that relied
// on whatever pids a CI host happens to have would be flaky rather than wrong.
type sweepProbes interface {
	// ReadPidFile returns the pid named by the entry's pid file. It returns
	// errPidFileAbsent when there is no file, and any other error when the
	// file exists but does not name a positive pid.
	ReadPidFile(path string) (int, error)
	// Alive reports whether pid can be signalled.
	Alive(pid int) bool
	// Zombie reports whether pid has exited and is only awaiting reaping.
	Zombie(pid int) bool
	// ProveOwns is the ownership proof (proveOwnsJail).
	ProveOwns(pid int, jailRoot string) error
}

// errPidFileAbsent means there is no pid file at all. It is distinct from
// ErrPidFileMissing, which is "the file exists and does not name a pid": both
// are litter, but only the second is worth reporting as corruption.
var errPidFileAbsent = errors.New("firecracker: no jailer pid file")

// sweepDecision is the verdict for one entry, plus what acting on it needs.
type sweepDecision struct {
	verdict sweepVerdict
	// pid is the pid the verdict is about. Zero when no pid could be read.
	pid int
	// reason is the error that produced sweepKeepAndLog, or nil.
	reason error
	// kills is the number of signals acting on this verdict will send: 1 only
	// for sweepKillThenRemove. It exists so a test can assert "no signal" as a
	// number rather than by inspecting a branch.
	kills int
}

// decideSweep is the pure decision function.
//
// THE ORDER IS THE SAFETY PROPERTY, and it is checked top to bottom:
//
//  1. no pid file / unparsable / non-positive -> REMOVE. This is the alpine_3.20
//     class: a boot the jailer refused before writing a pid leaves a directory
//     with nothing running behind it. The proof is not even consulted.
//  2. pid dead -> REMOVE. Same class, a later failure.
//  3. pid alive but a zombie -> REMOVE. It has exited; only reaping is
//     outstanding, and reaping belongs to whoever spawned it. Nothing to signal.
//  4. pid alive, ProveOwns fails -> KEEP AND LOG. This is the row that protects a
//     stranger's process.
//  5. pid alive, ProveOwns passes -> KILL THEN REMOVE.
//
// Steps 1-3 come before the proof on purpose: they are the cases where the
// answer is already knowable from liveness alone, and asking the proof first
// would (a) consult /proc for pids with no jail behind them and (b) tempt a
// future edit into treating "dead pid" as "unprovable, keep".
func decideSweep(e jailEntry, p sweepProbes) sweepDecision {
	pid, err := p.ReadPidFile(e.PidFile)
	if err != nil || pid <= 0 {
		// No usable pid: litter. Do not consult the proof.
		return sweepDecision{verdict: sweepRemove}
	}

	if !p.Alive(pid) {
		return sweepDecision{verdict: sweepRemove, pid: pid}
	}

	if p.Zombie(pid) {
		// Exited; the pid is not a running VMM and cannot be signalled into
		// one. The jail is litter.
		return sweepDecision{verdict: sweepRemove, pid: pid}
	}

	if err := p.ProveOwns(pid, e.JailRoot); err != nil {
		// A live process that is NOT demonstrably ours. Keep the jail: it is
		// both the evidence and, if the process is a working VMM, its rootfs.
		return sweepDecision{verdict: sweepKeepAndLog, pid: pid, reason: err}
	}

	return sweepDecision{verdict: sweepKillThenRemove, pid: pid, kills: 1}
}
