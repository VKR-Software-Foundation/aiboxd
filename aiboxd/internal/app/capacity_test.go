package app

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/domain"
)

// countingRepo is a ports.SandboxCounter whose count the test sets. It is a
// standalone double rather than the real Repo so "exactly at the limit" can be
// stated without creating n sandboxes through the fakes.
type countingRepo struct{ live int }

func (c *countingRepo) Live() int { return c.live }

// capacityHarness is the shared fakes plus the two things capacity needs: a
// counter the test controls and a limit it sets.
func capacityHarness(t *testing.T, limit, live int) *harness {
	t.Helper()
	max, err := domain.NewMaxSandboxes(limit)
	if err != nil {
		t.Fatalf("NewMaxSandboxes(%d): %v", limit, err)
	}
	h := newHarness()
	d := h.deps()
	d.Capacity = max
	d.Sandboxes = &countingRepo{live: live}
	h.uc = NewCreateSandbox(d)
	return h
}

// TestCreateAtCapacityRefusedBeforeAnySideEffect is the whole point of putting the
// check at the TOP of the create path: a refusal that has already materialised an
// artifact, attached a network or booted a VM has to compensate all of them, and
// any compensation that itself fails leaks for the life of the process. A refusal
// at the door touches nothing.
//
// The assertion is the RECORDER's call list, not only the error: "returns
// ErrAtCapacity" alone is satisfied by a create that boots first and refuses after
// compensating, which is exactly the behaviour this rules out.
//
// MUTATION: move the admit check after provision -> red, the recorder holds the
// whole boot order while the error is still ErrAtCapacity.
func TestCreateAtCapacityRefusedBeforeAnySideEffect(t *testing.T) {
	for _, live := range []int{2, 3, 9} {
		t.Run("limit2-live"+strconv.Itoa(live), func(t *testing.T) {
			h := capacityHarness(t, 2, live)
			sb, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
			if !errors.Is(err, ErrAtCapacity) {
				t.Fatalf("CreateSandbox at capacity: err = %v, want ErrAtCapacity", err)
			}
			if sb != nil {
				t.Errorf("CreateSandbox returned a sandbox %v alongside a capacity refusal", sb.ID())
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
		t.Fatalf("CreateSandbox below capacity: %v", err)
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
	if _, err := h.uc.CreateSandbox(context.Background(), validCreateCommand()); !errors.Is(err, ErrAtCapacity) {
		t.Fatalf("CreateSandbox with exactly the limit live: err = %v, want ErrAtCapacity", err)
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

// TestErrAtCapacityNamesTheLimit is the operator-facing half: the refusal must say
// what the limit is, because "at capacity" with no number sends the reader to the
// unit file to guess.
func TestErrAtCapacityNamesTheLimit(t *testing.T) {
	h := capacityHarness(t, 4, 4)
	_, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
	if !errors.Is(err, ErrAtCapacity) {
		t.Fatalf("err = %v, want ErrAtCapacity", err)
	}
	if !strings.Contains(err.Error(), "4") {
		t.Errorf("the refusal %q does not name the limit (4)", err)
	}
}

// TestRepoLiveIsTheStoredCount pins the real ports.SandboxCounter. The capacity
// tests above substitute a counting double so they can state an exact count; that
// substitution is why THIS assertion has to exist separately, or a Repo that
// reported len+1 would pass every one of them.
//
// MUTATION: Live() returns len(items)+1 -> red at 0 and at 2, the boundary the
// admission rule reads.
func TestRepoLiveIsTheStoredCount(t *testing.T) {
	repo := NewRepo()
	if got := repo.Live(); got != 0 {
		t.Fatalf("empty Repo.Live() = %d, want 0", got)
	}
	h := newHarness()
	for want := 1; want <= 2; want++ {
		sb, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
		if err != nil {
			t.Fatalf("create #%d: %v", want, err)
		}
		repo.Put(sb)
		if got := repo.Live(); got != want {
			t.Fatalf("after %d Put(s), Repo.Live() = %d, want %d", want, got, want)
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
// MUTATION: drop Sandboxes from Deps.validate -> red, the constructor panics inside
// Live() with a nil dereference instead of ErrMisconfigured.
func TestNewCreateSandboxRefusesADepsWithNoCapacityCounter(t *testing.T) {
	h := newHarness()
	d := h.deps()
	d.Sandboxes = nil
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("NewCreateSandbox accepted a Deps with no Sandboxes counter")
		}
		err, ok := r.(error)
		if !ok {
			t.Fatalf("panic value %v is not an error", r)
		}
		if !errors.Is(err, ErrMisconfigured) {
			t.Fatalf("panic = %v, want ErrMisconfigured", err)
		}
		if !strings.Contains(err.Error(), "Sandboxes") {
			t.Errorf("the refusal %q does not name the missing port", err)
		}
	}()
	NewCreateSandbox(d)
}
