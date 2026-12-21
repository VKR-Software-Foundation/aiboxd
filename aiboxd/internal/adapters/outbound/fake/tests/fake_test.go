package tests

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
	"context"
	"errors"
	"reflect"
	"strconv"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/shared/image"
)

func TestRecorderOrder(t *testing.T) {
	r := fake.NewRecorder()
	r.Record("a")
	r.Record("b")
	if got := r.Calls(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("calls = %v, want [a b]", got)
	}
	// Calls returns a copy: mutating it must not alter the recording.
	calls := r.Calls()
	calls[0] = "mutated"
	if r.Calls()[0] != "a" {
		t.Fatal("Calls returned an aliased slice")
	}
	r.Reset()
	if len(r.Calls()) != 0 {
		t.Fatal("Reset did not clear")
	}
}

func TestRecorderNilSafe(t *testing.T) {
	var r *fake.Recorder
	r.Record("ignored")
	if r.Calls() != nil {
		t.Fatal("nil recorder returned calls")
	}
}

func TestFakesImplementPorts(t *testing.T) {
	// Compile-time assertions live in the fake files; this test pins them at
	// runtime too, so a signature drift is caught by `go test` and not only
	// by a consumer.
	var _ sandbox.Runtime = fake.NewRuntime(fake.NewRecorder())
	var _ sandbox.Network = fake.NewNetwork(fake.NewRecorder())
	var _ command.GuestAgent = fake.NewAgent(fake.NewRecorder())
	var _ sandbox.ArtifactStore = fake.NewArtifactStore(fake.NewRecorder())
	var _ sandbox.IDGenerator = fake.NewIDs()
}

// TestSnapshotIDsAreUnique: the fake mints snap-1, snap-2, ... and never
// repeats one, because a snapshot id becomes an immutable artifact name.
func TestSnapshotIDsAreUnique(t *testing.T) {
	g := fake.NewIDs()
	seen := map[string]bool{}
	for i := 1; i <= 3; i++ {
		id := g.NewSnapshotID()
		want := "snap-" + strconv.Itoa(i)
		if id != want {
			t.Fatalf("NewSnapshotID() #%d = %q, want %q", i, id, want)
		}
		if seen[id] {
			t.Fatalf("NewSnapshotID() repeated %q", id)
		}
		seen[id] = true
		if err := kernel.ValidateSnapshotID(id); err != nil {
			t.Fatalf("NewSnapshotID() = %q, which the domain refuses: %v", id, err)
		}
	}
	// It shares the generator with sandbox ids without collapsing them: the
	// first sandbox id is still sb-1 after three snapshot ids.
	if got := g.NewID(); got != "sb-1" {
		t.Fatalf("NewID() = %q after three snapshot ids, want sb-1", got)
	}
}

func TestRuntimeBootReportsDistinctPIDs(t *testing.T) {
	// The pid is what a real adapter would read from the jailer's pid file:
	// one per booted VM, never a scan result shared between VMs.
	rec := fake.NewRecorder()
	rt := fake.NewRuntime(rec)
	ctx := context.Background()

	m1, err := rt.Boot(ctx, sandbox.BootSpec{SandboxID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := rt.Boot(ctx, sandbox.BootSpec{SandboxID: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if m1.Ref() == m2.Ref() {
		t.Fatalf("both machines got ref %v", m1.Ref())
	}
	if m1.Ref() == 0 {
		t.Fatal("ref is zero")
	}
}

func TestRuntimeBootPreservesConsolePaths(t *testing.T) {
	// Readiness must be able to scan every candidate console file (README
	// constraint 4), so the fake must not collapse the list.
	rt := fake.NewRuntime(fake.NewRecorder())
	paths := []string{"serial.log", "fc-stderr.log"}
	m, err := rt.Boot(context.Background(), sandbox.BootSpec{SandboxID: "a", ConsoleLogPaths: paths})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.ConsoleLogs(); !reflect.DeepEqual(got, paths) {
		t.Fatalf("console logs = %v, want %v", got, paths)
	}
}

func TestRuntimeBootFailureLeaksNoMachine(t *testing.T) {
	rt := fake.NewRuntime(fake.NewRecorder())
	boom := errors.New("no kvm")
	rt.FailBoot(boom)

	if _, err := rt.Boot(context.Background(), sandbox.BootSpec{SandboxID: "a"}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if _, err := rt.Boot(context.Background(), sandbox.BootSpec{SandboxID: "a"}); !errors.Is(err, boom) {
		t.Fatalf("second boot err = %v, want boom", err)
	}
}

func TestRuntimeStopUnknownRefFails(t *testing.T) {
	rt := fake.NewRuntime(fake.NewRecorder())
	// The port passes the handle, not the ref; a handle for a machine this fake
	// never booted must still fail, so the fake is not a yes-man.
	if err := rt.Stop(context.Background(), fakeMachine{ref: 999}); err == nil {
		t.Fatal("Stop of an unknown ref = nil, want error")
	}
}

// fakeMachine is the minimal sandbox.Machine the Stop tests can construct without
// booting: the fake inspects only Ref.
type fakeMachine struct{ ref sandbox.MachineRef }

func (f fakeMachine) Ref() sandbox.MachineRef          { return f.ref }
func (f fakeMachine) ConsoleLogs() []string            { return nil }
func (f fakeMachine) VsockPath() string                { return "" }
func (f fakeMachine) GuestNetwork() sandbox.Attachment { return sandbox.Attachment{} }

func TestNetworkAttachIsPerSandbox(t *testing.T) {
	rec := fake.NewRecorder()
	n := fake.NewNetwork(rec)
	ctx := context.Background()

	a, err := n.Attach(ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	b, err := n.Attach(ctx, "two")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("attachments are identical: %+v", a)
	}
	if a.TAP() == "" || a.NetworkID() == "" || a.IP() == "" {
		t.Fatalf("attachment is incomplete: %+v", a)
	}
	if got := rec.Calls(); !reflect.DeepEqual(got, []string{"network.Attach", "network.Attach"}) {
		t.Fatalf("calls = %v", got)
	}
}

func TestAgentExecReturnsConfiguredResult(t *testing.T) {
	rec := fake.NewRecorder()
	a := fake.NewAgent(rec)
	want := command.ExecResult{ExitCode: 42, Stdout: []byte("o"), Stderr: []byte("e")}
	a.SetExecResult(want)

	got, err := a.Exec(context.Background(), &fake.Machine{}, command.Command{Path: "/bin/true"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	if len(a.Execs()) != 1 {
		t.Fatalf("execs = %v, want one", a.Execs())
	}
}

func TestFakeAgentRecordsProvisionSeparatelyFromWaitReady(t *testing.T) {
	// Parity with the port: Provision is its own verb, recorded under its own
	// label with the GuestSpec it was handed, so an app-level ordering
	// assertion can tell health from provisioning.
	rec := fake.NewRecorder()
	a := fake.NewAgent(rec)
	ctx := context.Background()
	m := &fake.Machine{}

	if err := a.WaitReady(ctx, m); err != nil {
		t.Fatal(err)
	}
	spec := sandbox.GuestSpec{SandboxID: "sb-x", Hostname: "sb-x"}
	if err := a.Provision(ctx, m, spec); err != nil {
		t.Fatal(err)
	}

	if got := rec.Calls(); !reflect.DeepEqual(got, []string{"agent.WaitReady", "agent.Provision"}) {
		t.Fatalf("calls = %v, want [agent.WaitReady agent.Provision]", got)
	}
	if a.ReadyCalls() != 1 || a.ProvisionCalls() != 1 {
		t.Fatalf("ready=%d provision=%d, want 1 each", a.ReadyCalls(), a.ProvisionCalls())
	}
	if got := a.Specs(); len(got) != 1 || got[0].SandboxID != "sb-x" {
		t.Fatalf("specs = %+v, want the GuestSpec Provision was given", got)
	}

	boom := errors.New("provision failed")
	a.FailProvision(boom)
	if err := a.Provision(ctx, m, spec); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
}

func TestArtifactStoreIsDeterministic(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewArtifactStore(rec)
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	first, err := s.Materialize(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Materialize(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("artifacts differ per call: %+v vs %+v", first, second)
	}
	if first.KernelPath == "" || first.RootFSPath == "" {
		t.Fatalf("artifact missing paths: %+v", first)
	}
}

func TestIDsAreSequentialAndDistinct(t *testing.T) {
	g := fake.NewIDs()
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		id := g.NewID()
		if id == "" {
			t.Fatal("empty id")
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}
