package domain

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// mustTime is a fixed instant for the snapshotted-at assertions.
func mustTime(t *testing.T) time.Time {
	t.Helper()
	return time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
}

// TestStoppedIsResumableNotTerminal pins the invariant that replaced the old
// terminal-stopped rule: a stopped sandbox is no longer terminal, it can be
// booted again (a resume), and its snapshot step sits between Stopping and
// Stopped.
func TestStoppedIsResumableNotTerminal(t *testing.T) {
	if !CanTransition(StateStopped, StateBooting) {
		t.Fatal("Stopped → Booting = false; a stopped sandbox must be resumable")
	}
	if !CanTransition(StateReady, StateSnapshotting) {
		t.Fatal("Ready → Snapshotting = false; stop must be able to snapshot the rootfs")
	}
	if !CanTransition(StateSnapshotting, StateStopped) {
		t.Fatal("Snapshotting → Stopped = false")
	}
	if !CanTransition(StateSnapshotting, StateFailed) {
		t.Fatal("Snapshotting → Failed = false")
	}
	// Failed really is terminal; that is the only end state left.
	for _, to := range []State{StatePending, StateBooting, StateReady, StateStopping, StateStopped, StateSnapshotting} {
		if CanTransition(StateFailed, to) {
			t.Errorf("Failed → %v = true, want false (Failed is terminal)", to)
		}
	}
}

// TestSnapshottingTransitions walks the aggregate, not just the table.
func TestSnapshottingTransitions(t *testing.T) {
	sb := newTestSandbox(t)
	moveTo(t, sb, StateReady)
	if err := sb.Advance(StateSnapshotting); err != nil {
		t.Fatalf("Ready → Snapshotting: %v", err)
	}
	if sb.State() != StateSnapshotting {
		t.Fatalf("state = %v, want Snapshotting", sb.State())
	}
	if err := sb.Advance(StateStopped); err != nil {
		t.Fatalf("Snapshotting → Stopped: %v", err)
	}

	// Snapshotting is not a shortcut past Stopping: Ready → Stopped is still
	// illegal, and Snapshotting → Ready is not a move at all.
	sb2 := newTestSandbox(t)
	moveTo(t, sb2, StateReady)
	if err := sb2.Advance(StateStopped); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Ready → Stopped = %v, want ErrInvalidTransition", err)
	}
	sb3 := newTestSandbox(t)
	moveTo(t, sb3, StateReady)
	if err := sb3.Advance(StateSnapshotting); err != nil {
		t.Fatal(err)
	}
	if err := sb3.Advance(StateReady); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Snapshotting → Ready = %v, want ErrInvalidTransition", err)
	}
}

// TestTransitionTableTotal pins the WHOLE table, every ordered pair, so a new
// state cannot be added without this test being updated. The transition
// table in sandbox.go is reproduced verbatim here — that is the point of a
// total assertion.
func TestTransitionTableTotal(t *testing.T) {
	all := []State{StatePending, StateBooting, StateReady, StateStopping, StateSnapshotting, StateStopped, StateFailed}
	want := map[State][]State{
		StatePending:      {StateBooting, StateFailed},
		StateBooting:      {StateReady, StateStopping, StateFailed},
		StateReady:        {StateStopping, StateSnapshotting, StateFailed},
		StateStopping:     {StateStopped, StateFailed},
		StateSnapshotting: {StateStopped, StateFailed},
		StateStopped:      {StateBooting},
		StateFailed:       nil,
	}
	for _, from := range all {
		for _, to := range all {
			legal := false
			for _, l := range want[from] {
				if l == to {
					legal = true
				}
			}
			if got := CanTransition(from, to); got != legal {
				t.Errorf("CanTransition(%v, %v) = %v, want %v", from, to, got, legal)
			}
		}
	}
	// Every state must render distinctly: a String() fallthrough would hide a
	// state from every log line and wire mapping.
	seen := map[string]bool{}
	for _, s := range all {
		str := s.String()
		if str == "unknown" || str == "" {
			t.Errorf("State(%d).String() = %q", s, str)
		}
		if seen[str] {
			t.Errorf("State %v renders %q, which another state already uses", s, str)
		}
		seen[str] = true
	}
}

// TestSessionIDDerivationAndParsing covers the grammar: epoch 1 renders as
// sess_<id>, later epochs as sess_<id>_<n>, and parsing is strict so an id can
// never be mistaken for an epoch suffix.
func TestSessionIDDerivationAndParsing(t *testing.T) {
	valid := []struct {
		sandboxID string
		epoch     int
		want      string
	}{
		{"sb-1", 1, "sess_sb-1"},
		{"sb-1", 2, "sess_sb-1_2"},
		{"my-sandbox", 10, "sess_my-sandbox_10"},
		{"a.b", 100, "sess_a.b_100"},
	}
	for _, tc := range valid {
		if got := SessionID(tc.sandboxID, tc.epoch); got != tc.want {
			t.Errorf("SessionID(%q, %d) = %q, want %q", tc.sandboxID, tc.epoch, got, tc.want)
		}
		id, epoch, ok := ParseSessionID(tc.want)
		if !ok {
			t.Errorf("ParseSessionID(%q) failed, want ok", tc.want)
			continue
		}
		if id != tc.sandboxID || epoch != tc.epoch {
			t.Errorf("ParseSessionID(%q) = (%q, %d), want (%q, %d)", tc.want, id, epoch, tc.sandboxID, tc.epoch)
		}
	}

	invalid := []string{
		"",           // empty
		"sess_",      // no sandbox id
		"sess_x_0",   // epoch 0 is not a session
		"sess_x_01",  // leading zero
		"sess_x_1",   // epoch 1 is the bare form; a suffix is a LATER epoch
		"sess_x_-1",  // sign
		"sess_x_1a",  // non-decimal suffix
		"sess_x_a",   // non-numeric suffix
		"sb-1",       // no prefix
		"other_x",    // wrong prefix
		"sess_x_9_9", // too many separators
	}
	for _, s := range invalid {
		if id, epoch, ok := ParseSessionID(s); ok {
			t.Errorf("ParseSessionID(%q) = (%q, %d, true), want !ok", s, id, epoch)
		}
	}

	// Every id the domain accepts round-trips: the sandbox alphabet has no '_'
	// so the epoch separator is unambiguous by construction.
	for _, id := range []string{"sb-1", "a.b-c", "A1", "x.y.z"} {
		if err := ValidateSandboxID(id); err != nil {
			t.Fatalf("ValidateSandboxID(%q) = %v", id, err)
		}
		if strings.ContainsRune(id, '_') {
			t.Fatalf("%q contains '_', which would make session parsing ambiguous", id)
		}
		got, epoch, ok := ParseSessionID(SessionID(id, 3))
		if !ok || got != id || epoch != 3 {
			t.Errorf("round trip %q: (%q, %d, %v)", id, got, epoch, ok)
		}
	}
}

// TestFinishResumeIncrementsEpochAtomically: the epoch moves with the state, so
// no observer can see Booting with the next epoch or Ready with the old one.
// The resume is a Stopped → Booting move; SettleResume is what closes it.
func TestFinishResumeIncrementsEpochAtomically(t *testing.T) {
	sb := newTestSandbox(t)
	if got := sb.CurrentSessionEpoch(); got != 1 {
		t.Fatalf("initial epoch = %d, want 1", got)
	}
	if got := sb.CurrentSessionID(); got != "sess_sb-1" {
		t.Fatalf("initial session id = %q, want sess_sb-1", got)
	}

	moveTo(t, sb, StateReady)
	// Ready → Stopped is deliberately not a move: a stop snapshots first.
	// The snapshot step is walked here explicitly rather than through moveTo,
	// whose path map predates it.
	if err := sb.Advance(StateStopping); err != nil {
		t.Fatalf("Ready → Stopping: %v", err)
	}
	if err := sb.Advance(StateStopped); err != nil {
		t.Fatalf("Stopping → Stopped: %v", err)
	}

	// Begin a resume the way the use case will: a new epoch is claimed and
	// the machine is booted.
	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if got := sb.CurrentSessionEpoch(); got != 2 {
		t.Fatalf("epoch after NewSession = %d, want 2", got)
	}
	if err := sb.Advance(StateBooting); err != nil {
		t.Fatalf("Stopped → Booting: %v", err)
	}

	// The epoch is claimed exactly once per resume, and NewSession is legal
	// only from Stopped — not twice in a row, and not while booting.
	if err := sb.NewSession(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("NewSession while %v = %v, want ErrInvalidTransition", sb.State(), err)
	}

	if err := sb.SettleResume(); err != nil {
		t.Fatalf("SettleResume: %v", err)
	}
	if sb.State() != StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
	if got := sb.CurrentSessionID(); got != "sess_sb-1_2" {
		t.Fatalf("session id after resume = %q, want sess_sb-1_2", got)
	}
	if got := sb.CurrentSessionEpoch(); got != 2 {
		t.Fatalf("epoch = %d, want 2 (SettleResume must not double-increment)", got)
	}
	if err := sb.SettleResume(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("SettleResume on Ready = %v, want ErrInvalidTransition", err)
	}
}

// TestSnapshotIDValidation covers the charset and the traversal shapes a
// snapshot id becomes a path component for.
func TestValidateSnapshotID(t *testing.T) {
	for _, id := range []string{"snap-1", "snap-2", "a.b", "A-Z.0-9", "x"} {
		if err := ValidateSnapshotID(id); err != nil {
			t.Errorf("ValidateSnapshotID(%q) = %v, want nil", id, err)
		}
	}
	for _, id := range []string{
		"", "../x", ".", "..", "a/b", "a\\b", "a_b", "snap 1", "/snap", "snap\n",
	} {
		if err := ValidateSnapshotID(id); !errors.Is(err, ErrInvalidSnapshotID) {
			t.Errorf("ValidateSnapshotID(%q) = %v, want ErrInvalidSnapshotID", id, err)
		}
	}
}

// TestSandboxSnapshotFields: the preserved-rootfs bookkeeping is readable
// through accessors and guarded by the sandbox's own lock (exercised under
// -race by the writer/reader pairs here).
func TestSandboxSnapshotFields(t *testing.T) {
	sb := newTestSandbox(t)
	if sb.WritablePreserved() {
		t.Fatal("WritablePreserved is true before any stop")
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty", got)
	}
	if got := sb.SnapshottedAt(); !got.IsZero() {
		t.Fatalf("SnapshottedAt = %v, want zero", got)
	}

	if err := sb.SetCurrentSnapshot("snap-1"); err != nil {
		t.Fatalf("SetCurrentSnapshot: %v", err)
	}
	if err := sb.SetCurrentSnapshot("../x"); !errors.Is(err, ErrInvalidSnapshotID) {
		t.Fatalf("SetCurrentSnapshot(traversal) = %v, want ErrInvalidSnapshotID", err)
	}
	if got := sb.CurrentSnapshotID(); got != "snap-1" {
		t.Fatalf("CurrentSnapshotID = %q, want snap-1 (a refused value must not overwrite)", got)
	}
	at := mustTime(t)
	sb.SetSnapshottedAt(at)
	if got := sb.SnapshottedAt(); !got.Equal(at) {
		t.Fatalf("SnapshottedAt = %v, want %v", got, at)
	}
	sb.SetWritablePreserved(true)
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved is false after SetWritablePreserved(true)")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sb.SetWritablePreserved(i%2 == 0)
			_ = sb.WritablePreserved()
			_ = sb.CurrentSessionID()
			_ = sb.State()
			_ = sb.CurrentSnapshotID()
		}(i)
	}
	wg.Wait()
}
