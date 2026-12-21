package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/jail"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"errors"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Boot enforces confinement before it reports a machine ready: a VMM whose
// post-start check fails is killed, its staged tree removed, and Boot returns an
// error naming the confinement failure. A passing check leaves the normal boot
// path untouched.

func TestBootRefusesAConfinedMismatch(t *testing.T) {
	h := newHarness(t, nil)
	sleeper := startSleepingChild(t, "60")
	pid := sleeper.Process.Pid
	h.setEnv(t, map[string]string{"FAKE_PID": strconv.Itoa(pid)})
	// The fake proc view reports the wrong uid for the pid the fake jailer
	// named, so the confinement check must refuse.
	h.installProc(t, pid, 999, 1000)

	m, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil error, want a confinement failure")
	}
	if m != nil {
		t.Fatalf("Boot returned a machine %v alongside the confinement failure", m)
	}
	if !errors.Is(err, jail.ErrNotConfined) {
		t.Fatalf("Boot error = %v, want it to wrap jail.ErrNotConfined", err)
	}
	if !strings.Contains(err.Error(), "confinement") {
		t.Fatalf("Boot error = %v, want it to name the confinement failure", err)
	}
	assertJailGone(t, h.sandboxDir)
	if left := h.rt.PendingCount(); left != 0 {
		t.Fatalf("a refused boot left %d tracked launches", left)
	}

	// The unconfined VMM must have been killed and awaited by Boot's cleanup.
	waitDone := make(chan error, 1)
	go func() { waitDone <- sleeper.Wait() }()
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Boot did not kill the unconfined VMM before returning")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("pid %d is still signalable after the refused boot (kill -0 = %v)", pid, err)
	}
}

func TestBootWithConfinedProcStillBoots(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot with a confined fake proc view = %v, want nil", err)
	}
	if m == nil {
		t.Fatal("Boot returned a nil machine")
	}
	if got := m.Ref(); got != provenPid {
		t.Fatalf("Boot Ref() = %v, want %v", got, provenPid)
	}
}

func TestBootCallsConfinementCheckWithTheSandboxIdentity(t *testing.T) {
	h := newHarness(t, nil)
	base := jail.New(1000, 1000)
	base.ProcRoot = h.procRoot
	var (
		calls   int
		gotRef  model.MachineRef
		gotID   string
		gotHost string
	)
	h.rt.SetConfinementCheck(func(ref model.MachineRef, sandboxID, hostTree string) error {
		calls++
		gotRef, gotID, gotHost = ref, sandboxID, hostTree
		return base.CheckConfinement(ref, sandboxID, hostTree)
	})

	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if calls != 1 {
		t.Fatalf("confinement check called %d times, want exactly once", calls)
	}
	if gotRef != provenPid {
		t.Fatalf("confinement check ref = %v, want the pid from the pid file %v", gotRef, provenPid)
	}
	if gotID != h.spec.SandboxID || gotID == "" {
		t.Fatalf("confinement check sandboxID = %q, want %q", gotID, h.spec.SandboxID)
	}
	wantHost := h.rt.Config().ChrootBase
	if gotHost != wantHost || gotHost == "" {
		t.Fatalf("confinement check hostTree = %q, want ChrootBase %q", gotHost, wantHost)
	}
}
