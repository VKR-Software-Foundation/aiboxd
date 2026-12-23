package tests

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// countingRepo is a sandbox.SandboxRepository whose count the test sets. It is a
// standalone double rather than the real sandbox.Repo so "exactly at the limit" can be
// stated without creating n sandboxes through the fakes.
//
// It must satisfy the whole repository port, not just the counter: the create
// path takes SandboxRepository, and a double that could only count would not be
// admissible wiring. Its store is deliberately inert — these tests state the
// count, so nothing is Put by a create that is admitted.
type countingRepo struct{ live int }

func (c *countingRepo) Live() int { return c.live }

func (c *countingRepo) Get(string) (*sandbox.Sandbox, error) {
	return nil, sandbox.ErrSandboxNotFound
}

func (c *countingRepo) Put(*sandbox.Sandbox) {}

func (c *countingRepo) Delete(string) error { return sandbox.ErrSandboxNotFound }

func (c *countingRepo) IDs() []string { return nil }

// capacityHarness is the shared fakes plus the two things capacity needs: a
// counter the test controls and a limit it sets.
func capacityHarness(t *testing.T, limit, live int) *capacitySupport {
	t.Helper()
	max, err := sandbox.NewMaxSandboxes(limit)
	if err != nil {
		t.Fatalf("NewMaxSandboxes(%d): %v", limit, err)
	}
	h := newSupport()
	d := h.deps()
	d.Capacity = max
	d.Sandboxes = &countingRepo{live: live}
	return &capacitySupport{support: h, uc: sandbox.NewCreateSandbox(d)}
}

// capacitySupport is the shared harness plus the create use case wired against
// the test's own counter and limit.
type capacitySupport struct {
	*support
	uc *sandbox.CreateSandbox
}

// TestCreateAtCapacityRefusedBeforeAnySideEffect is the whole point of putting the
// check at the TOP of the create path: a refusal that has already materialised an
// artifact, attached a network or booted a VM has to compensate all of them, and
// any compensation that itself fails leaks for the life of the process. A refusal
// at the door touches nothing.
//
// The assertion is the RECORDER's call list, not only the error: "returns
// sandbox.ErrAtCapacity" alone is satisfied by a create that boots first and refuses after
// compensating, which is exactly the behaviour this rules out.
//
// MUTATION: move the admit check after provision -> red, the recorder holds the
// whole boot order while the error is still sandbox.ErrAtCapacity.
func TestCreateAtCapacityRefusedBeforeAnySideEffect(t *testing.T) {
	for _, live := range []int{2, 3, 9} {
		t.Run("limit2-live"+strconv.Itoa(live), func(t *testing.T) {
			h := capacityHarness(t, 2, live)
			sb, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
			if !errors.Is(err, sandbox.ErrAtCapacity) {
				t.Fatalf("sandbox.CreateSandbox at capacity: err = %v, want sandbox.ErrAtCapacity", err)
			}
			if sb != nil {
				t.Errorf("sandbox.CreateSandbox returned a sandbox %v alongside a capacity refusal", sb.ID())
			}
			calls := h.calls()
			if len(calls) != 0 {
				t.Fatalf("a capacity refusal performed %d side effects: %v; it must touch nothing",
					len(calls), calls)
			}
		})
	}
}

// TestCreateBelowCapacityProceeds: the limit must not be a wall. With room, the
// create runs the full boot order.
//
// MUTATION: admit refuses at current == n-1 -> red here (the boundary is off by one
// in the refusing direction).
func TestCreateBelowCapacityProceeds(t *testing.T) {
	h := capacityHarness(t, 2, 1)
	if _, err := h.uc.CreateSandbox(context.Background(), validCreateCommand()); err != nil {
		t.Fatalf("sandbox.CreateSandbox below capacity: %v", err)
	}
	if len(h.calls()) == 0 {
		t.Fatal("a create below capacity performed no side effects")
	}
}

// TestCreateAtTheExactLimitIsRefused: current == n is FULL, so the next sandbox —
// the (n+1)th — is refused.
//
// MUTATION: admit uses current <= n, or the counter reports len+1 -> red, the equal
// case would be admitted.
func TestCreateAtTheExactLimitIsRefused(t *testing.T) {
	h := capacityHarness(t, 3, 3)
	if _, err := h.uc.CreateSandbox(context.Background(), validCreateCommand()); !errors.Is(err, sandbox.ErrAtCapacity) {
		t.Fatalf("sandbox.CreateSandbox with exactly the limit live: err = %v, want sandbox.ErrAtCapacity", err)
	}
}

// TestUnconfiguredCapacityNeverRefuses: with no limit set (0), every create is
// admitted however many are live. This is the live box's default and the reason the
// change is inert.
//
// MUTATION: treat 0 as a capacity -> red at every count, including 0.
func TestUnconfiguredCapacityNeverRefuses(t *testing.T) {
	for _, live := range []int{0, 1, 1000} {
		h := capacityHarness(t, 0, live)
		if _, err := h.uc.CreateSandbox(context.Background(), validCreateCommand()); err != nil {
			t.Fatalf("unconfigured capacity refused a create with %d live: %v", live, err)
		}
	}
}

// Testsandbox.ErrAtCapacityNamesTheLimit is the operator-facing half: the refusal must say
// what the limit is, because "at capacity" with no number sends the reader to the
// unit file to guess.
func TestErrAtCapacityNamesTheLimit(t *testing.T) {
	h := capacityHarness(t, 4, 4)
	_, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
	if !errors.Is(err, sandbox.ErrAtCapacity) {
		t.Fatalf("err = %v, want sandbox.ErrAtCapacity", err)
	}
	if !strings.Contains(err.Error(), "4") {
		t.Errorf("the refusal %q does not name the limit (4)", err)
	}
}

// TestRepoLiveIsTheStoredCount pins the real SandboxCounter. The capacity
// tests above substitute a counting double so they can state an exact count; that
// substitution is why THIS assertion has to exist separately, or a sandbox.Repo that
// reported len+1 would pass every one of them.
//
// MUTATION: Live() returns len(items)+1 -> red at 0 and at 2, the boundary the
// admission rule reads.
func TestRepoLiveIsTheStoredCount(t *testing.T) {
	repo := sandbox.NewRepo()
	if got := repo.Live(); got != 0 {
		t.Fatalf("empty sandbox.Repo.Live() = %d, want 0", got)
	}
	h := newSupport()
	for want := 1; want <= 2; want++ {
		sb, err := sandbox.NewCreateSandbox(h.deps()).CreateSandbox(context.Background(), validCreateCommand())
		if err != nil {
			t.Fatalf("create #%d: %v", want, err)
		}
		repo.Put(sb)
		if got := repo.Live(); got != want {
			t.Fatalf("after %d Put(s), sandbox.Repo.Live() = %d, want %d", want, got, want)
		}
	}
	if got := len(repo.IDs()); got != repo.Live() {
		t.Errorf("Repo.Live() = %d disagrees with len(IDs()) = %d", repo.Live(), got)
	}
}

// TestNewCreateSandboxRefusesADepsWithNoCapacityCounter is the wiring rule: a port a
// use case needs may not be nil, and a nil it never dereferenced would be a panic on
// the first create instead of a refusal at wiring.
//
// MUTATION: drop Sandboxes from sandbox.Deps.validate -> red, the constructor panics inside
// Live() with a nil dereference instead of sandbox.ErrMisconfigured.
func TestNewCreateSandboxRefusesADepsWithNoCapacityCounter(t *testing.T) {
	h := newSupport()
	d := h.deps()
	d.Sandboxes = nil
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("sandbox.NewCreateSandbox accepted a sandbox.Deps with no Sandboxes counter")
		}
		err, ok := r.(error)
		if !ok {
			t.Fatalf("panic value %v is not an error", r)
		}
		if !errors.Is(err, sandbox.ErrMisconfigured) {
			t.Fatalf("panic = %v, want sandbox.ErrMisconfigured", err)
		}
		if !strings.Contains(err.Error(), "Sandboxes") {
			t.Errorf("the refusal %q does not name the missing port", err)
		}
	}()
	sandbox.NewCreateSandbox(d)
}
