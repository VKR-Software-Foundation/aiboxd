package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/process"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// The Stop tests: the jail tree is removed, evidence is preserved when the kill
// fails, a stop of an exited VM is safe, and a ref, a foreign machine or nil are
// refused.

// fakeMachine is the handle the Stop tests hand to the controller: a
// *boot.Machine the adapter itself would have returned, with the fields Stop
// reads.
func fakeMachine(ref model.MachineRef, jailDir string) *boot.Machine {
	return boot.NewMachine(ref, nil, "", model.Attachment{}, jailDir)
}

// newTestRuntime returns a controller that is never asked to boot.
func newTestRuntime(t *testing.T) *process.Controller {
	t.Helper()
	cfg, err := config.New(config.Config{
		JailerPath: "/nonexistent/jailer",
		ExecPath:   "/nonexistent/firecracker",
		ChrootBase: t.TempDir(),
		NetNSDir:   "/var/run/netns",
	})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	return process.New(cfg)
}

// TestStopRemovesTheJailTree: a stub jailer has staged a tree and is still
// alive; after Stop the tree must be gone and the process must be dead.
//
// This is the leak this change exists to fix: before Stop took the handle, the
// jail directory — including the ~196 MiB kernel copy — survived every stop.
//
// It ALSO pins the copy-back: the staged writable is the file Firecracker opens
// read-write, so it is where the guest's writes are. Removing the tree without
// copying it back first is what made every clean stop lose every guest write, so
// this test asserts both halves of the same step.
func TestStopRemovesTheJailTree(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	// A representative jail: the staged images plus the config and pid file.
	for _, name := range []string{"root/vmlinux", "root/rootfs.erofs", "root/fc.json", "root/fc.sock"} {
		p := filepath.Join(jailDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "pre-boot", "guest-writes")
	sleeper := startSleeper(t)
	m := copybackMachine(model.MachineRef(sleeper.Process.Pid), jailDir, host)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s still exists after Stop (stat err = %v)", jailDir, err)
	}
	if got := readFileOrFail(t, host); got != "guest-writes" {
		t.Fatalf("host writable = %q, want the jail copy's %q: the guest's writes were discarded with the tree", got, "guest-writes")
	}
	// The sleeper is this process's child, so it is a zombie until reaped and a
	// zombie still answers kill -0. Reap it here: that is the test cleaning up
	// after Stop, not Stop's job (its own parent owns reaping).
	_ = sleeper.Wait()
	if err := syscall.Kill(sleeper.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("pid %d still signalable after Stop (kill -0 = %v)", sleeper.Process.Pid, err)
	}
}

// TestStopLeavesTheJailTreeWhenTheKillFails is the evidence-preservation
// property, not a nicety: if the process will not die, the staged fc.json and
// fc-stderr.log are the only artifacts that explain why, and a running VMM still
// holds its rootfs open.
//
// The kill is made to fail by having Stop target a pid this process may not
// signal (pid 1 is the only such process a test can rely on without root), and
// the jail tree must survive with an error naming the reason.
func TestStopLeavesTheJailTreeWhenTheKillFails(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(jailDir, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(1, 0); !errors.Is(err, syscall.EPERM) {
		t.Skipf("pid 1 is signalable here (kill -0 = %v); cannot simulate a failing kill without root", err)
	}
	m := fakeMachine(model.MachineRef(1), jailDir)

	err := rt.Stop(context.Background(), m)
	if err == nil {
		t.Fatal("Stop = nil, want an error when the kill is refused")
	}
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("Stop err = %v, want it to wrap EPERM so the reason is readable", err)
	}
	if _, statErr := os.Stat(filepath.Join(jailDir, "fc.json")); statErr != nil {
		t.Fatalf("jail tree was removed after a failed kill: %v; the evidence is gone", statErr)
	}
}

// TestStopIsStillSafeForAnAlreadyExitedVM: ESRCH is gone, so the stop succeeds
// AND the tree is still cleaned — the exit must not skip the teardown.
func TestStopIsStillSafeForAnAlreadyExitedVM(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(jailDir, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A pid that is certainly not running: above any configured pid_max.
	m := fakeMachine(model.MachineRef(1<<22), jailDir)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop of an already-exited VM = %v, want nil", err)
	}
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s survived a stop of an already-exited VM", jailDir)
	}
	// And again: a second stop of a dead VM with an absent tree is nil.
	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("second Stop = %v, want nil", err)
	}
}

// TestStopTakesTheMachineNotTheRef pins the signature at compile time.
//
// A ref is not a ports.Machine, so the assignment below cannot compile if Stop
// ever goes back to taking a MachineRef; and the method expression is typed
// func(*process.Controller, context.Context, ports.Machine) error, so a signature drift
// fails the build rather than a test. The runtime assertion adds the half a
// compiler cannot check: that the declared interface really is the one Stop
// implements.
func TestStopTakesTheMachineNotTheRef(t *testing.T) {
	// 1. The method value has Stop's exact signature. If Stop ever takes a
	//    MachineRef again, this assignment fails to compile.
	var stop func(*process.Controller, context.Context, ports.Machine) error = (*process.Controller).Stop
	if stop == nil {
		t.Fatal("(*process.Controller).Stop has no value")
	}

	// 3. The negative is a static declaration, not a runtime check: this
	//    interface embeds ports.Machine and is implemented by *boot.Machine,
	//    while a bare MachineRef implements neither.
	var asMachine ports.Machine = fakeMachine(7, t.TempDir())
	if asMachine.Ref() != 7 {
		t.Fatalf("handle lost its ref: %v", asMachine.Ref())
	}
}

// TestStopRejectsARefThatIsNotAPid guards the signal path: pid 0 and negative
// pids address process groups, so they must be refused rather than signalled.
func TestStopRejectsARefThatIsNotAPid(t *testing.T) {
	rt := newTestRuntime(t)
	for _, ref := range []model.MachineRef{0, -1} {
		jailDir := t.TempDir()
		if err := rt.Stop(context.Background(), fakeMachine(ref, jailDir)); !errors.Is(err, config.ErrInvalidRef) {
			t.Fatalf("Stop(%d) = %v, want ErrInvalidRef", ref, err)
		}
	}
}

// TestStopRejectsAForeignMachine: a handle this adapter did not boot has no
// jail directory to remove and no pid it is authorised to know, so it is
// refused instead of guessed at.
func TestStopRejectsAForeignMachine(t *testing.T) {
	rt := newTestRuntime(t)
	if err := rt.Stop(context.Background(), foreignMachine{ref: 1234}); !errors.Is(err, process.ErrMachineNotOurs) {
		t.Fatalf("Stop(foreign) = %v, want process.ErrMachineNotOurs", err)
	}
}

// TestStopRejectsANilMachine keeps a nil handle from panicking on Ref().
func TestStopRejectsANilMachine(t *testing.T) {
	rt := newTestRuntime(t)
	if err := rt.Stop(context.Background(), nil); err == nil {
		t.Fatal("Stop(nil) = nil, want an error")
	}
}

// foreignMachine is any ports.Machine that is not this adapter's *boot.Machine.
type foreignMachine struct{ ref model.MachineRef }

func (f foreignMachine) Ref() model.MachineRef { return f.ref }

func (f foreignMachine) ConsoleLogs() []string { return nil }

func (f foreignMachine) VsockPath() string { return "" }

func (f foreignMachine) GuestNetwork() model.Attachment { return model.Attachment{} }

// startSleeper starts a real process that stays alive until it is killed.
func startSleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	sleeper := exec.Command("/bin/sh", "-c", "exec sleep 60")
	if err := sleeper.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		_ = sleeper.Process.Kill()
		_ = sleeper.Wait()
	})
	return sleeper
}
