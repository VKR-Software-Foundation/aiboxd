package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// This file is the fake backend: the FLOW's doubles. It has no KVM, no netns and
// no root, which is what lets `go run ./cmd/resume-spike` prove the loop, its
// ordering and its assertions on any host.
//
// WHAT IT DOES PROVE: that runProbe mints a writable, discards it exactly once
// and only after both boot cycles, stops and re-attaches, provisions twice on two
// different machines, and fails on any of the assertions.
//
// WHAT IT DOES NOT PROVE: anything about kata-agent. The guest here is a map.
// The CreateContainer-on-an-existing-rootfs question can only be answered on a
// real guest, which is why the operator run exists.

// fakeStore is ports.ArtifactStore on a real temporary directory, so the writable
// is an actual file that can be observed to survive the stop.
//
// A real directory rather than a ledger: the claim "the disk was kept" is only
// meaningful if there was a file, and a test that asserts on a recorded string
// would pass for a store that never created one.
type fakeStore struct {
	dir string

	mu       sync.Mutex
	discards []string
	events   []string
	// materials counts Materialize calls, so a test can prove the probe refused
	// before it touched the store.
	materials int
}

func newFakeStore() *fakeStore {
	dir, err := os.MkdirTemp("", "resume-spike-")
	if err != nil {
		// A fake backend that cannot write a temp dir cannot demonstrate the
		// one thing it demonstrates, so this is fatal rather than tolerated.
		panic("resume-spike: temp dir: " + err.Error())
	}
	return &fakeStore{dir: dir}
}

func (s *fakeStore) Materialize(_ context.Context, ref domain.ImageRef) (ports.Artifact, error) {
	s.mu.Lock()
	s.materials++
	s.mu.Unlock()
	// The image's "ext4" is a file so Writable's copy has something to copy.
	img := s.dir + "/image.ext4"
	if err := os.WriteFile(img, []byte("image"), 0o644); err != nil {
		return ports.Artifact{}, err
	}
	return ports.Artifact{Ref: ref, ImagePath: img, KernelPath: "fake-kernel", RootFSPath: "fake-rootfs"}, nil
}

func (s *fakeStore) Writable(_ context.Context, art ports.Artifact, id string) (ports.Artifact, error) {
	dir := s.dir + "/sandboxes/" + id
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ports.Artifact{}, err
	}
	art.WritablePath = dir + "/artifact.ext4"
	if err := os.WriteFile(art.WritablePath, []byte("image"), 0o644); err != nil {
		return ports.Artifact{}, err
	}
	return art, nil
}

func (s *fakeStore) Discard(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discards = append(s.discards, id)
	s.events = append(s.events, "discard")
	return os.RemoveAll(s.dir + "/sandboxes/" + id)
}

func (s *fakeStore) Release(context.Context, domain.ImageRef) error { return nil }

// Preserve renames artifact.ext4 to snapshot.ext4 in the sandbox directory, the
// same rename the real store performs. The spike never calls it (it stops
// WITHOUT preserving, deliberately, so the writable can be read back), but the
// method is here because the port requires it and because a double that panics on
// a legitimate call would be a trap for the next reader.
func (s *fakeStore) Preserve(_ context.Context, id string) (int64, error) {
	dir := s.dir + "/sandboxes/" + id
	from, to := dir+"/artifact.ext4", dir+"/snapshot.ext4"
	fi, err := os.Stat(from)
	if err != nil {
		return 0, fmt.Errorf("no writable at %s: %w", from, err)
	}
	_ = os.Remove(to)
	if err := os.Rename(from, to); err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// Reopen copies snapshot.ext4 back to artifact.ext4 and returns the writable
// path. The real store REFLINKS; the fake copies, because the fake's "ext4" is a
// few bytes and the spike asserts on path and content, not on clone sharing.
//
// Like the real one it does NOT consume the snapshot.
func (s *fakeStore) Reopen(_ context.Context, art ports.Artifact, id string) (ports.Artifact, error) {
	dir := s.dir + "/sandboxes/" + id
	data, err := os.ReadFile(dir + "/snapshot.ext4")
	if err != nil {
		return ports.Artifact{}, fmt.Errorf("no preserved disk at %s: %w", dir+"/snapshot.ext4", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ports.Artifact{}, err
	}
	art.WritablePath = dir + "/artifact.ext4"
	if err := os.WriteFile(art.WritablePath, data, 0o644); err != nil {
		return ports.Artifact{}, err
	}
	return art, nil
}

// DiscardWritable removes ONLY artifact.ext4. It must not be Discard under
// another name: Discard removes the whole sandbox directory, which on a preserved
// sandbox holds the snapshot the next resume depends on. A missing writable is
// success.
func (s *fakeStore) DiscardWritable(_ context.Context, id string) error {
	err := os.Remove(s.dir + "/sandboxes/" + id + "/artifact.ext4")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// SweepTransient removes entries under sandboxes/ whose names are in neither
// live set, and returns how many it removed.
//
// It mirrors the real store's keep-set exactly: a preserved snapshot lives at
// sandboxes/<id>/snapshot.ext4, so a sandbox that is no longer LIVE but still has
// a SNAPSHOT must be kept. The union is the point — dropping liveSnapshots from
// the keep set would delete every preserved sandbox on a restart.
func (s *fakeStore) SweepTransient(_ context.Context, liveSandboxes, liveSnapshots []string) (int, error) {
	keep := map[string]bool{}
	for _, id := range liveSandboxes {
		keep[id] = true
	}
	for _, id := range liveSnapshots {
		keep[id] = true
	}
	entries, err := os.ReadDir(s.dir + "/sandboxes")
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		if err := os.RemoveAll(s.dir + "/sandboxes/" + e.Name()); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// discarded returns a copy of the ids Discard was called for.
func (s *fakeStore) discarded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.discards...)
}

// materialized returns how many times Materialize was called.
func (s *fakeStore) materialized() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.materials
}

var _ ports.ArtifactStore = (*fakeStore)(nil)

// fakeGuest is the guest's state ACROSS VM boot cycles: a "filesystem" that
// outlives the VM (the preserved writable) and a per-boot id (a fresh VM).
//
// The process map is deliberately NOT modelled as surviving, because it does
// not: a fresh VM starts with an empty one, so every Provision here succeeds.
// That asymmetry — files persist, processes do not — is the premise under test.
type fakeGuest struct {
	mu         sync.Mutex
	files      map[string]string
	refs       []domain.MachineRef
	resumeRefs []domain.MachineRef
	execs      []ports.Command
	boots      int
	refToBoot  map[domain.MachineRef]int
	// syncErr, when set, makes Sync report a failed flush.
	syncErr error

	// ledger is the mode's event list, shared rather than duplicated so the
	// ORDER of a guest command against a host action (sync before stop) is one
	// sequence a test can read. A second per-guest list would be a separate
	// timeline that cannot be interleaved, and asserting order across two
	// timelines cannot observe the ordering it claims to check.
	ledger *[]string
}

// note appends to the shared ledger. Callers must NOT hold g.mu: note takes it.
func (g *fakeGuest) note(event string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ledger != nil {
		*g.ledger = append(*g.ledger, event)
	}
}

func newFakeGuest() *fakeGuest {
	return &fakeGuest{files: map[string]string{}, refToBoot: map[domain.MachineRef]int{}}
}

// boot registers a new VM boot cycle and returns the id the guest will report
// for it. It is called by the fake bootMode on every start.
func (g *fakeGuest) boot(ref domain.MachineRef) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.boots++
	g.refToBoot[ref] = g.boots
}

// bootIDFor returns the boot id a given VM reports. Callers must NOT hold g.mu.
func (g *fakeGuest) bootIDFor(ref domain.MachineRef) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return fmt.Sprintf("boot-%d", g.refToBoot[ref])
}

func (g *fakeGuest) WaitReady(context.Context, ports.Machine) error { return nil }

func (g *fakeGuest) Provision(_ context.Context, m ports.Machine, spec ports.GuestSpec) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refs = append(g.refs, m.Ref())
	return nil
}

// Resume is the same guest-side work as Provision, which is what the port
// documents: a filesystem-only resume boots a fresh VM whose agent has an empty
// container map, so there is nothing in the guest to "resume". It records into a
// separate slice so a test can tell which verb the resume path actually chose —
// the spike itself calls Provision for both boot cycles (it is proving that
// re-running the create sequence works), so this stays empty unless a caller
// switches to it.
func (g *fakeGuest) Resume(_ context.Context, m ports.Machine, spec ports.GuestSpec) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resumeRefs = append(g.resumeRefs, m.Ref())
	return nil
}

// Sync flushes the guest's filesystem, and is the Exec-free verb the production
// stop uses.
//
// It answers as the real adapter does, which is the part worth modelling: a
// guest whose flush fails returns an ERROR, not a false "clean". The fake's
// failure is switchable so the error path stays testable, and the success path
// records `guest-sync` on the shared ledger so a test can still see WHERE in the
// sequence it happened.
func (g *fakeGuest) Sync(_ context.Context, _ ports.Machine) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.syncErr != nil {
		return g.syncErr
	}
	if g.ledger != nil {
		*g.ledger = append(*g.ledger, "guest-sync")
	}
	return nil
}

func (g *fakeGuest) Exec(_ context.Context, m ports.Machine, cmd ports.Command) (ports.ExecResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.execs = append(g.execs, cmd)

	switch cmd.Path {
	case "/bin/sync":
		// sync(1) takes no arguments and flushes everything; the fake has no
		// page cache, so it answers 0 and is recorded in the ledger. Its JOB in
		// the fake is to be an event between the marker write and the stop, so
		// the ordering test can see it.
		if len(cmd.Args) != 0 {
			return ports.ExecResult{ExitCode: 2, Stderr: []byte("sync: usage")}, nil
		}
		if g.ledger != nil {
			*g.ledger = append(*g.ledger, "sync")
		}
		return ports.ExecResult{ExitCode: 0}, nil

	case "/bin/cat":
		if len(cmd.Args) != 1 {
			return ports.ExecResult{ExitCode: 1, Stderr: []byte("cat: usage")}, nil
		}
		switch cmd.Args[0] {
		case "/proc/sys/kernel/random/boot_id":
			return ports.ExecResult{ExitCode: 0, Stdout: []byte(fmt.Sprintf("boot-%d\n", g.refToBoot[m.Ref()]))}, nil
		case "/etc/resolv.conf":
			return ports.ExecResult{ExitCode: 0, Stdout: []byte(testResolvConf)}, nil
		case containerRootfsProbe:
			// The fake answers as a REAL cat does on a directory, because that is
			// how this probe first failed on a live guest. Returning a file's
			// contents here is what let `cat /etc` look healthy in the fake while
			// the real run errored, so the fake now reproduces the failure.
			return ports.ExecResult{ExitCode: 1, Stderr: []byte("cat: read error: Is a directory")}, nil
		}
		if v, ok := g.files[cmd.Args[0]]; ok {
			return ports.ExecResult{ExitCode: 0, Stdout: []byte(v)}, nil
		}
		return ports.ExecResult{ExitCode: 1, Stderr: []byte("cat: no such file")}, nil

	case "/bin/sh":
		if len(cmd.Args) != 2 || cmd.Args[0] != "-c" {
			return ports.ExecResult{ExitCode: 2}, nil
		}
		return g.shell(cmd.Args[1])
	}
	return ports.ExecResult{ExitCode: 127, Stderr: []byte("not found")}, nil
}

// shell is the tiny guest shell the probe's scripts need: the marker write, the
// marker read, and the container-rootfs listing. Anything else is a 127, so a
// probe that changes its script fails here rather than passing vacuously.
func (g *fakeGuest) shell(src string) (ports.ExecResult, error) {
	write, isWrite := strings.CutPrefix(src, "printf %s ")
	if isWrite {
		rest := write
		if len(rest) < 2 || rest[0] != '\'' {
			return ports.ExecResult{ExitCode: 2, Stderr: []byte("bad quoting")}, nil
		}
		end := strings.IndexByte(rest[1:], '\'')
		if end < 0 {
			return ports.ExecResult{ExitCode: 2, Stderr: []byte("bad quoting")}, nil
		}
		value := rest[1 : 1+end]
		if rest[1+end+1:] != " > "+spikeMarkerPath {
			return ports.ExecResult{ExitCode: 127, Stderr: []byte("unrecognised write: " + src)}, nil
		}
		g.files[spikeMarkerPath] = value
		if g.ledger != nil {
			*g.ledger = append(*g.ledger, "marker-write")
		}
		return ports.ExecResult{ExitCode: 0}, nil
	}
	switch src {
	case "cat " + spikeMarkerPath:
		v, ok := g.files[spikeMarkerPath]
		if !ok {
			return ports.ExecResult{ExitCode: 1, Stderr: []byte("cat: no such file")}, nil
		}
		return ports.ExecResult{ExitCode: 0, Stdout: []byte(v)}, nil
	case containerRootfsListScript:
		// A real `ls -1 /etc` on a directory that exists always answers, at
		// minimum, "." and "..".
		return ports.ExecResult{ExitCode: 0, Stdout: []byte(".\n..\nhostname\nhosts\npasswd\n")}, nil
	case "echo ok":
		return ports.ExecResult{ExitCode: 0, Stdout: []byte("ok\n")}, nil
	}
	return ports.ExecResult{ExitCode: 127, Stderr: []byte("unrecognised script: " + src)}, nil
}

// provisionRefs returns the machine refs Provision ran on, in order.
func (g *fakeGuest) provisionRefs() []domain.MachineRef {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]domain.MachineRef(nil), g.refs...)
}

var _ ports.Agent = (*fakeGuest)(nil)

// fakeMode is bootMode over the fake guest and an in-memory VMM counter. It
// records the event order so a test can assert the stop happened BEFORE the
// second boot and the discard happened LAST.
type fakeMode struct {
	guest    *fakeGuest
	store    *fakeStore
	nextID   domain.MachineRef
	refs     map[domain.MachineRef]*fakeMachine
	writable string

	events []string
}

// fakeMachine is one booted VM. The second boot gets a NEW one with a new ref,
// which is what makes the boot id change.
type fakeMachine struct {
	ref  domain.MachineRef
	att  domain.Attachment
	spec ports.BootSpec
}

func (m *fakeMachine) Ref() domain.MachineRef { return m.ref }

func (m *fakeMachine) ConsoleLogs() []string { return m.spec.ConsoleLogPaths }

func (m *fakeMachine) VsockPath() string { return "" }

func (m *fakeMachine) GuestNetwork() domain.Attachment { return m.spec.Network }

func newFakeMode(guest *fakeGuest, store *fakeStore) *fakeMode {
	m := &fakeMode{guest: guest, store: store, nextID: 9100, refs: map[domain.MachineRef]*fakeMachine{}}
	// One ledger for the whole run: the guest appends to it too, so a test can
	// read attach/boot/marker-write/sync/stop as a single ordered sequence.
	guest.ledger = &m.events
	return m
}

// setWritable records the disk both boot cycles must boot from. A path that
// changed between them would make the "kept the disk" claim vacuous.
func (f *fakeMode) setWritable(path string) { f.writable = path }

func (f *fakeMode) attach(_ context.Context, id string) (domain.Attachment, error) {
	f.events = append(f.events, "attach")
	return domain.Attachment{
		NetworkID: "netns-" + id,
		TAP:       "tap-" + id,
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "02:fc:00:00:00:01",
	}, nil
}

func (f *fakeMode) detach(context.Context, domain.Attachment) error {
	f.events = append(f.events, "detach")
	return nil
}

// start is the create order: Boot → Carrier → Egress → WaitReady → Provision,
// the same sequence app/create.go's provision runs.
func (f *fakeMode) start(ctx context.Context, id string, att domain.Attachment, dns []string,
	policy domain.UserGroupPolicy) (ports.Machine, domain.Attachment, error) {
	if f.writable == "" {
		return nil, att, errors.New("fakeMode: setWritable was not called")
	}
	m := &fakeMachine{ref: f.nextID, att: att, spec: ports.BootSpec{
		SandboxID: id, KernelPath: "fake-kernel", RootFSPath: "fake-rootfs",
		WritablePath:    f.writable,
		Network:         att,
		ConsoleLogPaths: []string{"fc-stderr.log", "serial.log"},
	}}
	f.nextID++
	f.refs[m.ref] = m
	f.events = append(f.events, "boot")
	f.guest.boot(m.ref)

	// Carrier and Egress are the network's, and the fake has none to wire; their
	// absence here is stated rather than hidden.
	if err := f.guest.WaitReady(ctx, m); err != nil {
		return nil, att, fmt.Errorf("wait ready: %w", err)
	}
	if err := f.guest.Provision(ctx, m, ports.GuestSpec{
		SandboxID: id, Hostname: id, Network: att, GIDPolicy: policy, DNS: dns,
	}); err != nil {
		return nil, att, fmt.Errorf("provision: %w", err)
	}
	return m, att, nil
}

// stop records the teardown. A nil machine (a start that failed before Boot) is
// still a detach, so the namespace does not leak.
func (f *fakeMode) stop(_ context.Context, m ports.Machine, _ domain.Attachment) error {
	if m == nil {
		f.events = append(f.events, "detach")
		return nil
	}
	f.events = append(f.events, "stop")
	return nil
}

func (f *fakeMode) exec(ctx context.Context, m ports.Machine, cmd ports.Command) (ports.ExecResult, error) {
	return f.guest.Exec(ctx, m, cmd)
}

var _ bootMode = (*fakeMode)(nil)
