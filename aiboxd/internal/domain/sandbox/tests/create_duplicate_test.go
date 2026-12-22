package tests

import (
	"context"
	"errors"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
)

// A create that NAMES an id it already holds is a conflict, not a silent
// adoption: 409 sandbox_exists. Adopting the existing sandbox would hand back a
// handle whose preserved disk (or live sandbox) the caller never asked for, and
// two clients would then share one aggregate.

// TestCreateDuplicateNameIs409AndKeepsPreservedDisk: the second create with the
// same id is refused BEFORE any side effect, so nothing is materialised,
// booted or discarded — and the first sandbox's preserved snapshot survives.
func TestCreateDuplicateNameIs409AndKeepsPreservedDisk(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	// Stop it, so the sandbox the duplicate would have overwritten has a
	// PRESERVED disk: the case where an adopting create is destructive.
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// The create and the stop must see the same catalogue: the duplicate rule is
	// a lookup in the REPOSITORY, and a create wired to a different store would
	// adopt the id instead of refusing it.
	repo := repoWith(sb)
	h.uc = sandbox.NewCreateSandbox(repoDeps(h.deps(), repo))
	h.rec.Reset()

	cmd := validCreateCommand()
	cmd.ID = sb.ID()
	got, err := h.creater().CreateSandbox(context.Background(), cmd)
	if !errors.Is(err, sandbox.ErrSandboxExists) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxExists", err)
	}
	if got != nil {
		t.Fatalf("sandbox.CreateSandbox returned %v, want nil: a refused create has no aggregate", got)
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Fatalf("a refused duplicate produced side effects: %v", calls)
	}
	if st := repoMustGet(t, repo, sb.ID()); st != sb {
		t.Fatalf("the repo now holds %v, want the original %v", st, sb)
	}
	if !sb.WritablePreserved() {
		t.Fatal("the duplicate create cleared the original's WritablePreserved flag")
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want the original Stopped untouched", sb.State())
	}
}

// TestCreateWithASuppliedIDLocksAndStoresIt: a create that names its id takes the
// per-sandbox lock for the minted-or-supplied id, so a resume cannot start from a
// half-built sandbox with the same name.
func TestCreateWithASuppliedIDLocksAndStoresIt(t *testing.T) {
	h := newSupport()

	// Hold the lock the supplied id names: the create must wait rather than run
	// beside whatever holds it.
	release, err := h.locks.Acquire(context.Background(), "sb-fixed")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	waiting := h.waitSignal()
	done := make(chan error, 1)
	go func() {
		cmd := validCreateCommand()
		cmd.ID = "sb-fixed"
		_, err := h.creater().CreateSandbox(context.Background(), cmd)
		done <- err
	}()
	select {
	case got := <-waiting:
		if got != "sb-fixed" {
			t.Fatalf("create waited on lock %q, want sb-fixed", got)
		}
	case err := <-done:
		t.Fatalf("sandbox.CreateSandbox returned %v while the lock for its id was held", err)
	case <-time.After(5 * time.Second):
		t.Fatal("sandbox.CreateSandbox never contended for its id lock")
	}
	select {
	case err := <-done:
		t.Fatalf("sandbox.CreateSandbox returned %v while the lock for its id was held", err)
	default:
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("create: %v", err)
	}
	if n := h.locks.Held(); n != 0 {
		t.Fatalf("the lock table holds %d entr(ies) after a create, want 0", n)
	}
}

// repoMustGet is repo.Get for a test that treats a miss as a setup failure.
func repoMustGet(t *testing.T, repo *sandbox.Repo, id string) *sandbox.Sandbox {
	t.Helper()
	sb, err := repo.Get(id)
	if err != nil {
		t.Fatalf("repo.Get(%q): %v", id, err)
	}
	return sb
}

// repoDeps is deps with its sandbox counter replaced by repo, so a use case and
// the test's catalogue are the same store: the duplicate-name rule reads the
// catalogue through sandbox.Deps.Sandboxes, and admission counts the same objects.
func repoDeps(deps sandbox.Deps, repo *sandbox.Repo) sandbox.Deps {
	deps.Sandboxes = repo
	return deps
}

// TestCreateMintedIDIsLockedBeforePut: an UNNAMED create mints its id and takes
// the same lock for it, so a stop that raced the create on the minted id would
// serialize behind it rather than tear down a sandbox mid-provision.
func TestCreateMintedIDIsLockedBeforePut(t *testing.T) {
	h := newSupport()
	sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if sb.ID() != "sb-1" {
		t.Fatalf("id = %q, want the minted sb-1", sb.ID())
	}
	if n := h.locks.Held(); n != 0 {
		t.Fatalf("the lock table holds %d entr(ies) after a create, want 0", n)
	}
	// The minted id is acquirable: the lock was released, not leaked.
	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire the minted id: %v", err)
	}
	release()
}

// TestCreateRefusesAnInvalidSuppliedIDBeforeLocking: the id is validated as part
// of building the aggregate, so a refusal leaves no lock entry and no side effect.
func TestCreateRefusesAnInvalidSuppliedIDBeforeLocking(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.ID = "alpine_3.20"
	_, err := h.creater().CreateSandbox(context.Background(), cmd)
	if !errors.Is(err, sandbox.ErrInvalidID) {
		t.Fatalf("err = %v, want sandbox.ErrInvalidID", err)
	}
	if n := h.locks.Held(); n != 0 {
		t.Fatalf("a refused create left %d lock entr(ies)", n)
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Fatalf("a refused create produced side effects: %v", calls)
	}
}
