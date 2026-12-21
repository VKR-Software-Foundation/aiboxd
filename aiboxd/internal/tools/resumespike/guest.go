package resumespike

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// fakeGuest is the guest's state ACROSS VM boot cycles: a "filesystem" that
// outlives the VM (the preserved writable) and a per-boot id (a fresh VM).
//
// The process map is deliberately NOT modelled as surviving, because it does
// not: a fresh VM starts with an empty one, so every Provision here succeeds.
// That asymmetry — files persist, processes do not — is the premise under test.
//
// It is not internal/adapters/outbound/fake.Agent, which answers one canned result and models no
// filesystem at all: the claim this spike makes is that files outlive the VM, so
// the double has to have files.
type FakeGuest struct {
	mu         sync.Mutex
	files      map[string]string
	refs       []uint64
	resumeRefs []uint64
	execs      []Command
	boots      int
	refToBoot  map[uint64]int
	// syncErr, when set, makes Sync report a failed flush.
	syncErr error

	// ledger is the mode's event list, shared rather than duplicated so the
	// ORDER of a guest command against a host action (sync before stop) is one
	// sequence a test can read. A second per-guest list would be a separate
	// timeline that cannot be interleaved, and asserting order across two
	// timelines cannot observe the ordering it claims to check.
	ledger *[]string
}

func NewFakeGuest() *FakeGuest {
	return &FakeGuest{files: map[string]string{}, refToBoot: map[uint64]int{}}
}

// boot registers a new VM boot cycle and returns the id the guest will report
// for it. It is called by the fake mode on every start.
func (g *FakeGuest) boot(ref uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.boots++
	g.refToBoot[ref] = g.boots
}

func (g *FakeGuest) WaitReady(context.Context, Machine) error { return nil }

func (g *FakeGuest) Provision(_ context.Context, m Machine, _ GuestSpec) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refs = append(g.refs, refOf(m))
	return nil
}

// Resume is the same guest-side work as Provision, which is what the port
// documents: a filesystem-only resume boots a fresh VM whose agent has an empty
// container map, so there is nothing in the guest to "resume". It records into a
// separate slice so a test can tell which verb the resume path actually chose —
// the spike itself calls Provision for both boot cycles (it is proving that
// re-running the create sequence works), so this stays empty unless a caller
// switches to it.
func (g *FakeGuest) Resume(_ context.Context, m Machine, _ GuestSpec) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resumeRefs = append(g.resumeRefs, refOf(m))
	return nil
}

// Sync flushes the guest's filesystem, and is the Exec-free verb the production
// stop uses.
//
// It answers as the real adapter does, which is the part worth modelling: a
// guest whose flush fails returns an ERROR, not a false "clean". The fake's
// failure is switchable so the error path stays testable, and the success path
// records `guest-sync` on the shared ledger so a test can still see WHERE in the
// sequence it happened.
func (g *FakeGuest) Sync(_ context.Context, _ Machine) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.syncErr != nil {
		return g.syncErr
	}
	if g.ledger != nil {
		*g.ledger = append(*g.ledger, "guest-sync")
	}
	return nil
}

func (g *FakeGuest) Exec(_ context.Context, m Machine, cmd Command) (ExecResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.execs = append(g.execs, cmd)

	switch cmd.Path {
	case "/bin/sync":
		// sync(1) takes no arguments and flushes everything; the fake has no
		// page cache, so it answers 0 and is recorded in the ledger. Its JOB in
		// the fake is to be an event between the marker write and the stop, so
		// the ordering test can see it.
		if len(cmd.Args) != 0 {
			return ExecResult{ExitCode: 2, Stderr: []byte("sync: usage")}, nil
		}
		if g.ledger != nil {
			*g.ledger = append(*g.ledger, "sync")
		}
		return ExecResult{ExitCode: 0}, nil

	case "/bin/cat":
		if len(cmd.Args) != 1 {
			return ExecResult{ExitCode: 1, Stderr: []byte("cat: usage")}, nil
		}
		switch cmd.Args[0] {
		case "/proc/sys/kernel/random/boot_id":
			return ExecResult{ExitCode: 0, Stdout: []byte(fmt.Sprintf("boot-%d\n", g.refToBoot[refOf(m)]))}, nil
		case "/etc/resolv.conf":
			return ExecResult{ExitCode: 0, Stdout: []byte(testResolvConf)}, nil
		case ContainerRootfsProbe:
			// The fake answers as a REAL cat does on a directory, because that is
			// how this probe first failed on a live guest. Returning a file's
			// contents here is what let `cat /etc` look healthy in the fake while
			// the real run errored, so the fake now reproduces the failure.
			return ExecResult{ExitCode: 1, Stderr: []byte("cat: read error: Is a directory")}, nil
		}
		if v, ok := g.files[cmd.Args[0]]; ok {
			return ExecResult{ExitCode: 0, Stdout: []byte(v)}, nil
		}
		return ExecResult{ExitCode: 1, Stderr: []byte("cat: no such file")}, nil

	case "/bin/sh":
		if len(cmd.Args) != 2 || cmd.Args[0] != "-c" {
			return ExecResult{ExitCode: 2}, nil
		}
		return g.shell(cmd.Args[1])
	}
	return ExecResult{ExitCode: 127, Stderr: []byte("not found")}, nil
}

// shell is the tiny guest shell the probe's scripts need: the marker write, the
// marker read, and the container-rootfs listing. Anything else is a 127, so a
// probe that changes its script fails here rather than passing vacuously.
func (g *FakeGuest) shell(src string) (ExecResult, error) {
	if write, isWrite := strings.CutPrefix(src, "printf %s "); isWrite {
		if len(write) < 2 || write[0] != '\'' {
			return ExecResult{ExitCode: 2, Stderr: []byte("bad quoting")}, nil
		}
		end := strings.IndexByte(write[1:], '\'')
		if end < 0 {
			return ExecResult{ExitCode: 2, Stderr: []byte("bad quoting")}, nil
		}
		value := write[1 : 1+end]
		if write[1+end+1:] != " > "+spikeMarkerPath {
			return ExecResult{ExitCode: 127, Stderr: []byte("unrecognised write: " + src)}, nil
		}
		g.files[spikeMarkerPath] = value
		if g.ledger != nil {
			*g.ledger = append(*g.ledger, "marker-write")
		}
		return ExecResult{ExitCode: 0}, nil
	}
	switch src {
	case "cat " + spikeMarkerPath:
		v, ok := g.files[spikeMarkerPath]
		if !ok {
			return ExecResult{ExitCode: 1, Stderr: []byte("cat: no such file")}, nil
		}
		return ExecResult{ExitCode: 0, Stdout: []byte(v)}, nil
	case ContainerRootfsListScript:
		// A real `ls -1 /etc` on a directory that exists always answers, at
		// minimum, "." and "..".
		return ExecResult{ExitCode: 0, Stdout: []byte(".\n..\nhostname\nhosts\npasswd\n")}, nil
	case "echo ok":
		return ExecResult{ExitCode: 0, Stdout: []byte("ok\n")}, nil
	}
	return ExecResult{ExitCode: 127, Stderr: []byte("unrecognised script: " + src)}, nil
}

// ProvisionRefs returns the machine refs Provision ran on, in order.
func (g *FakeGuest) ProvisionRefs() []uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]uint64(nil), g.refs...)
}

// ResumeRefs returns the machine refs Resume ran on, in order.
func (g *FakeGuest) ResumeRefs() []uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]uint64(nil), g.resumeRefs...)
}

// SetSyncErr makes Sync report err; nil clears the fault.
func (g *FakeGuest) SetSyncErr(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.syncErr = err
}

// ForgetMarker removes the marker file from the guest filesystem.
func (g *FakeGuest) ForgetMarker() {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.files, spikeMarkerPath)
}
