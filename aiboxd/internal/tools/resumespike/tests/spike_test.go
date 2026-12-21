package tests

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/shared/kernel"
	"aiboxd/internal/tools/resumespike"
)

// mode aliases the production seam so the wrapper modes below embed it with the
// same short name the in-package tests used.
type mode = resumespike.Mode

// TestFakeStoreSweepKeepsPreservedSandboxes is the guard for the one entry in the
// store surface that can destroy data. A preserved disk lives at
// sandboxes/<id>/snapshot.ext4, so a sandbox that is no longer LIVE but whose id
// is in liveSnapshots must survive the sweep. Dropping liveSnapshots from the
// keep set would delete every preserved sandbox on the next daemon start.
func TestFakeStoreSweepKeepsPreservedSandboxes(t *testing.T) {
	s := resumespike.NewFakeStore()
	for _, id := range []string{"live", "preserved", "orphan"} {
		if _, err := s.Writable(context.Background(), resumespike.Artifact{}, id); err != nil {
			t.Fatalf("Writable(%q): %v", id, err)
		}
	}
	removed, err := s.SweepTransient(context.Background(), []string{"live"}, []string{"preserved"})
	if err != nil {
		t.Fatalf("SweepTransient: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1 (only the orphan)", removed)
	}
	if _, err := os.Stat(s.Dir() + "/sandboxes/preserved/artifact.ext4"); err != nil {
		t.Errorf("the preserved sandbox was swept: %v", err)
	}
	if _, err := os.Stat(s.Dir() + "/sandboxes/live/artifact.ext4"); err != nil {
		t.Errorf("the live sandbox was swept: %v", err)
	}
	if _, err := os.Stat(s.Dir() + "/sandboxes/orphan"); !os.IsNotExist(err) {
		t.Errorf("the orphan survived the sweep: %v", err)
	}
}

// TestFakeStoreDiscardWritableLeavesTheSnapshot is the other destructive edge:
// DiscardWritable is the RESUME-failure cleanup and must remove only
// artifact.ext4, never the snapshot the next attempt resumes from.
func TestFakeStoreDiscardWritableLeavesTheSnapshot(t *testing.T) {
	s := resumespike.NewFakeStore()
	ctx := context.Background()
	if _, err := s.Writable(ctx, resumespike.Artifact{}, "sb"); err != nil {
		t.Fatalf("Writable: %v", err)
	}
	if _, err := s.Preserve(ctx, "sb"); err != nil {
		t.Fatalf("Preserve: %v", err)
	}
	if _, err := s.Reopen(ctx, resumespike.Artifact{}, "sb"); err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if err := s.DiscardWritable(ctx, "sb"); err != nil {
		t.Fatalf("DiscardWritable: %v", err)
	}
	if _, err := os.Stat(s.Dir() + "/sandboxes/sb/artifact.ext4"); !os.IsNotExist(err) {
		t.Errorf("artifact.ext4 survived DiscardWritable: %v", err)
	}
	if _, err := os.Stat(s.Dir() + "/sandboxes/sb/snapshot.ext4"); err != nil {
		t.Errorf("DiscardWritable removed the snapshot: %v", err)
	}
	// A second call is success, as the port requires.
	if err := s.DiscardWritable(ctx, "sb"); err != nil {
		t.Errorf("DiscardWritable on a missing writable = %v, want nil", err)
	}
}

// TestFakeGuestSyncReportsFailure proves the fake models the real contract that a
// failed flush is an ERROR and not a silent "clean", so a caller cannot mistake
// a dirty disk for a preserved one.
func TestFakeGuestSyncReportsFailure(t *testing.T) {
	g := resumespike.NewFakeGuest()
	if err := g.Sync(context.Background(), resumespike.NewFakeMachine(1)); err != nil {
		t.Errorf("Sync with no fault = %v, want nil", err)
	}
	g.SetSyncErr(errStubBoot)
	if err := g.Sync(context.Background(), resumespike.NewFakeMachine(1)); err == nil {
		t.Error("Sync with syncErr set = nil, want the error")
	}
}

// TestFakeGuestResumeRecordsSeparately keeps the two verbs distinguishable, so a
// resume path that calls Resume can be told apart from one that calls Provision.
func TestFakeGuestResumeRecordsSeparately(t *testing.T) {
	g := resumespike.NewFakeGuest()
	m := resumespike.NewFakeMachine(7)
	if err := g.Resume(context.Background(), m, resumespike.GuestSpec{SandboxID: "sb"}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if refs := g.ResumeRefs(); len(refs) != 1 || refs[0] != 7 {
		t.Errorf("resumeRefs = %v, want [7]", refs)
	}
	if got := len(g.ProvisionRefs()); got != 0 {
		t.Errorf("Resume recorded %d Provision calls, want 0", got)
	}
}

// TestFakeBackendProvesTheFlow is the smoke gate: the whole command, exactly as
// an operator runs it, must exit 0 and print the one stable PASS line.
func TestFakeBackendProvesTheFlow(t *testing.T) {
	var out, errb bytes.Buffer
	if code := resumespike.Run(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("run exit %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	if got := lastLine(out.String()); got != resumespike.PassLine {
		t.Errorf("result line = %q, want %q\nfull:\n%s", got, resumespike.PassLine, out.String())
	}
}

// TestWritableIsKeptAcrossResume is the core assertion, made where it can be
// observed without KVM: the disk must still exist when the second VM boots, and
// Discard must run exactly once, in cleanup, after both boot cycles.
func TestWritableIsKeptAcrossResume(t *testing.T) {
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	store := resumespike.NewFakeStore()
	guest := resumespike.NewFakeGuest()
	mode := resumespike.NewFakeMode(guest, store)

	var s resumespike.State
	var out bytes.Buffer
	if err := s.RunProbe(context.Background(), &o, store, mode, &out); err != nil {
		t.Fatalf("runProbe: %v\n%s", err, out.String())
	}

	if got := len(store.Discarded()); got != 1 {
		t.Fatalf("Discard calls = %d, want exactly 1 (cleanup only)", got)
	}
	// The stop must precede the second boot, and the guest must have flushed
	// BEFORE the kill: marker-write → sync → stop. The guest and the mode share
	// one ledger, so this is a single ordered sequence and not two timelines
	// asserted independently, which could not observe the ordering at all.
	want := "attach,boot,marker-write,sync,stop,attach,boot,stop"
	if got := strings.Join(mode.Events(), ","); got != want {
		t.Errorf("event order = %s\n              want %s", got, want)
	}
	if s.SyncOut != "ok" || s.SyncErr != nil {
		t.Errorf("sync = %q err=%v, want ok", s.SyncOut, s.SyncErr)
	}
	if !strings.Contains(s.WritablePath, "/sandboxes/") {
		t.Errorf("writable path = %q, want a per-sandbox artifact", s.WritablePath)
	}
	// Two Provisions on two DIFFERENT machines: the resume is a second guest
	// boot cycle, which is the premise the probe rests on.
	refs := guest.ProvisionRefs()
	if len(refs) != 2 || refs[0] == refs[1] {
		t.Errorf("provision refs = %v, want two distinct machines", refs)
	}
	if s.MarkerFirst == "" || s.MarkerSecond != s.MarkerFirst {
		t.Errorf("marker before=%q after=%q", s.MarkerFirst, s.MarkerSecond)
	}
	if s.BootIDFirst == s.BootIDSecond {
		t.Errorf("boot id did not change: %q", s.BootIDFirst)
	}
}

// TestProbeFailsWhenTheMarkerIsLost proves the assertion is load-bearing: a guest
// that does not keep the file must make the probe fail, not PASS.
func TestProbeFailsWhenTheMarkerIsLost(t *testing.T) {
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	store := resumespike.NewFakeStore()
	guest := resumespike.NewFakeGuest()
	mode := &forgettingMode{mode: resumespike.NewFakeMode(guest, store), guest: guest}

	var s resumespike.State
	var out bytes.Buffer
	if err := s.RunProbe(context.Background(), &o, store, mode, &out); err == nil {
		t.Fatalf("runProbe reported success with a lost marker\n%s", out.String())
	}
}

// TestProbeFailsWhenTheBootIDIsUnchanged proves the fresh-VM claim is checked: a
// mode that reports the same boot id on both boots must fail.
func TestProbeFailsWhenTheBootIDIsUnchanged(t *testing.T) {
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	store := resumespike.NewFakeStore()
	guest := resumespike.NewFakeGuest()
	mode := &staleBootMode{mode: resumespike.NewFakeMode(guest, store), guest: guest}

	var s resumespike.State
	var out bytes.Buffer
	if err := s.RunProbe(context.Background(), &o, store, mode, &out); err == nil {
		t.Fatalf("runProbe reported success with an unchanged boot id\n%s", out.String())
	}
}

// TestCleanupDiscardsOnFailure is the failure-path half of the contract: a probe
// that dies during the first boot cycle must still discard the writable, so a
// half-run leaves no disk behind.
func TestCleanupDiscardsOnFailure(t *testing.T) {
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	store := resumespike.NewFakeStore()
	guest := resumespike.NewFakeGuest()
	mode := &failingStartMode{mode: resumespike.NewFakeMode(guest, store), guest: guest}

	var s resumespike.State
	var out bytes.Buffer
	if err := s.RunProbe(context.Background(), &o, store, mode, &out); err == nil {
		t.Fatalf("runProbe reported success although the boot failed")
	}
	if got := len(store.Discarded()); got != 1 {
		t.Errorf("Discard calls after a failed boot = %d, want 1", got)
	}
}

// TestTheRootfsProbeListsRatherThanReads is the regression guard for the one
// defect the first real run found: `/bin/cat /etc` answers "Is a directory" on a
// HEALTHY container rootfs, so the check accused the resume of wiping a rootfs
// that was intact. The probe must LIST the directory, and the fake must answer
// the listing non-empty.
func TestTheRootfsProbeListsRatherThanReads(t *testing.T) {
	g := resumespike.NewFakeGuest()
	m := resumespike.NewFakeMachine(1)

	// The old form must fail, and specifically as the real guest failed. If the
	// fake ever answers this again, the fake has stopped modelling the guest and
	// the guard below becomes vacuous.
	if res, err := g.Exec(context.Background(), m, resumespike.Command{Path: "/bin/cat", Args: []string{resumespike.ContainerRootfsProbe}}); err != nil || res.ExitCode == 0 {
		t.Fatalf("cat %s in the fake = (%v, %v), want a non-zero exit as a real cat gives",
			resumespike.ContainerRootfsProbe, res.ExitCode, err)
	}

	res, err := g.Exec(context.Background(), m, resumespike.Command{Path: "/bin/sh", Args: []string{"-c", resumespike.ContainerRootfsListScript}})
	if err != nil {
		t.Fatalf("list %s: %v", resumespike.ContainerRootfsProbe, err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) == "" {
		t.Fatalf("list %s = exit %d, stdout %q; want 0 and output",
			resumespike.ContainerRootfsProbe, res.ExitCode, res.Stdout)
	}
}

// TestProbeFailsWhenTheRootfsIsEmpty keeps the non-empty check load-bearing: a
// listing that answers nothing is a wiped rootfs, however it was produced.
func TestProbeFailsWhenTheRootfsIsEmpty(t *testing.T) {
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	store := resumespike.NewFakeStore()
	guest := resumespike.NewFakeGuest()
	mode := &emptyListingMode{mode: resumespike.NewFakeMode(guest, store)}

	var s resumespike.State
	var out bytes.Buffer
	if err := s.RunProbe(context.Background(), &o, store, mode, &out); err == nil {
		t.Fatalf("runProbe reported success with an empty rootfs listing\n%s", out.String())
	}
}

// emptyListingMode answers the directory listing with nothing, which is what a
// container whose rootfs the second Provision replaced would produce.
type emptyListingMode struct{ mode }

func (m *emptyListingMode) Exec(ctx context.Context, machine resumespike.Machine, cmd resumespike.Command) (resumespike.ExecResult, error) {
	if cmd.Path == "/bin/sh" && len(cmd.Args) == 2 && cmd.Args[1] == resumespike.ContainerRootfsListScript {
		return resumespike.ExecResult{ExitCode: 0}, nil
	}
	return m.mode.Exec(ctx, machine, cmd)
}

// TestRealAssetPathsDeriveFromAssetsDir pins that -assets-dir is not a required
// but unused flag: the four asset paths derive from it when not supplied, and an
// explicit path still wins.
func TestRealAssetPathsDeriveFromAssetsDir(t *testing.T) {
	const defaultRoot = "/usr/share/aiboxd/assets"
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	jailer, firecracker, kernelPath, rootfs := o.AssetPaths()
	want := []string{
		defaultRoot + "/firecracker-1.17/release-v1.17.0-x86_64/jailer-v1.17.0-x86_64",
		defaultRoot + "/firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64",
		defaultRoot + "/kata/root/opt/kata/share/kata-containers/vmlinux.container",
		defaultRoot + "/kata/p1.erofs",
	}
	got := []string{jailer, firecracker, kernelPath, rootfs}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("default asset path %d = %q, want %q", i, got[i], want[i])
		}
	}

	o, err = resumespike.Parse([]string{
		"-assets-dir", "/srv/aiboxd/assets/",
		"-jailer", "/opt/jailer",
		"-kernel", "/opt/kernel",
	})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	jailer, firecracker, kernelPath, rootfs = o.AssetPaths()
	got = []string{jailer, firecracker, kernelPath, rootfs}
	want = []string{
		"/opt/jailer",
		"/srv/aiboxd/assets/firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64",
		"/opt/kernel",
		"/srv/aiboxd/assets/kata/p1.erofs",
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("overridden asset path %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestBackendNamesComeFromTheSharedKernelLeaf pins that the spike does not
// restate the daemon's backend spelling.
func TestBackendNamesComeFromTheSharedKernelLeaf(t *testing.T) {
	if resumespike.BackendFake != kernel.BackendFake {
		t.Errorf("BackendFake = %q, want kernel.BackendFake %q", resumespike.BackendFake, kernel.BackendFake)
	}
}

// TestInvalidLaunchValuesAreUsageErrors pins that -image/-memory/-vcpus are
// command-line faults (exit 2) on BOTH backends, not runtime failures.
func TestInvalidLaunchValuesAreUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"-image", ""},
		{"-memory", "-1"},
		{"-vcpus", "-1"},
		{"-backend=real", "-image", "", "-assets-dir", "/tmp/a", "-chroot-base", "/tmp/c", "-cache-dir", "/tmp/cache", "-dns", "1.1.1.1"},
	} {
		var out, errb bytes.Buffer
		if code := resumespike.Run(context.Background(), args, &out, &errb); code != 2 {
			t.Errorf("run(%v) = %d, want 2\nstderr: %s", args, code, errb.String())
		}
	}
}

func TestUsageErrorsExit2(t *testing.T) {
	for _, args := range [][]string{
		{"-backend=nope"},
		{"-test-id", "bad_id"},
		{"-backend=real"}, // the real path needs its asset flags
		{"stray"},
	} {
		var out, errb bytes.Buffer
		if code := resumespike.Run(context.Background(), args, &out, &errb); code != 2 {
			t.Errorf("run(%v) = %d, want 2\nstderr: %s", args, code, errb.String())
		}
	}
}

func TestFlagsDefaultToTheDaemonShape(t *testing.T) {
	o, err := resumespike.Parse([]string{"-cache-dir", "/tmp/x"})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if o.Image() != "alpine:3.20" {
		t.Errorf("image default = %q, want alpine:3.20", o.Image())
	}
	if o.Backend() != resumespike.BackendFake {
		t.Errorf("backend default = %q, want %q", o.Backend(), resumespike.BackendFake)
	}
	if o.CacheDir() != "/tmp/x" {
		t.Errorf("cacheDir = %q", o.CacheDir())
	}
	if o.TestID() != resumespike.DefaultTestID {
		t.Errorf("test id default = %q, want %q", o.TestID(), resumespike.DefaultTestID)
	}
}

// TestRandHexFailsRatherThanInventingAConstant proves the marker is never a
// constant. A degraded RNG that returned one would make every spike write the
// same bytes, so a resume could "preserve" a marker a stale disk already held and
// the proof would be vacuous. randHex therefore PROPAGATES the failure.
//
// MUTATION: restore a "spike-marker" fallback -> red on the failing source,
// because it returns a value and no error. Ignore the error in runProbe -> red on
// the probe case, which then reaches a guest.
func TestRandHexFailsRatherThanInventingAConstant(t *testing.T) {
	orig := resumespike.SpikeRandRead
	t.Cleanup(func() { resumespike.SpikeRandRead = orig })
	resumespike.SpikeRandRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }

	got, err := resumespike.RandHex(8)
	if err == nil {
		t.Fatalf("randHex returned %q and no error from a failing RNG", got)
	}
	if got != "" {
		t.Errorf("randHex returned %q with the error; a caller could use it", got)
	}
	if !strings.Contains(err.Error(), "no entropy") {
		t.Errorf("the error does not carry the RNG's own failure: %v", err)
	}

	// The probe refuses BEFORE it touches the store: the marker is minted
	// up-front for exactly this reason.
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	store := resumespike.NewFakeStore()
	mode := resumespike.NewFakeMode(resumespike.NewFakeGuest(), store)
	var s resumespike.State
	var out bytes.Buffer
	err = s.RunProbe(context.Background(), &o, store, mode, &out)
	if err == nil || !strings.Contains(err.Error(), "marker") {
		t.Fatalf("runProbe with a failing RNG returned %v, want an error naming the marker\n%s",
			err, out.String())
	}
	if got := store.Materialized(); got != 0 {
		t.Errorf("the store was used (%d Materialize calls) before the marker existed", got)
	}
}

// TestRandHexIsUnique guards the normal path: two mints differ, so the constant
// has no way back.
func TestRandHexIsUnique(t *testing.T) {
	a, err := resumespike.RandHex(8)
	if err != nil {
		t.Fatalf("randHex: %v", err)
	}
	b, err := resumespike.RandHex(8)
	if err != nil {
		t.Fatalf("randHex: %v", err)
	}
	if a == b || len(a) != 16 {
		t.Errorf("randHex(8) = %q then %q, want two distinct 16-character hex strings", a, b)
	}
}

// TestConfigIsRefusedNotIgnored: -config has no meaning here, so it is REFUSED
// with the reason instead of being accepted and silently discarded. An operator
// who copies a daemon invocation must not believe settings took effect.
//
// MUTATION: register -config as a no-op -> red on the refusal, and red on
// flagKeys, which is what the header documents.
func TestConfigIsRefusedNotIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("backend = \"real\"\n"), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	for _, args := range [][]string{
		{"-config", path},
		{"-config=" + path, "-cache-dir", "/tmp/x"},
	} {
		var out, errb bytes.Buffer
		code := resumespike.Run(context.Background(), args, &out, &errb)
		if code != 2 {
			t.Fatalf("resume-spike %v exited %d, want 2\nstdout %s\nstderr %s",
				args, code, out.String(), errb.String())
		}
		for _, want := range []string{"-config", "-cache-dir"} {
			if !strings.Contains(errb.String(), want) {
				t.Errorf("the refusal of %v does not mention %q: %q", args, want, errb.String())
			}
		}
		if out.String() != "" {
			t.Errorf("a refused command line printed to stdout: %q", out.String())
		}
	}
	if _, ok := resumespike.FlagKeys()["config"]; ok {
		t.Error("-config is still a registered flag, so it can only be accepted and ignored")
	}
}

func TestTestIDIsHonoured(t *testing.T) {
	var out, errb bytes.Buffer
	if code := resumespike.Run(context.Background(), []string{"-test-id", "resume-spike-fixed"}, &out, &errb); code != 0 {
		t.Fatalf("run exit %d\n%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "sandboxes/resume-spike-fixed/artifact.ext4") {
		t.Errorf("output does not show the overridden id's disk:\n%s", out.String())
	}
}

func TestSandboxIDBudget(t *testing.T) {
	cases := map[string]bool{
		"resume-spike":               true,
		"resume-spike-1797635161197": true,
		"resume_spike":               false,
		"resume/spike":               false,
		"":                           false,
		"resume-spike-" + strings.Repeat("x", 40): false,
		"resume-spike-" + strings.Repeat("x", 19): true,
	}
	for id, want := range cases {
		if got := resumespike.SandboxIDValid(id); got != want {
			t.Errorf("sandboxIDValid(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestCheckRejectsEachBrokenClaim(t *testing.T) {
	good := resumespike.State{
		MarkerFirst: "abc", MarkerSecond: "abc",
		BootIDFirst: "b1", BootIDSecond: "b2",
		ExecOut: "ok\n", RootfsOut: "passwd", ResolvSecond: "nameserver 1.1.1.1",
		SyncOut: "ok",
	}
	if err := good.Check(); err != nil {
		t.Fatalf("the good state failed: %v", err)
	}
	for name, mutate := range map[string]func(*resumespike.State){
		"marker changed": func(s *resumespike.State) { s.MarkerSecond = "zzz" },
		"marker missing": func(s *resumespike.State) { s.MarkerFirst = "" },
		"boot id same":   func(s *resumespike.State) { s.BootIDSecond = s.BootIDFirst },
		"boot id empty":  func(s *resumespike.State) { s.BootIDFirst = "" },
		"exec broken":    func(s *resumespike.State) { s.ExecOut = "no" },
		"rootfs wiped":   func(s *resumespike.State) { s.RootfsOut = "" },
		"resolv empty":   func(s *resumespike.State) { s.ResolvSecond = "" },
		"sync failed":    func(s *resumespike.State) { s.SyncErr = errStubBoot },
		"sync absent":    func(s *resumespike.State) { s.SyncOut = "" },
	} {
		s := good
		mutate(&s)
		if err := s.Check(); err == nil {
			t.Errorf("%s: check() returned nil, want an error", name)
		}
	}
}

// TestProbeFailsWhenTheSyncFails is the pre-stop-flush guard. A guest that will
// not flush must fail the run rather than go on to lose the marker and blame the
// resume: the evidence would otherwise accuse the disk of a defect the flush
// caused.
func TestProbeFailsWhenTheSyncFails(t *testing.T) {
	o, err := resumespike.Parse(nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	store := resumespike.NewFakeStore()
	guest := resumespike.NewFakeGuest()
	inner := resumespike.NewFakeMode(guest, store)
	mode := &failingSyncMode{mode: inner}

	var s resumespike.State
	var out bytes.Buffer
	err = s.RunProbe(context.Background(), &o, store, mode, &out)
	if err == nil {
		t.Fatalf("runProbe reported success although the flush failed\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "sync") {
		t.Errorf("error = %q, want it to name the sync", err)
	}
	// The VM was still stopped: a failed flush must not leave a VMM running.
	if !strings.Contains(strings.Join(inner.Events(), ","), "stop") {
		t.Errorf("no stop after a failed sync; events = %v", inner.Events())
	}
}

// TestSyncFailureIsReportedOnTheFailLine proves the operator can tell "the guest
// would not flush" from "the disk lost it" without reading the source.
func TestSyncFailureIsReportedOnTheFailLine(t *testing.T) {
	s := resumespike.State{SyncErr: errStubBoot}
	if got := s.SyncOutDesc(); !strings.HasPrefix(got, "failed") {
		t.Errorf("syncOutDesc() = %q, want it to start with failed", got)
	}
	if got := (&resumespike.State{}).SyncOutDesc(); got != "not-attempted" {
		t.Errorf("zero syncOutDesc() = %q, want not-attempted", got)
	}
}

// TestRequirePreservedDisk covers the host-side check between stop and resume: a
// missing or empty file must be refused with a message about the DISK, not
// inferred later from a missing marker.
func TestRequirePreservedDisk(t *testing.T) {
	if err := resumespike.RequirePreservedDisk(""); err == nil {
		t.Error("empty path: want an error")
	}
	if err := resumespike.RequirePreservedDisk(t.TempDir() + "/nope.ext4"); err == nil {
		t.Error("missing file: want an error")
	}
	empty := t.TempDir() + "/empty.ext4"
	if err := writeEmpty(empty); err != nil {
		t.Fatalf("writeEmpty: %v", err)
	}
	if err := resumespike.RequirePreservedDisk(empty); err == nil {
		t.Error("zero-size file: want an error")
	}
	ok := t.TempDir() + "/artifact.ext4"
	if err := writeEmpty(ok); err != nil {
		t.Fatalf("writeEmpty: %v", err)
	}
	if err := appendBytes(ok, "image"); err != nil {
		t.Fatalf("appendBytes: %v", err)
	}
	if err := resumespike.RequirePreservedDisk(ok); err != nil {
		t.Errorf("a non-empty disk was refused: %v", err)
	}
}

// TestTheReportPrintsTheSync proves the measurement reaches the operator even
// when nothing else is asserted about it.
func TestTheReportPrintsTheSync(t *testing.T) {
	var out bytes.Buffer
	(&resumespike.State{SyncOut: "ok"}).Report(&out)
	if !strings.Contains(out.String(), "observed sync=ok") {
		t.Errorf("report does not print the sync:\n%s", out.String())
	}
}

// failingSyncMode answers /bin/sync with a non-zero exit.
type failingSyncMode struct{ mode }

func (m *failingSyncMode) Exec(ctx context.Context, machine resumespike.Machine, cmd resumespike.Command) (resumespike.ExecResult, error) {
	if cmd.Path == "/bin/sync" {
		return resumespike.ExecResult{ExitCode: 1, Stderr: []byte("sync: I/O error")}, nil
	}
	return m.mode.Exec(ctx, machine, cmd)
}

// forgettingMode loses the marker file, which is a resume that did NOT keep the
// disk. It wraps the fake mode and erases the guest's marker before each start,
// so the second boot finds nothing: the same mechanism this spike exists to rule
// out.
type forgettingMode struct {
	mode
	guest *resumespike.FakeGuest
}

func (m *forgettingMode) Start(ctx context.Context, id string, att resumespike.Attachment, art resumespike.Artifact, dns []string, policy resumespike.UserGroupPolicy) (resumespike.Machine, resumespike.Attachment, error) {
	m.guest.ForgetMarker()
	return m.mode.Start(ctx, id, att, art, dns, policy)
}

// staleBootMode reports the SAME boot id for every machine, i.e. a second VM
// that is not actually fresh.
type staleBootMode struct {
	mode
	guest *resumespike.FakeGuest
}

func (m *staleBootMode) Exec(ctx context.Context, machine resumespike.Machine, cmd resumespike.Command) (resumespike.ExecResult, error) {
	if cmd.Path == "/bin/cat" && len(cmd.Args) == 1 && cmd.Args[0] == "/proc/sys/kernel/random/boot_id" {
		return resumespike.ExecResult{ExitCode: 0, Stdout: []byte("boot-fixed\n")}, nil
	}
	return m.mode.Exec(ctx, machine, cmd)
}

// failingStartMode fails the first boot, so the failure path's cleanup is what is
// under test.
type failingStartMode struct {
	mode
	guest *resumespike.FakeGuest
}

func (m *failingStartMode) Start(context.Context, string, resumespike.Attachment, resumespike.Artifact, []string, resumespike.UserGroupPolicy) (resumespike.Machine, resumespike.Attachment, error) {
	return nil, resumespike.Attachment{}, errStubBoot
}

var errStubBoot = errors.New("stub: boot refused")

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

// writeEmpty creates a zero-length file, so the empty-disk branch of
// requirePreservedDisk is exercised with a real file rather than a fiction.
func writeEmpty(path string) error { return os.WriteFile(path, nil, 0o644) }

// appendBytes grows a file, which is how a "preserved disk with content" is
// built in a test without an ext4 image.
func appendBytes(path, data string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
