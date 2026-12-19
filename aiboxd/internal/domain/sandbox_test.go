package domain

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func mustImage(t *testing.T, s string) ImageRef {
	t.Helper()
	r, err := ParseImageRef(s)
	if err != nil {
		t.Fatalf("ParseImageRef(%q): %v", s, err)
	}
	return r
}

func newTestSandbox(t *testing.T) *Sandbox {
	t.Helper()
	mem, err := NewMemoryMiB(256)
	if err != nil {
		t.Fatal(err)
	}
	vcpu, err := NewVCPUs(1)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := NewSandbox("sb-1", mustImage(t, "alpine:3.20"), mem, vcpu)
	if err != nil {
		t.Fatal(err)
	}
	return sb
}

func TestNewSandbox(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		image   string
		mem     int
		vcpus   int
		wantErr error
	}{
		{name: "valid", id: "sb-1", image: "alpine:3.20", mem: 256, vcpus: 1},
		{name: "empty id rejected", id: "", image: "alpine:3.20", mem: 256, vcpus: 1, wantErr: ErrInvalidID},
		{name: "blank id rejected", id: "  ", image: "alpine:3.20", mem: 256, vcpus: 1, wantErr: ErrInvalidID},
		{name: "id with slash rejected", id: "a/b", image: "alpine:3.20", mem: 256, vcpus: 1, wantErr: ErrInvalidID},
		{name: "zero image rejected", id: "sb-1", image: "alpine:3.20", mem: 256, vcpus: 1, wantErr: ErrInvalidImageRef},
		{name: "low memory rejected", id: "sb-1", image: "alpine:3.20", mem: 128, vcpus: 1, wantErr: ErrInvalidMemory},
		{name: "zero vcpus rejected", id: "sb-1", image: "alpine:3.20", mem: 256, vcpus: 0, wantErr: ErrInvalidVCPUs},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mem, _ := NewMemoryMiB(tt.mem)
			vcpu, _ := NewVCPUs(tt.vcpus)
			img := mustImage(t, tt.image)
			if tt.name == "zero image rejected" {
				img = ImageRef{}
			}
			sb, err := NewSandbox(tt.id, img, mem, vcpu)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want errors.Is(_, %v)", err, tt.wantErr)
				}
				if sb != nil {
					t.Fatalf("sandbox = %+v, want nil on rejection", sb)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if sb.State() != StatePending {
				t.Fatalf("state = %v, want Pending", sb.State())
			}
			if sb.Attachment() != nil {
				t.Fatalf("attachment = %+v, want nil before attach", sb.Attachment())
			}
			if sb.MachineRef() != 0 {
				t.Fatalf("machine ref = %v, want zero before boot", sb.MachineRef())
			}
			if sb.MemoryMiB() != mem || sb.VCPUs() != vcpu || sb.ID() != tt.id {
				t.Fatalf("fields not stored: %+v", sb)
			}
			if sb.Image() != img {
				t.Fatalf("image = %v, want %v", sb.Image(), img)
			}
		})
	}
}

// TestSandboxIDCharsetIsTheJailers is the domain half of the rule the live run
// exposed: the firecracker jailer refuses '_' in an instance id
// ("Invalid instance ID: Invalid char (_) at position 6", observed), so an id
// the domain ACCEPTS must be one the jailer accepts, or create answers 200 and
// the boot answers 500. The cross-package half — that the
// firecracker adapter agrees with this package — is
// firecracker_test.TestEveryAcceptedNameIsAcceptedByTheRuntime.
//
// The table is explicit per character rather than derived from the constant: a
// test that reads the alphabet it is checking would pass on any alphabet,
// including the widened one that caused the defect.
func TestSandboxIDCharsetIsTheJailers(t *testing.T) {
	accepted := []string{
		"a", "Z", "0", "-",
		"alpine-3.20", "sb-1", "my.sandbox.v2", "ABCdef0123.-",
		"sandbox-" + strings.Repeat("a", MaxSandboxIDLen-len("sandbox-.1")) + ".1",
	}
	refused := []struct {
		id string
		// bad is the offending character. "_" is the one a real jailer rejected.
		bad string
	}{
		{"alpine_3.20", "_"},
		{"a_b", "_"},
		{"_leading", "_"},
		{"trailing_", "_"},
		{"a b", " "},
		{"a/b", "/"},
		{"a:b", ":"},
		{"a@b", "@"},
		{"a+b", "+"},
		{"a\x00b", "\x00"},
		// Path components and overlong names are refused by the domain itself:
		// the first because every path built from one resolves elsewhere, the
		// second because it outruns the host names derived from it.
		{".", "."},
		{"..", "."},
		{"sandbox-" + strings.Repeat("a", 60) + ".1", "a"},
	}

	mem, err := NewMemoryMiB(256)
	if err != nil {
		t.Fatal(err)
	}
	cpu, err := NewVCPUs(1)
	if err != nil {
		t.Fatal(err)
	}
	img := mustImage(t, "alpine:3.20")

	for _, id := range accepted {
		if _, err := NewSandbox(id, img, mem, cpu); err != nil {
			t.Errorf("NewSandbox(%q) rejected an id the jailer accepts: %v", id, err)
		}
	}
	for _, tc := range refused {
		_, err := NewSandbox(tc.id, img, mem, cpu)
		if !errors.Is(err, ErrInvalidID) {
			t.Errorf("NewSandbox(%q) err = %v, want errors.Is(_, ErrInvalidID)", tc.id, err)
			continue
		}
		// The message must name the rule's alphabet, not an internal constant,
		// so a client learns which characters to use — and it must not still
		// advertise '_' after the fix. The path-component and length refusals
		// state their own rule; only a CHARACTER refusal has to quote the
		// alphabet.
		msg := err.Error()
		if !strings.Contains(msg, strconv.Quote(tc.id)) {
			t.Errorf("NewSandbox(%q): message %q does not name the offending id", tc.id, msg)
		}
		if strings.Contains(msg, "._-") {
			t.Errorf("NewSandbox(%q): message %q still advertises '_' as allowed", tc.id, msg)
		}
		if len(tc.id) <= MaxSandboxIDLen && tc.id != "." && tc.id != ".." &&
			!strings.Contains(msg, "A-Za-z0-9") {
			t.Errorf("NewSandbox(%q): message %q does not state the allowed alphabet", tc.id, msg)
		}
	}
}

func TestStateMachineLegalTransitions(t *testing.T) {
	tests := []struct {
		name string
		from State
		to   State
	}{
		{name: "pending to booting", from: StatePending, to: StateBooting},
		{name: "pending to failed", from: StatePending, to: StateFailed},
		{name: "booting to ready", from: StateBooting, to: StateReady},
		{name: "booting to stopping", from: StateBooting, to: StateStopping},
		{name: "booting to failed", from: StateBooting, to: StateFailed},
		{name: "ready to stopping", from: StateReady, to: StateStopping},
		{name: "ready to failed", from: StateReady, to: StateFailed},
		{name: "stopping to stopped", from: StateStopping, to: StateStopped},
		{name: "stopping to failed", from: StateStopping, to: StateFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !CanTransition(tt.from, tt.to) {
				t.Fatalf("CanTransition(%v, %v) = false, want true", tt.from, tt.to)
			}
		})
	}
}

func TestStateMachineIllegalTransitions(t *testing.T) {
	all := []State{StatePending, StateBooting, StateReady, StateStopping, StateSnapshotting, StateStopped, StateFailed}
	for _, from := range all {
		for _, to := range all {
			name := from.String() + "_to_" + to.String()
			t.Run(name, func(t *testing.T) {
				// The table itself is pinned total by TestTransitionTableTotal;
				// this test asserts the public predicate agrees with it, which is
				// where an accidental bypass would live.
				legal := map[State][]State{
					StatePending:      {StateBooting, StateFailed},
					StateBooting:      {StateReady, StateStopping, StateFailed},
					StateReady:        {StateStopping, StateSnapshotting, StateFailed},
					StateStopping:     {StateStopped, StateFailed},
					StateSnapshotting: {StateStopped, StateFailed},
					StateStopped:      {StateBooting},
					StateFailed:       nil,
				}[from]
				want := false
				for _, l := range legal {
					if l == to {
						want = true
					}
				}
				if got := CanTransition(from, to); got != want {
					t.Fatalf("CanTransition(%v, %v) = %v, want %v", from, to, got, want)
				}
			})
		}
	}
}

func TestAdvanceIllegalLeavesStateUnchanged(t *testing.T) {
	tests := []struct {
		name string
		from State
		to   State
	}{
		{name: "pending to ready", from: StatePending, to: StateReady},
		{name: "ready to booting", from: StateReady, to: StateBooting},
		{name: "failed to ready", from: StateFailed, to: StateReady},
		{name: "ready to stopped skips stopping and snapshotting", from: StateReady, to: StateStopped},
		{name: "snapshotting to ready", from: StateSnapshotting, to: StateReady},
		{name: "snapshotting to booting", from: StateSnapshotting, to: StateBooting},
		{name: "pending to stopped", from: StatePending, to: StateStopped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, tt.from)
			before := sb.State()

			err := sb.Advance(tt.to)
			if err == nil {
				t.Fatalf("Advance(%v) from %v = nil, want typed error", tt.to, tt.from)
			}
			var terr *TransitionError
			if !errors.As(err, &terr) {
				t.Fatalf("err = %T (%v), want *TransitionError", err, err)
			}
			if !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("err = %v, want errors.Is(_, ErrInvalidTransition)", err)
			}
			if terr.From != tt.from || terr.To != tt.to {
				t.Fatalf("TransitionError = %v -> %v, want %v -> %v", terr.From, terr.To, tt.from, tt.to)
			}
			if sb.State() != before {
				t.Fatalf("state mutated to %v, want %v unchanged", sb.State(), before)
			}
		})
	}
}

// moveTo walks a sandbox to a target state through legal transitions only.
//
// A stopped sandbox is reached through Ready → Stopping → Stopped: Ready is no
// longer adjacent to Stopped, because a stop snapshots the writable rootfs in
// between.
func moveTo(t *testing.T, sb *Sandbox, want State) {
	t.Helper()
	if sb.State() == want {
		return
	}
	path := map[State][]State{
		StatePending:      nil,
		StateBooting:      {StateBooting},
		StateReady:        {StateBooting, StateReady},
		StateStopping:     {StateBooting, StateReady, StateStopping},
		StateSnapshotting: {StateBooting, StateReady, StateSnapshotting},
		StateStopped:      {StateBooting, StateReady, StateStopping, StateStopped},
		StateFailed:       {StateFailed},
	}[want]
	for _, s := range path {
		if err := sb.Advance(s); err != nil {
			t.Fatalf("Advance(%v) from %v: %v", s, sb.State(), err)
		}
	}
	if sb.State() != want {
		t.Fatalf("state = %v, want %v", sb.State(), want)
	}
}

func TestAdvanceLegalMutates(t *testing.T) {
	sb := newTestSandbox(t)
	// Ready → Snapshotting → Stopped is the stop path with the rootfs capture
	// in it; Stopping is the path of a stop that captured nothing, and both end
	// at Stopped.
	steps := []State{StateBooting, StateReady, StateSnapshotting, StateStopped}
	for _, want := range steps {
		if err := sb.Advance(want); err != nil {
			t.Fatalf("Advance(%v): %v", want, err)
		}
		if sb.State() != want {
			t.Fatalf("state = %v, want %v", sb.State(), want)
		}
	}
}

func TestAttach(t *testing.T) {
	att := Attachment{NetworkID: "net-1", TAP: "tap0", IP: "10.0.0.2", PrefixLen: 30, MAC: "aa:fc:00:00:00:01"}
	sb := newTestSandbox(t)
	if err := sb.Attach(att); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	got := sb.Attachment()
	if got == nil || *got != att {
		t.Fatalf("attachment = %+v, want %+v", got, att)
	}
	// The aggregate must not alias the stack value handed in.
	att.IP = "10.0.0.9"
	if sb.Attachment().IP != "10.0.0.2" {
		t.Fatal("attachment aliases the caller's value")
	}
}

func TestAttachRejected(t *testing.T) {
	sb := newTestSandbox(t)
	if err := sb.Attach(Attachment{}); err == nil {
		t.Fatal("Attach(zero) = nil, want error")
	}
	if sb.Attachment() != nil {
		t.Fatal("zero attachment was stored")
	}
}

func TestSetMachineRef(t *testing.T) {
	sb := newTestSandbox(t)
	if sb.MachineRef() != 0 {
		t.Fatal("machine ref set before boot")
	}
	// A jailed process's pid comes from the jailer's pid file, which is only
	// known once Boot has recorded it; the domain just stores the handle.
	sb.SetMachineRef(4242)
	if sb.MachineRef() != 4242 {
		t.Fatalf("machine ref = %d, want 4242", sb.MachineRef())
	}
}

func TestSandboxMethodsOnFailed(t *testing.T) {
	sb := newTestSandbox(t)
	if err := sb.Advance(StateFailed); err != nil {
		t.Fatal(err)
	}
	if sb.State() != StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
	if err := sb.Advance(StateReady); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Advance(Ready) from Failed err = %v, want ErrInvalidTransition", err)
	}
}

func TestStateString(t *testing.T) {
	tests := []struct {
		s    State
		want string
	}{
		{StatePending, "pending"},
		{StateBooting, "booting"},
		{StateReady, "ready"},
		{StateStopping, "stopping"},
		{StateStopped, "stopped"},
		{StateFailed, "failed"},
		{StateSnapshotting, "snapshotting"},
		{State(99), "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := tt.s.String(); got != tt.want {
				t.Fatalf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSandboxRequiresReadyForExec(t *testing.T) {
	sb := newTestSandbox(t)
	if err := sb.RequireReady(); !errors.Is(err, ErrNotReady) {
		t.Fatalf("RequireReady on Pending = %v, want ErrNotReady", err)
	}
	moveTo(t, sb, StateReady)
	if err := sb.RequireReady(); err != nil {
		t.Fatalf("RequireReady on Ready = %v, want nil", err)
	}
}
