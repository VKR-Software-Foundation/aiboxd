package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// Package main is the resume spike: a standalone gate that proves a stopped
// sandbox's preserved writable disk survives a fresh-VM resume.
//
// THE QUESTION. @vercel/sandbox 5.4.0 stop preserves the sandbox's writable
// rootfs and resume boots a FRESH Firecracker VM from a reflink of it. The guest
// kata-agent in a fresh VM has an empty process map — no sandbox, no containers,
// no vsock sessions — so a resume must re-run the Provision RPC sequence.
// Provision is non-idempotent only WITHIN one guest lifetime (ports.Agent), so
// the open question is whether that sequence, run against a guest that still has
// the previous lifetime's FILES, keeps those files and does not wipe the
// container rootfs.
//
// WHAT IT DOES. It replays the boot order app/create.go's provision performs
// twice against ONE writable disk:
//
//  1. materialise the image, mint the per-sandbox writable (Artifacts.Writable)
//  2. attach, boot, wait carrier, wire egress, WaitReady, Provision
//  3. write a marker in the container, read the boot id, read resolv.conf
//  4. FLUSH the guest filesystem (bounded `sync`), then Runtime.Stop +
//     Network.Detach, KEEPING the writable (no Artifacts.Discard). The flush is
//     mandatory: Stop SIGKILLs the VMM, so unflushed writes die in page cache
//     (the first real run lost its marker exactly this way)
//  5. attach, boot a SECOND fresh VM on the same disk, WaitReady, Provision
//     again, then assert the marker is byte-identical, the boot id changed, exec
//     works, the container rootfs is intact and the resolver is present
//  6. always stop, detach and discard, on every path
//
// THE FLAGS are exactly those below and nothing else; -config is NOT one of them.
// Every value this command takes is a flag, because the daemon's TOML loader
// lives in package main of cmd/aiboxd and is not importable. A daemon's -config
// is therefore refused with that reason rather than accepted and ignored, so an
// operator cannot believe a file's settings took effect here.
//
// -backend=real needs root, KVM and the VM assets. -backend=fake (the default)
// proves the flow, its ordering and its assertions on any host. The fake backend
// does NOT prove kata-agent's behaviour on an existing rootfs: that is the
// uncertainty only a real run retires. The operator invocation is `make
// resume-spike` to build, then running the binary with -backend=real and the
// asset paths; the Makefile target does not run it, because it needs root and
// KVM.

const (
	backendFake = "fake"
	backendReal = "real"

	// defaultTestID is the id the spike runs as. It is fixed rather than minted
	// so a leftover disk is findable at <cache-dir>/sandboxes/<id>/artifact.ext4.
	// The operator should override it on a host shared with the daemon.
	defaultTestID = "resume-spike"

	// spikeMarkerPath is the marker, INSIDE the container. The container is
	// chrooted to its own rootfs, so this path cannot reach the host or the
	// guest, and its survival is exactly the claim.
	spikeMarkerPath = "/resume-spike-marker"

	// containerRootfsProbe is a DIRECTORY in the image's own rootfs. Listing it —
	// never reading it — proves the container mount survived the second
	// Provision: /etc is populated by every image and is the container's, not the
	// guest's. The first real run of this probe used `/bin/cat /etc`, which fails
	// with "Is a directory" on a healthy rootfs, so the check itself was the
	// defect and blamed the resume. `ls -1` on a directory always prints at least
	// "." and ".." in busybox, so non-empty output is a real signal.
	containerRootfsProbe = "/etc"

	// containerRootfsListScript lists the probe directory. It is `sh -c` with
	// `ls` rather than an `/bin/ls` path because busybox's applet resolves through
	// $PATH, and an image that symlinks ls into /usr/bin would break a hardcoded
	// path. -1 keeps one entry per line so the output is trivially non-empty and
	// the report line stays readable.
	containerRootfsListScript = "ls -1 " + containerRootfsProbe

	// passLine is the single success line: the checks in one stable shape so a
	// script can match it exactly. It is unchanged by the pre-stop flush: sync
	// is a PRECONDITION of "marker-persisted" (a lost marker after a failed
	// flush would be a false accusation), not a fourth claim. The flush is
	// still printed on its own `observed sync=` line, and a failed flush fails
	// the run.
	passLine = "PASS marker-persisted boot-id-changed exec-ok"

	// maxSandboxIDLen keeps the derived netns/TAP names inside IFNAMSIZ
	// (network.fitName). A longer id is refused rather than silently truncated
	// into a different namespace name.
	maxSandboxIDLen = 32

	// testResolvConf is what the fake guest answers for /etc/resolv.conf.
	testResolvConf = "nameserver 192.0.2.53\n"
)

// spikeOptions is every flag this command reads. Names and defaults mirror
// `aiboxd run`'s: the spike must exercise the SAME adapters under the SAME paths
// the daemon uses, because a spike with invented flags proves a configuration
// nobody deploys.
type spikeOptions struct {
	backend string

	assetsDir   string
	jailer      string
	firecracker string
	kernel      string
	rootfs      string

	chrootBase string
	cacheDir   string
	netNSDir   string

	dns       []string
	gidPolicy string

	image  string
	memory int
	vcpus  int

	testID string

	// vmmUID/vmmGID are the jailer's uid/gid and the TAP owner's — ONE pair, as
	// the daemon binds it with -vmm-uid/-vmm-gid.
	vmmUID uint
	vmmGID uint
}

// parseFlags reads the spike's argv into spikeOptions.
//
// THE FLAG SET IS CLOSED. There is no -config here and the loader refuses it by
// name (configRefusal): the daemon's TOML subset lives in package main of
// cmd/aiboxd and is not importable, so accepting a settings file would mean
// accepting it and ignoring it. Every value it would carry is a flag below, and
// a refusal that names -cache-dir points at the one an operator usually wants.
func parseFlags(args []string) (spikeOptions, error) {
	o := spikeOptions{}
	fs, wasConfig := newSpikeFlagSet(&o)
	if err := fs.Parse(args); err != nil {
		// A settings file is not part of the closed set: the parse error names
		// only the flag, which teaches nothing. Answer with the reason and the
		// flags that replace it.
		if wasConfig(args, err) {
			return spikeOptions{}, fmt.Errorf("%w: %s", errUsage, configRefusal())
		}
		return spikeOptions{}, fmt.Errorf("%w: %v", errUsage, err)
	}
	if fs.NArg() > 0 {
		return spikeOptions{}, fmt.Errorf("%w: unexpected argument %q", errUsage, fs.Arg(0))
	}
	return o, nil
}

// newSpikeFlagSet registers every flag the command reads on a fresh set. It is
// the ONE registration: parseFlags parses through it and flagKeys lists through
// it, so what the refusal names and what the parser accepts cannot drift.
//
// The second result reports whether the parse failed because -config was written
// — the flag the closed set deliberately does not have.
func newSpikeFlagSet(o *spikeOptions) (*flag.FlagSet, func([]string, error) bool) {
	fs := flag.NewFlagSet("resume-spike", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.backend, "backend", backendFake, "adapter set: fake (no KVM) or real (root)")
	fs.StringVar(&o.assetsDir, "assets-dir", "", "root the default asset paths hang off")
	fs.StringVar(&o.jailer, "jailer", "", "jailer binary")
	fs.StringVar(&o.firecracker, "firecracker", "", "firecracker binary")
	fs.StringVar(&o.kernel, "kernel", "", "guest kernel")
	fs.StringVar(&o.rootfs, "rootfs", "", "kata guest rootfs image")
	fs.StringVar(&o.chrootBase, "chroot-base", "", "jailer chroot base; absolute")
	fs.StringVar(&o.cacheDir, "cache-dir", "", "OCI cache on a reflink filesystem")
	fs.StringVar(&o.netNSDir, "netns-dir", "/var/run/netns", "ip netns handle directory")
	fs.Func("dns", "guest nameserver; comma-separated or repeated", func(v string) error {
		o.dns = append(o.dns, strings.Split(v, ",")...)
		return nil
	})
	fs.StringVar(&o.gidPolicy, "gid-policy", domain.DefaultUserGroupPolicy.String(),
		"gid for an image whose User is a bare uid")
	fs.StringVar(&o.image, "image", "alpine:3.20", "image reference to launch")
	fs.IntVar(&o.memory, "memory", 0, "guest memory in MiB; 0 uses the default")
	fs.IntVar(&o.vcpus, "vcpus", 0, "guest vCPU count; 0 uses the default")
	fs.StringVar(&o.testID, "test-id", defaultTestID, "sandbox id the spike uses")
	fs.UintVar(&o.vmmUID, "vmm-uid", 1000, "uid the jailed VMM and the TAP owner run as")
	fs.UintVar(&o.vmmGID, "vmm-gid", 1000, "gid the jailed VMM runs as")
	return fs, func(args []string, err error) bool {
		if err == nil || !strings.Contains(err.Error(), "-config") {
			return false
		}
		for _, a := range args {
			if a == "--" {
				break
			}
			name := strings.TrimLeft(a, "-")
			if name == "config" || strings.HasPrefix(name, "config=") {
				return true
			}
		}
		return false
	}
}

// configRefusal is the one sentence a -config command line gets. It names the
// flag set this command DOES have, derived from the registration rather than
// repeated, so a flag added to the set reaches both the parser and this sentence
// and an operator is never told about a flag that does not exist.
func configRefusal() string {
	return "-config is not a flag of this command: it reads no TOML file. Every " +
		"setting is an explicit flag — pass " + strings.Join(flagKeysInOrder(), ", ") +
		" directly (the value a daemon config holds is usually -cache-dir)"
}

// flagKeys is the registered flag set, for tests: it is the list the refusal
// above names, so a test can prove the two agree and that -config is absent.
func flagKeys() map[string]struct{} {
	fs, _ := newSpikeFlagSet(&spikeOptions{})
	out := map[string]struct{}{}
	fs.VisitAll(func(f *flag.Flag) { out[f.Name] = struct{}{} })
	return out
}

// flagKeysInOrder is flagKeys as the argv spelling, in registration order, for
// the refusal's sentence.
func flagKeysInOrder() []string {
	fs, _ := newSpikeFlagSet(&spikeOptions{})
	var out []string
	fs.VisitAll(func(f *flag.Flag) { out = append(out, "-"+f.Name) })
	return out
}

// errUsage marks a command-line fault, which exits 2 (cmd/aiboxd's rule).
var errUsage = errors.New("usage")

// run is the process body. It returns the exit code so a test can call it
// in-process and read what an operator would see.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := parseFlags(args)
	if err != nil {
		fmt.Fprintf(stderr, "resume-spike: %v\n", err)
		return 2
	}
	if err := o.validate(); err != nil {
		fmt.Fprintf(stderr, "resume-spike: %v\n", err)
		return 2
	}

	var s spikeState
	switch o.backend {
	case backendFake:
		store, guest := newFakeStore(), newFakeGuest()
		err = s.runProbe(ctx, &o, store, newFakeMode(guest, store), stdout)
	case backendReal:
		err = runReal(ctx, &o, &s, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "FAIL: %v\n", err)
		if s.writablePath != "" {
			fmt.Fprintf(stdout, "observed writable=%s\n", s.writablePath)
		}
		return 1
	}
	s.report(stdout)
	return 0
}

// validate refuses a command line the probe cannot honour, before anything is
// created on the host.
func (o *spikeOptions) validate() error {
	switch o.backend {
	case backendFake, backendReal:
	default:
		return fmt.Errorf("%w: -backend=%q is not %q or %q", errUsage, o.backend, backendFake, backendReal)
	}
	if !sandboxIDValid(o.testID) {
		return fmt.Errorf("%w: -test-id=%q must be 1-%d characters of [A-Za-z0-9.-] "+
			"(no underscore: the jailer refuses one)", errUsage, o.testID, maxSandboxIDLen)
	}
	if _, err := domain.NewMemoryMiB(orDefault(o.memory, domain.MinMemoryMiB)); err != nil {
		return fmt.Errorf("%w: -memory: %v", errUsage, err)
	}
	if _, err := domain.NewVCPUs(orDefault(o.vcpus, 1)); err != nil {
		return fmt.Errorf("%w: -vcpus: %v", errUsage, err)
	}
	if o.backend == backendReal {
		// The real path cannot invent an asset tree, so a missing path is a
		// mis-stated command line rather than a runtime failure.
		for _, a := range []struct{ name, value string }{
			{"-assets-dir", o.assetsDir},
			{"-jailer", o.jailer},
			{"-firecracker", o.firecracker},
			{"-kernel", o.kernel},
			{"-rootfs", o.rootfs},
			{"-chroot-base", o.chrootBase},
			{"-cache-dir", o.cacheDir},
		} {
			if strings.TrimSpace(a.value) == "" {
				return fmt.Errorf("%w: -backend=real needs %s", errUsage, a.name)
			}
		}
	}
	return nil
}

func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// sandboxIDValid mirrors domain.validateID's alphabet (through the domain, which
// is its only authority) and adds the spike's name-length budget.
func sandboxIDValid(id string) bool {
	if id == "" || len(id) > maxSandboxIDLen || strings.TrimSpace(id) != id {
		return false
	}
	return domain.ValidateSandboxID(id) == nil
}

// spikeState carries what the probe observed across the two VM boot cycles, so
// the measurement is reportable even when an assertion fails.
type spikeState struct {
	writablePath string
	markerFirst  string
	markerSecond string
	bootIDFirst  string
	bootIDSecond string
	execOut      string
	rootfsOut    string
	resolvFirst  string
	resolvSecond string
	// syncOut is "ok" or "failed", the guest's answer to the pre-stop flush;
	// syncErr carries the diagnostic so a failure is reported as a failure and
	// not as a missing-word.
	syncOut string
	syncErr error
}

// report prints what was measured, then the stable PASS line.
func (s *spikeState) report(w io.Writer) {
	fmt.Fprintf(w, "observed marker-before=%q marker-after=%q\n", s.markerFirst, s.markerSecond)
	fmt.Fprintf(w, "observed boot-id-before=%q boot-id-after=%q\n", s.bootIDFirst, s.bootIDSecond)
	fmt.Fprintf(w, "observed sync=%s\n", s.syncOutDesc())
	fmt.Fprintf(w, "observed exec=%q container-rootfs=%q\n",
		strings.TrimSpace(s.execOut), firstLine(s.rootfsOut))
	fmt.Fprintf(w, "observed resolv-conf-before=%q resolv-conf-after=%q\n",
		firstLine(s.resolvFirst), firstLine(s.resolvSecond))
	fmt.Fprintln(w, passLine)
}

// syncOutDesc renders the guest flush for the report. The error is carried on a
// FAIL line so an operator who sees an empty marker can tell "the guest would
// not flush" from "the disk lost it anyway".
func (s *spikeState) syncOutDesc() string {
	switch {
	case s.syncErr != nil:
		return "failed (" + s.syncErr.Error() + ")"
	case s.syncOut == "":
		return "not-attempted"
	default:
		return s.syncOut
	}
}

// check turns the measurements into the PASS/FAIL decision. It is one function
// so the claims are readable together and a test can drive each failure without
// a VM.
func (s *spikeState) check() error {
	switch {
	case strings.TrimSpace(s.markerFirst) != "" && s.markerSecond != s.markerFirst:
		return fmt.Errorf("marker did not survive resume: %q then %q", s.markerFirst, s.markerSecond)
	case strings.TrimSpace(s.markerFirst) == "":
		return errors.New("the marker was not written in lifetime 1")
	case s.syncErr != nil:
		// The data was never flushed, so a lost marker from here on proves
		// nothing about the disk. Say that instead of blaming the resume.
		return fmt.Errorf("the guest filesystem was not flushed before stop: %w", s.syncErr)
	case s.syncOut != "ok":
		return fmt.Errorf("the guest filesystem flush did not report ok (%s)", s.syncOutDesc())
	case s.bootIDFirst == "":
		return errors.New("boot id was empty in lifetime 1")
	case s.bootIDFirst == s.bootIDSecond:
		return fmt.Errorf("boot id did not change (%q): the second VM is not fresh", s.bootIDFirst)
	case strings.TrimSpace(s.execOut) != "ok":
		return fmt.Errorf("exec in lifetime 2 answered %q, want ok", s.execOut)
	case strings.TrimSpace(s.rootfsOut) == "":
		return errors.New("the container rootfs is empty in lifetime 2")
	case strings.TrimSpace(s.resolvSecond) == "":
		return errors.New("the container's resolv.conf is empty in lifetime 2")
	}
	return nil
}

// bootMode is the one seam between the fake and real backends.
//
// Everything ELSE — the writable mint, the stop that keeps the disk, the
// assertions — is the shared runProbe body, so the fake path proves the same loop
// the root run will execute.
type bootMode interface {
	// setWritable tells the mode which per-sandbox disk to boot with. It is
	// called once, before the first start, so both boot cycles use the SAME file.
	setWritable(path string)
	// attach joins the network for id and start boots + provisions a VM on it.
	attach(ctx context.Context, id string) (domain.Attachment, error)
	start(ctx context.Context, id string, att domain.Attachment, dns []string, policy domain.UserGroupPolicy) (ports.Machine, domain.Attachment, error)
	// stop terminates the VM and tears the network down; it does NOT discard the
	// writable.
	stop(ctx context.Context, m ports.Machine, att domain.Attachment) error
	// exec runs one command in the sandbox's container.
	exec(ctx context.Context, m ports.Machine, cmd ports.Command) (ports.ExecResult, error)
}

// runProbe is the flow both backends share.
func (s *spikeState) runProbe(ctx context.Context, o *spikeOptions, store ports.ArtifactStore, mode bootMode, w io.Writer) (err error) {
	image, err := domain.ParseImageRef(o.image)
	if err != nil {
		return fmt.Errorf("parse -image: %w", err)
	}
	mem, err := domain.NewMemoryMiB(orDefault(o.memory, domain.MinMemoryMiB))
	if err != nil {
		return fmt.Errorf("-memory: %w", err)
	}
	vcpus, err := domain.NewVCPUs(orDefault(o.vcpus, 1))
	if err != nil {
		return fmt.Errorf("-vcpus: %w", err)
	}
	if _, err := domain.NewSandbox(o.testID, image, mem, vcpus); err != nil {
		return fmt.Errorf("sandbox %q: %w", o.testID, err)
	}
	policy, err := domain.ParseUserGroupPolicy(o.gidPolicy)
	if err != nil {
		return fmt.Errorf("-gid-policy: %w", err)
	}
	dns := o.dns
	if len(dns) == 0 {
		dns = []string{"192.0.2.53"}
	}

	// THE MARKER IS MINTED BEFORE THE HOST IS TOUCHED. A failing RNG has to
	// refuse here, while nothing exists to clean up; minting it after the
	// materialise would leave a disk behind for an error no assertion caused.
	marker, err := randHex(8)
	if err != nil {
		return fmt.Errorf("mint the marker: %w", err)
	}

	// CLEANUP IS UNCONDITIONAL. A failed probe must leave no VM, no netns and no
	// 64 MiB disk behind: the disk in particular must be discarded on the
	// failure path, because a half-verified disk is not evidence of anything.
	var live *domain.Attachment
	var machine ports.Machine
	defer func() {
		cerr := s.cleanup(context.WithoutCancel(ctx), store, mode, o.testID, &machine, &live)
		if cerr != nil {
			// A cleanup failure never turns a PASS into a FAIL silently: a
			// leaked VMM outlives this process, so it is reported either way.
			fmt.Fprintf(w, "observed cleanup-warning=%v\n", cerr)
			if err == nil {
				err = fmt.Errorf("cleanup: %w", cerr)
			}
		}
	}()

	art, err := store.Materialize(ctx, image)
	if err != nil {
		return fmt.Errorf("materialize %v: %w", image, err)
	}
	art, err = store.Writable(ctx, art, o.testID)
	if err != nil {
		return fmt.Errorf("writable for %q: %w", o.testID, err)
	}
	s.writablePath = art.WritablePath
	mode.setWritable(art.WritablePath)
	fmt.Fprintf(w, "observed writable=%s\n", art.WritablePath)

	// LIFETIME 1: an ordinary create.
	if err = s.bootVM(ctx, mode, o.testID, dns, policy, &machine, &live); err != nil {
		return fmt.Errorf("lifetime 1: %w", err)
	}
	if s.markerFirst, err = writeAndRead(ctx, mode, machine, marker); err != nil {
		return fmt.Errorf("lifetime 1 marker: %w", err)
	}
	if s.bootIDFirst, err = readOne(ctx, mode, machine, "/bin/cat", "/proc/sys/kernel/random/boot_id"); err != nil {
		return fmt.Errorf("lifetime 1 boot id: %w", err)
	}
	if s.resolvFirst, err = readOne(ctx, mode, machine, "/bin/cat", "/etc/resolv.conf"); err != nil {
		return fmt.Errorf("lifetime 1 resolv.conf: %w", err)
	}

	// FLUSH BEFORE THE KILL. Runtime.Stop is a SIGKILL of the VMM
	// (firecracker/stop.go), so anything still in the guest page cache never
	// reaches artifact.ext4 — ext4 commits dirty pages on a ~5s timer, and the
	// first real run lost exactly this way: the second VM booted, re-provisioned
	// promptly, and `cat /resume-spike-marker` answered "No such file". The
	// disk was preserved; the write had not landed.
	//
	// The probe REQUIRES exit 0 here, unlike the production stop, which logs and
	// proceeds: a spike whose evidence can be "we synced, maybe" is not
	// evidence. The production policy is stated in syncGuestFilesystem's doc.
	if s.syncOut, s.syncErr = syncGuestFilesystem(ctx, mode, machine, syncTimeout); s.syncErr != nil {
		return fmt.Errorf("lifetime 1 sync (before stop): %w", s.syncErr)
	}

	// THE STOP HALF: the VMM dies and the wire is torn down, and the writable
	// STAYS. There is deliberately NO Artifacts.Discard here; that omission is
	// the whole point.
	if err = mode.stop(ctx, machine, *live); err != nil {
		return fmt.Errorf("stop lifetime 1: %w", err)
	}
	machine, live = nil, nil

	// THE DISK MUST STILL BE THERE. Stop renames nothing and Discard has not run,
	// so the file the second VM is about to boot from is the same inode the
	// guest just synced (firecracker/boot.go hard-links artifact.ext4 into the
	// jail rather than copying it). If it is missing, the resume would fail for
	// a reason that has nothing to do with the guest, so say so plainly instead
	// of booting into it.
	if err = requirePreservedDisk(s.writablePath); err != nil {
		return fmt.Errorf("after stop lifetime 1: %w", err)
	}

	// LIFETIME 2: the resume. Same disk, a fresh VM, the Provision sequence
	// again — which is exactly what a real resume must do.
	if err = s.bootVM(ctx, mode, o.testID, dns, policy, &machine, &live); err != nil {
		return fmt.Errorf("lifetime 2 (resume): %w", err)
	}
	if s.markerSecond, err = readOne(ctx, mode, machine, "/bin/sh", "-c", "cat "+spikeMarkerPath); err != nil {
		return fmt.Errorf("lifetime 2 marker read: %w", err)
	}
	if s.bootIDSecond, err = readOne(ctx, mode, machine, "/bin/cat", "/proc/sys/kernel/random/boot_id"); err != nil {
		return fmt.Errorf("lifetime 2 boot id: %w", err)
	}
	if s.execOut, err = readOne(ctx, mode, machine, "/bin/sh", "-c", "echo ok"); err != nil {
		return fmt.Errorf("lifetime 2 exec: %w", err)
	}
	if s.rootfsOut, err = readOne(ctx, mode, machine, "/bin/sh", "-c", containerRootfsListScript); err != nil {
		return fmt.Errorf("lifetime 2 container rootfs: %w", err)
	}
	if s.resolvSecond, err = readOne(ctx, mode, machine, "/bin/cat", "/etc/resolv.conf"); err != nil {
		return fmt.Errorf("lifetime 2 resolv.conf: %w", err)
	}
	return s.check()
}

// bootVM attaches, boots and provisions one VM — the create half, used for BOTH
// boots so the resume cannot skip a step the create performs.
func (s *spikeState) bootVM(ctx context.Context, mode bootMode, id string, dns []string,
	policy domain.UserGroupPolicy, machine *ports.Machine, live **domain.Attachment) error {
	att, err := mode.attach(ctx, id)
	if err != nil {
		return fmt.Errorf("attach network: %w", err)
	}
	m, used, err := mode.start(ctx, id, att, dns, policy)
	if err != nil {
		// The VM did not come up; the namespace it was given must not outlive
		// it.
		_ = mode.stop(context.WithoutCancel(ctx), nil, used)
		return err
	}
	*machine = m
	*live = &used
	return nil
}

// cleanup tears the probe down: the VM, its network, and finally the disk.
func (s *spikeState) cleanup(ctx context.Context, store ports.ArtifactStore, mode bootMode,
	id string, machine *ports.Machine, live **domain.Attachment) error {
	var errs []error
	if (*machine != nil) || (*live != nil) {
		var att domain.Attachment
		if *live != nil {
			att = **live
		}
		if err := mode.stop(ctx, *machine, att); err != nil {
			errs = append(errs, fmt.Errorf("stop: %w", err))
		}
	}
	if err := store.Discard(ctx, id); err != nil {
		errs = append(errs, fmt.Errorf("discard %q: %w", id, err))
	}
	return errors.Join(errs...)
}

// writeAndRead writes value to the marker path inside the container and returns
// what a fresh read sees.
//
// It is an exec INSIDE the container, the same primitive fs/write uses
// (httpapi/handlers_fs.go), because that is the only write that lands where the
// container can see it (kata/files.go documents why CopyFile cannot).
//
// The script is `printf` with NO stdin, for two reasons: Exec carries no stdin
// (ports.Agent.Exec takes only a Command), so a `cat >` form would hang on both
// backends; and embedding the value in the argv rather than a shell variable
// keeps the marker's exact bytes out of the guest's process environment, where a
// second `sh` would not see them.
func writeAndRead(ctx context.Context, mode bootMode, m ports.Machine, value string) (string, error) {
	script := "printf %s " + shellQuote(value) + " > " + spikeMarkerPath
	if res, err := mode.exec(ctx, m, ports.Command{Path: "/bin/sh", Args: []string{"-c", script}}); err != nil {
		return "", fmt.Errorf("write: %w", err)
	} else if res.ExitCode != 0 {
		return "", fmt.Errorf("write exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return readOne(ctx, mode, m, "/bin/sh", "-c", "cat "+spikeMarkerPath)
}

// shellQuote single-quotes s for POSIX sh. value is hex from randHex, so it holds
// no quote; the branch is here so the function stays correct if that changes.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// readOne runs one command and returns its stdout, refusing a non-zero exit.
func readOne(ctx context.Context, mode bootMode, m ports.Machine, path string, args ...string) (string, error) {
	res, err := mode.exec(ctx, m, ports.Command{Path: path, Args: args})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%s %v exited %d: %s", path, args, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return string(res.Stdout), nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// syncTimeout bounds the guest flush. A sync on a small rootfs takes
// milliseconds; the bound exists so a guest whose I/O hangs cannot hold the
// spike open, which is the same reason the production stop bounds its sync.
const syncTimeout = 5 * time.Second

// syncGuestFilesystem flushes the container's filesystem to the preserved disk
// BEFORE the VMM is killed, and returns "ok" on success.
//
// # Why this is not optional
//
// Runtime.Stop SIGKILLs the VMM (firecracker/stop.go). A SIGKILL'd guest never
// gets to run its own shutdown, so dirty pages in its page cache are lost: ext4
// commits on a timer (~5s by default, `commit=`), and a write made a moment
// before the kill simply never reaches artifact.ext4. The first real run of this
// spike failed exactly there — lifetime 2 booted and re-provisioned cleanly, then
// `cat /resume-spike-marker` said "No such file". The disk was preserved and the
// data was not, because nothing flushed it. Same inode, no flush.
//
// # Two policies, deliberately different
//
// PRODUCTION (the later StopSandbox step) should LOG AND PROCEED: a sandbox that
// cannot be flushed is still better stopped than abandoned, and a failed sync
// must not leave a guest running. THIS SPIKE FAILS: its whole output is a claim
// about durability, and a claim resting on a flush that may not have happened is
// not evidence. The caller enforces that by refusing a non-nil error.
//
// The command is /bin/sync because sync(1) is present in every image this daemon
// can boot (it is in busybox and coreutils alike), takes no arguments, and
// returns only once the kernel's own writeback has completed.
func syncGuestFilesystem(ctx context.Context, mode bootMode, m ports.Machine, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := mode.exec(ctx, m, ports.Command{Path: "/bin/sync"})
	if err != nil {
		return "", fmt.Errorf("exec /bin/sync: %w", err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("/bin/sync exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return "ok", nil
}

// requirePreservedDisk refuses to boot the resume VM from a file that Stop did
// not leave behind.
//
// It is a HOST-side check and it is deliberately shallow: it stats the path and
// nothing else. Its only job is to separate "the resume failed because the guest
// lost the data" from "the resume failed because the disk vanished", which are
// different bugs with different owners. It does not try to verify contents — the
// marker read after the second boot is the content check, and duplicating it here
// would mean re-implementing ext4 parsing in a spike.
func requirePreservedDisk(path string) error {
	if path == "" {
		return errors.New("no writable path was recorded: the disk cannot be checked")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("the preserved disk %s: %w", path, err)
	}
	if fi.Size() == 0 {
		return fmt.Errorf("the preserved disk %s is empty", path)
	}
	return nil
}

// spikeRandRead is crypto/rand.Read, replaceable so a test can drive the
// degraded-RNG path. It is a variable for the same reason the seam is: the real
// source is the binary's, and a test must be able to make it fail.
var spikeRandRead = rand.Read

// randHex returns n random bytes as hex.
//
// A FAILING RNG IS AN ERROR, never a substitute value. The marker's job is to be
// unique; a constant would make every spike write the same bytes, so a resume
// could "preserve" a marker a stale disk already held and the proof would be
// vacuous. The caller mints the marker BEFORE it touches a guest, so a refusal
// here costs nothing.
func randHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := spikeRandRead(b); err != nil {
		return "", fmt.Errorf("random marker (%d bytes): %w", n, err)
	}
	return hex.EncodeToString(b), nil
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
