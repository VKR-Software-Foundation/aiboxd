package resumespike

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/guestfs"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// The slice ports and value objects runProbe works through, aliased so a reader
// can see they are the production types.
type (
	// ArtifactStore is the store runProbe mints the writable from.
	ArtifactStore = sandbox.ArtifactStore
	// Artifact is one materialised image artifact.
	Artifact = sandbox.Artifact
	// Machine is the handle to one booted VM.
	Machine = sandbox.Machine
	// GuestSpec is what the guest is told about the sandbox it belongs to.
	GuestSpec = sandbox.GuestSpec
	// Command is one process to run in the guest.
	Command = command.Command
	// ExecResult is the outcome of one in-guest process.
	ExecResult = command.ExecResult
)

// mode is the one seam between the fake and real backends.
//
// Everything ELSE — the writable mint, the stop that keeps the disk, the
// assertions — is the shared runProbe body, so the fake path proves the same loop
// the root run will execute.
type mode interface {
	// setWritable tells the mode which per-sandbox disk to boot with. It is
	// called once, before the first start, so both boot cycles use the SAME file.
	setWritable(path string)
	// attach joins the network for id.
	attach(ctx context.Context, id string) (Attachment, error)
	// start boots and provisions a VM on the attachment. art carries the boot
	// paths, which the real backend takes from the store.
	start(ctx context.Context, id string, att Attachment, art Artifact, dns []string, policy UserGroupPolicy) (Machine, Attachment, error)
	// stop terminates the VM and tears the network down; it does NOT discard the
	// writable.
	stop(ctx context.Context, m Machine, att Attachment) error
	// exec runs one command in the sandbox's container.
	exec(ctx context.Context, m Machine, cmd Command) (ExecResult, error)
}

// runProbe is the flow both backends share.
func (s *state) runProbe(ctx context.Context, o *Options, store ArtifactStore, m mode, w io.Writer) (err error) {
	ref, err := image.ParseImageRef(o.image)
	if err != nil {
		return fmt.Errorf("parse -image: %w", err)
	}
	mem, err := sandbox.NewMemoryMiB(orDefault(o.memory, sandbox.MinMemoryMiB))
	if err != nil {
		return fmt.Errorf("-memory: %w", err)
	}
	vcpus, err := sandbox.NewVCPUs(orDefault(o.vcpus, 1))
	if err != nil {
		return fmt.Errorf("-vcpus: %w", err)
	}
	if _, err := sandbox.NewSandbox(o.testID, ref, mem, vcpus); err != nil {
		return fmt.Errorf("sandbox %q: %w", o.testID, err)
	}
	policy, err := o.policy()
	if err != nil {
		return err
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
	// writable disk behind: the disk in particular must be discarded on the
	// failure path, because a half-verified disk is not evidence of anything.
	var live *Attachment
	var machine Machine
	defer func() {
		cerr := s.cleanup(context.WithoutCancel(ctx), store, m, o.testID, &machine, &live)
		if cerr != nil {
			// A cleanup failure never turns a PASS into a FAIL silently: a
			// leaked VMM outlives this process, so it is reported either way.
			fmt.Fprintf(w, "observed cleanup-warning=%v\n", cerr)
			if err == nil {
				err = fmt.Errorf("cleanup: %w", cerr)
			}
		}
	}()

	art, err := store.Materialize(ctx, ref)
	if err != nil {
		return fmt.Errorf("materialize %v: %w", ref, err)
	}
	art, err = store.Writable(ctx, art, o.testID)
	if err != nil {
		return fmt.Errorf("writable for %q: %w", o.testID, err)
	}
	s.writablePath = art.WritablePath
	m.setWritable(art.WritablePath)
	fmt.Fprintf(w, "observed writable=%s\n", art.WritablePath)

	// LIFETIME 1: an ordinary create.
	if err = s.bootVM(ctx, m, o.testID, dns, policy, art, &machine, &live); err != nil {
		return fmt.Errorf("lifetime 1: %w", err)
	}
	if s.markerFirst, err = writeAndRead(ctx, m, machine, marker); err != nil {
		return fmt.Errorf("lifetime 1 marker: %w", err)
	}
	if s.bootIDFirst, err = readOne(ctx, m, machine, "/bin/cat", "/proc/sys/kernel/random/boot_id"); err != nil {
		return fmt.Errorf("lifetime 1 boot id: %w", err)
	}
	if s.resolvFirst, err = readOne(ctx, m, machine, "/bin/cat", "/etc/resolv.conf"); err != nil {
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
	// evidence.
	if s.syncOut, s.syncErr = syncGuestFilesystem(ctx, m, machine, syncTimeout); s.syncErr != nil {
		return fmt.Errorf("lifetime 1 sync (before stop): %w", s.syncErr)
	}

	// THE STOP HALF: the VMM dies and the wire is torn down, and the writable
	// STAYS. There is deliberately NO Discard here; that omission is the whole
	// point.
	if err = m.stop(ctx, machine, *live); err != nil {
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
	if err = s.bootVM(ctx, m, o.testID, dns, policy, art, &machine, &live); err != nil {
		return fmt.Errorf("lifetime 2 (resume): %w", err)
	}
	if s.markerSecond, err = readOne(ctx, m, machine, "/bin/sh", "-c", "cat "+spikeMarkerPath); err != nil {
		return fmt.Errorf("lifetime 2 marker read: %w", err)
	}
	if s.bootIDSecond, err = readOne(ctx, m, machine, "/bin/cat", "/proc/sys/kernel/random/boot_id"); err != nil {
		return fmt.Errorf("lifetime 2 boot id: %w", err)
	}
	if s.execOut, err = readOne(ctx, m, machine, "/bin/sh", "-c", "echo ok"); err != nil {
		return fmt.Errorf("lifetime 2 exec: %w", err)
	}
	if s.rootfsOut, err = readOne(ctx, m, machine, "/bin/sh", "-c", containerRootfsListScript); err != nil {
		return fmt.Errorf("lifetime 2 container rootfs: %w", err)
	}
	if s.resolvSecond, err = readOne(ctx, m, machine, "/bin/cat", "/etc/resolv.conf"); err != nil {
		return fmt.Errorf("lifetime 2 resolv.conf: %w", err)
	}
	return s.check()
}

// bootVM attaches, boots and provisions one VM — the create half, used for BOTH
// boots so the resume cannot skip a step the create performs.
func (s *state) bootVM(ctx context.Context, m mode, id string, dns []string,
	policy UserGroupPolicy, art Artifact, machine *Machine, live **Attachment) error {
	att, err := m.attach(ctx, id)
	if err != nil {
		return fmt.Errorf("attach network: %w", err)
	}
	got, used, err := m.start(ctx, id, att, art, dns, policy)
	if err != nil {
		// The VM did not come up; the namespace it was given must not outlive
		// it.
		_ = m.stop(context.WithoutCancel(ctx), nil, used)
		return err
	}
	*machine = got
	*live = &used
	return nil
}

// cleanup tears the probe down: the VM, its network, and finally the disk.
func (s *state) cleanup(ctx context.Context, store ArtifactStore, m mode,
	id string, machine *Machine, live **Attachment) error {
	var errs []error
	if (*machine != nil) || (*live != nil) {
		var att Attachment
		if *live != nil {
			att = **live
		}
		if err := m.stop(ctx, *machine, att); err != nil {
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
// (internal/adapters/inbound/daemon/handlers/fs.go), because that is the only write that lands
// where the container can see it (internal/adapters/outbound/runtime/kata/payload/payload_guest_paths.go documents
// why CopyFile cannot).
//
// The script is `printf` with NO stdin, for two reasons: Exec carries no stdin
// (command.ExecAgent takes only a Command), so a `cat >` form would hang on both
// backends; and embedding the value in the argv rather than a shell variable
// keeps the marker's exact bytes out of the guest's process environment, where a
// second `sh` would not see them.
func writeAndRead(ctx context.Context, m mode, machine Machine, value string) (string, error) {
	script := "printf %s " + guestfs.ShellQuote(value) + " > " + spikeMarkerPath
	if res, err := m.exec(ctx, machine, Command{Path: "/bin/sh", Args: []string{"-c", script}}); err != nil {
		return "", fmt.Errorf("write: %w", err)
	} else if res.ExitCode != 0 {
		return "", fmt.Errorf("write exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return readOne(ctx, m, machine, "/bin/sh", "-c", "cat "+spikeMarkerPath)
}

// readOne runs one command and returns its stdout, refusing a non-zero exit.
func readOne(ctx context.Context, m mode, machine Machine, path string, args ...string) (string, error) {
	res, err := m.exec(ctx, machine, Command{Path: path, Args: args})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%s %v exited %d: %s", path, args, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return string(res.Stdout), nil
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
func syncGuestFilesystem(ctx context.Context, m mode, machine Machine, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := m.exec(ctx, machine, Command{Path: "/bin/sync"})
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
var spikeRandRead = crand.Read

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
