package tests

import (
	"errors"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
)

// TestOnChangeFiresAfterEachSuccessfulMutationAndNotOnRefusal pins the
// persistence hook contract: every successful mutator calls it once, every
// refused call calls it zero times, and it runs OUTSIDE the aggregate lock (the
// hook reads State() itself).
func TestOnChangeFiresAfterEachSuccessfulMutationAndNotOnRefusal(t *testing.T) {
	sb := newTestSandbox(t)
	calls := 0
	sb.SetOnChange(func() {
		calls++
		_ = sb.State() // would deadlock if the hook ran under s.mu
	})

	refuse := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: succeeded, want refusal", name)
		}
	}
	zero := time.Time{}

	// Refused before any state change: no hook call.
	refuse("Advance illegal", sb.Advance(sandbox.StateReady))
	refuse("Attach invalid", sb.Attach(sandbox.Attachment{}))
	refuse("SetMachineRef in Pending", sb.SetMachineRef(1))
	refuse("ForgetMachine in Pending", sb.ForgetMachine())
	refuse("NewSession in Pending", sb.NewSession())
	refuse("SettleResume in Pending", sb.SettleResume())
	refuse("SettleStop in Pending", sb.SettleStop("", zero, "", false))
	refuse("SettleStop invalid snapshot", sb.SettleStop("../bad", zero, "", false))
	refuse("SetWritablePreserved in Pending", sb.SetWritablePreserved(true))
	refuse("SetCurrentSnapshot invalid id", sb.SetCurrentSnapshot("../bad"))
	refuse("SetCurrentSnapshot in Pending", sb.SetCurrentSnapshot("snap-1"))
	refuse("ForgetSnapshot in Pending", sb.ForgetSnapshot())
	refuse("ClearNetwork in Pending", sb.ClearNetwork())
	refuse("SetSnapshottedAt in Pending", sb.SetSnapshottedAt(zero))
	refuse("SetStopReason in Pending", sb.SetStopReason("x"))
	if calls != 0 {
		t.Fatalf("refusals fired the hook %d time(s), want 0", calls)
	}

	// Each successful mutation fires exactly once.
	step := func(name string, fn func() error) {
		t.Helper()
		before := calls
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if calls != before+1 {
			t.Fatalf("%s: hook calls = %d, want %d", name, calls, before+1)
		}
	}
	step("Advance Booting", func() error { return sb.Advance(sandbox.StateBooting) })
	step("Attach", func() error { return sb.Attach(validAttachment()) })
	step("SetMachineRef", func() error { return sb.SetMachineRef(42) })
	step("Advance Ready", func() error { return sb.Advance(sandbox.StateReady) })
	step("SetSnapshottedAt", func() error { return sb.SetSnapshottedAt(mustTime(t)) })
	step("SetCurrentSnapshot", func() error { return sb.SetCurrentSnapshot("snap-1") })
	step("ForgetSnapshot", func() error { return sb.ForgetSnapshot() })
	step("Advance Stopping", func() error { return sb.Advance(sandbox.StateStopping) })
	step("SetWritablePreserved", func() error { return sb.SetWritablePreserved(true) })
	step("ForgetMachine", func() error { return sb.ForgetMachine() })
	step("ClearNetwork", func() error { return sb.ClearNetwork() })
	step("SettleStop", func() error { return sb.SettleStop("snap-2", mustTime(t), sandbox.StopReasonSnapshot, true) })
	step("SetStopReason", func() error { return sb.SetStopReason("other") })
	step("NewSession", func() error { return sb.NewSession() })
	step("SettleResume", func() error { return sb.SettleResume() })

	// Refused after mutations: no hook call.
	before := calls
	if err := sb.NewSession(); !errors.Is(err, sandbox.ErrInvalidTransition) {
		t.Fatalf("NewSession in Ready = %v, want ErrInvalidTransition", err)
	}
	if err := sb.SetCurrentSnapshot("../bad"); err == nil {
		t.Fatal("SetCurrentSnapshot(../bad) succeeded, want refusal")
	}
	if calls != before {
		t.Fatalf("refusals fired the hook %d time(s), want 0", calls-before)
	}
}

// TestOnChangeReconcileFiresOnlyWhenChanged pins the restart reconcile hook.
func TestOnChangeReconcileFiresOnlyWhenChanged(t *testing.T) {
	sb := newTestSandbox(t)
	calls := 0
	sb.SetOnChange(func() { calls++ })

	if err := sb.ReconcileAfterRestart(); err != nil {
		t.Fatalf("ReconcileAfterRestart: %v", err)
	}
	if calls != 1 {
		t.Fatalf("reconcile hook calls = %d, want 1", calls)
	}
	if err := sb.ReconcileAfterRestart(); err != nil {
		t.Fatalf("second ReconcileAfterRestart: %v", err)
	}
	if calls != 1 {
		t.Fatalf("idempotent reconcile hook calls = %d, want still 1", calls)
	}
}
