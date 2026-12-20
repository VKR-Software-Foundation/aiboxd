package command

import (
	"errors"
	"sort"
	"testing"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/shared/image"
)

// This is the slice's ONE export_test.go. It exists for one reason:
// stateAfterFailure is unexported, yet it is the seam BOTH verbs call and the
// rule that must not fork. The behaviour tests live in tests/ and drive that
// rule through ExecProcess and RunCommand; what they cannot do is pin the READY
// row of its table, because a Ready sandbox reaches the guest instead of
// short-circuiting. This file pins the table directly.
//
// ExecProcess and RunCommand share ONE post-failure rule: when the guest call
// fails, the sandbox may have left Ready underneath the caller, and the answer
// must be the STATE refusal rather than the adapter's transport error. They each
// carried a private copy of it (stateAfterFailure), which is how two verbs drift:
// a fix to one is a silent second behaviour in the other.

var _ sandbox.SandboxRepository = (*sandbox.Repo)(nil)

// TestStateAfterFailureIsTheStateRefusalForEveryVerb: the helper answers by state
// for both verbs, and its answer is refuseByState's.
func TestStateAfterFailureIsTheStateRefusalForEveryVerb(t *testing.T) {
	states := []struct {
		state     sandbox.State
		preserved bool
		want      error
	}{
		{state: sandbox.StateReady, want: nil},
		{state: sandbox.StateStopped, preserved: true, want: sandbox.ErrSandboxStopped},
		{state: sandbox.StateStopped, preserved: false, want: sandbox.ErrSandboxNotResumable},
		{state: sandbox.StateStopping, want: sandbox.ErrSandboxStopping},
		{state: sandbox.StateSnapshotting, want: sandbox.ErrSandboxSnapshotting},
		{state: sandbox.StateFailed, want: sandbox.ErrSandboxNotResumable},
	}

	for _, tc := range states {
		t.Run(tc.state.String(), func(t *testing.T) {
			sb := aggregateIn(t, tc.state)
			if tc.preserved {
				// A preserved disk is what makes a Stopped sandbox the
				// "resume it" answer rather than "its disk is gone".
				if err := sb.SetWritablePreserved(true); err != nil {
					t.Fatalf("SetWritablePreserved: %v", err)
				}
			}
			repo := sandbox.NewRepo()
			repo.Put(sb)

			// Both verbs call this one function with their own repo: the
			// assertion is that the two verbs' shared seam answers by state.
			err := stateAfterFailure(repo, sb.ID())
			if tc.want == nil {
				if err != nil {
					t.Fatalf("stateAfterFailure = %v, want nil for a Ready sandbox", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("stateAfterFailure = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestStateAfterFailureSurfacesAnUnknownSandbox: the re-read can itself fail (the
// sandbox was deleted under the caller), and that failure is the answer — a nil
// would let the adapter's transport error stand in for "it is gone".
func TestStateAfterFailureSurfacesAnUnknownSandbox(t *testing.T) {
	err := stateAfterFailure(sandbox.NewRepo(), "sb-gone")
	if !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("stateAfterFailure(unknown) = %v, want ErrSandboxNotFound", err)
	}
}

// aggregateIn builds a fresh aggregate already in state want, walking only legal
// transitions.
func aggregateIn(t *testing.T, want sandbox.State) *sandbox.Sandbox {
	t.Helper()
	img, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := sandbox.NewMemoryMiB(sandbox.MinMemoryMiB)
	if err != nil {
		t.Fatal(err)
	}
	vcpu, err := sandbox.NewVCPUs(1)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.NewSandbox("sb-fixed", img, mem, vcpu)
	if err != nil {
		t.Fatal(err)
	}
	path, ok := map[sandbox.State][]sandbox.State{
		sandbox.StateReady: {sandbox.StateBooting, sandbox.StateReady},
		sandbox.StateStopping: {sandbox.StateBooting, sandbox.StateReady,
			sandbox.StateStopping},
		sandbox.StateStopped: {sandbox.StateBooting, sandbox.StateReady, sandbox.StateStopping,
			sandbox.StateStopped},
		sandbox.StateSnapshotting: {sandbox.StateBooting, sandbox.StateReady,
			sandbox.StateSnapshotting},
		sandbox.StateFailed: {sandbox.StateFailed},
	}[want]
	if !ok {
		t.Fatalf("aggregateIn: no path to %v", want)
	}
	for _, s := range path {
		if err := sb.Advance(s); err != nil {
			t.Fatalf("Advance(%v) from %v: %v", s, sb.State(), err)
		}
	}
	return sb
}

// Len, IDs and ExecID are read-only views a white-box test needs on the
// registry. They are defined in THIS test file, which only the `command` package
// can compile: an adapter that wanted them could not see them, so the map stays
// private to the slice.

// Len is the number of commands the registry retains.
func (g *CommandRegistry) Len() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.m)
}

// IDs is every retained (sandbox id, command id) key, sorted so a test message is
// stable.
func (g *CommandRegistry) IDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.m))
	for k := range g.m {
		out = append(out, k.sandboxID+"/"+k.commandID)
	}
	sort.Strings(out)
	return out
}

// ExecID is the guest key a record's stdin writes must be addressed with.
func (r *CommandRecord) ExecID() string { return r.execID }
