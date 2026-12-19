package firecracker

import (
	"errors"
	"testing"
)

// THE CONTRACT: no signal is sent to a pid whose jail ownership is unproven.
//
// decideSweep takes its probes through an interface so the table below is
// drivable by a stub, and every row asserts the ORDER as well as the verdict —
// the order is the safety property, because a pid that is provably NOT an orphan
// must be removed as litter without ever reaching the proof.

// sweepStub is a scripted sweepProbes. It records every call, so a test can
// assert the decision never even consulted ProveOwns for a row that must not.
type sweepStub struct {
	pid     int
	pidErr  error
	alive   bool
	zombie  bool
	proveOK bool

	proveCalls int
	provePid   int
	proveRoot  string
}

func (s *sweepStub) ReadPidFile(string) (int, error) {
	if s.pidErr != nil {
		return 0, s.pidErr
	}
	return s.pid, nil
}

func (s *sweepStub) Alive(int) bool  { return s.alive }
func (s *sweepStub) Zombie(int) bool { return s.zombie }

func (s *sweepStub) ProveOwns(pid int, jailRoot string) error {
	s.proveCalls++
	s.provePid = pid
	s.proveRoot = jailRoot
	if s.proveOK {
		return nil
	}
	return errProbeJailConfig
}

var _ sweepProbes = (*sweepStub)(nil)

// TestSweepDecisionTable is one case per row of the decision order.
//
// Each case names the mutation that reddens it by reordering the decision.
func TestSweepDecisionTable(t *testing.T) {
	const root = "/jail/sb/root"
	entry := jailEntry{Dir: "/jail/sb", JailRoot: root, PidFile: root + "/firecracker.pid"}

	for _, tc := range []struct {
		name string
		// mutation is the change to decideSweep that this row catches.
		mutation  string
		stub      sweepStub
		want      sweepVerdict
		wantProve int
	}{
		{
			name:      "no pid file is litter (the alpine_3.20 class)",
			mutation:  "moving the ownership proof ABOVE the pid-file check: ProveOwns would be consulted for a jail with no pid at all",
			stub:      sweepStub{pidErr: errPidFileAbsent},
			want:      sweepRemove,
			wantProve: 0,
		},
		{
			name:      "an unparsable pid file is litter",
			mutation:  "treating a parse error as 'unknown, keep': the poisoned jail would persist forever",
			stub:      sweepStub{pidErr: ErrPidFileMissing},
			want:      sweepRemove,
			wantProve: 0,
		},
		{
			name:      "a dead pid is litter",
			mutation:  "moving the proof above the liveness check, so a dead pid's jail is kept or its pid re-signalled",
			stub:      sweepStub{pid: 4321, alive: false},
			want:      sweepRemove,
			wantProve: 0,
		},
		{
			name:      "a zombie is dead for this purpose",
			mutation:  "dropping the zombie check: a zombie's pid cannot be signalled meaningfully and its jail is litter, but the proof would be asked about a process that has already exited",
			stub:      sweepStub{pid: 4321, alive: true, zombie: true},
			want:      sweepRemove,
			wantProve: 0,
		},
		{
			name:      "an unprovable live pid keeps its jail",
			mutation:  "turning sweepKeepAndLog into sweepKillThenRemove: this is the exact defect the whole change exists to avoid",
			stub:      sweepStub{pid: 4321, alive: true, proveOK: false},
			want:      sweepKeepAndLog,
			wantProve: 1,
		},
		{
			name:      "a proven live orphan is killed then removed",
			mutation:  "turning sweepKillThenRemove into sweepKeepAndLog: the observed 49-minute orphan would survive every restart",
			stub:      sweepStub{pid: 4321, alive: true, proveOK: true},
			want:      sweepKillThenRemove,
			wantProve: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := tc.stub
			got := decideSweep(entry, &stub)
			if got.verdict != tc.want {
				t.Fatalf("decideSweep = %v, want %v", got.verdict, tc.want)
			}
			if got.pid != stub.pid {
				t.Fatalf("decideSweep returned pid %d, want %d", got.pid, stub.pid)
			}
			if stub.proveCalls != tc.wantProve {
				t.Fatalf("ProveOwns called %d times, want %d: the decision order is the "+
					"safety property — %s", stub.proveCalls, tc.wantProve, tc.mutation)
			}
			if tc.wantProve == 1 {
				if stub.provePid != stub.pid || stub.proveRoot != root {
					t.Fatalf("ProveOwns(%d, %q), want (%d, %q): the proof must be asked "+
						"about the exact pid and jail root the verdict will act on",
						stub.provePid, stub.proveRoot, stub.pid, root)
				}
			}
		})
	}
}

// TestSweepNeverKillsAPidItCannotProve is the contract test the brief names: the
// probe says the pid is alive and refuses to prove it, so the verdict must keep
// the jail and record ZERO kills.
//
// Mutation that reddens it: dropping the ProveOwns check from decideSweep (for
// instance "alive means orphan"). The verdict becomes sweepKillThenRemove and
// kills becomes 1 — a stranger's process gets SIGKILLed.
func TestSweepNeverKillsAPidItCannotProve(t *testing.T) {
	entry := jailEntry{
		Dir:      "/jail/sb-1",
		JailRoot: "/jail/sb-1/root",
		PidFile:  "/jail/sb-1/root/firecracker.pid",
	}
	stub := &sweepStub{pid: 4321, alive: true, proveOK: false}

	got := decideSweep(entry, stub)

	if got.verdict != sweepKeepAndLog {
		t.Fatalf("decideSweep = %v, want sweepKeepAndLog for a pid it cannot prove", got.verdict)
	}
	if got.kills != 0 {
		t.Fatalf("decideSweep recorded %d kill(s) for a pid it could not prove, want 0", got.kills)
	}
	if got.reason == nil {
		t.Fatalf("decideSweep kept the jail but recorded no reason: the sweep has one log " +
			"line per kept jail and it must name the failed probe")
	}
	if !errors.Is(got.reason, errProbeJailConfig) {
		t.Fatalf("the recorded reason is %v, want the failed probe %v", got.reason, errProbeJailConfig)
	}
}

// TestSweepRemovesAJailWithNoPidFile names the alpine_3.20 case: a jail dir
// whose boot was REJECTED (the jailer refused the id and never wrote a pid file)
// leaves a directory with no pid file at all. It is litter, and no process is
// ever a candidate for it.
//
// Mutation that reddens it: making a missing pid file "unknown, keep".
func TestSweepRemovesAJailWithNoPidFile(t *testing.T) {
	entry := jailEntry{
		Dir:      "/jail/firecracker-v1.17.0-x86_64/alpine_3.20",
		JailRoot: "/jail/firecracker-v1.17.0-x86_64/alpine_3.20/root",
		PidFile:  "/jail/firecracker-v1.17.0-x86_64/alpine_3.20/root/firecracker.pid",
	}
	stub := &sweepStub{pidErr: errPidFileAbsent}

	got := decideSweep(entry, stub)
	if got.verdict != sweepRemove {
		t.Fatalf("decideSweep for a jail with no pid file = %v, want sweepRemove", got.verdict)
	}
	if got.kills != 0 {
		t.Fatalf("decideSweep recorded %d kill(s) for a jail with no pid, want 0", got.kills)
	}
	if stub.proveCalls != 0 {
		t.Fatalf("ProveOwns was consulted %d time(s) for a jail with no pid file", stub.proveCalls)
	}
}
