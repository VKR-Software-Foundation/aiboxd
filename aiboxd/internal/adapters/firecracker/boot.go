package firecracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// vmmConfig is the fc.json Firecracker is started with, field for field as
// demo/jailer-net/run.sh:400-439 writes it.
//
// Every path in it is CHROOT-RELATIVE: the jailer chroots before exec, so
// Firecracker resolves them inside the jail and a host path here would produce
// "No such file or directory" for a file that plainly exists (run.sh:23-29).
type vmmConfig struct {
	BootSource        bootSource    `json:"boot-source"`
	Drives            []drive       `json:"drives"`
	MachineConfig     machineConfig `json:"machine-config"`
	NetworkInterfaces []networkIf   `json:"network-interfaces"`
	Vsock             vsock         `json:"vsock"`
	Serial            serial        `json:"serial"`
}

type bootSource struct {
	KernelImagePath string `json:"kernel_image_path"`
	BootArgs        string `json:"boot_args"`
}

type drive struct {
	DriveID      string `json:"drive_id"`
	PathOnHost   string `json:"path_on_host"`
	IsRootDevice bool   `json:"is_root_device"`
	IsReadOnly   bool   `json:"is_read_only"`
}

type machineConfig struct {
	VCPUCount  int `json:"vcpu_count"`
	MemSizeMiB int `json:"mem_size_mib"`
}

type networkIf struct {
	IfaceID     string `json:"iface_id"`
	HostDevName string `json:"host_dev_name"`
	GuestMAC    string `json:"guest_mac"`
}

type vsock struct {
	GuestCID uint32 `json:"guest_cid"`
	UDSPath  string `json:"uds_path"`
}

type serial struct {
	SerialOutPath string `json:"serial_out_path"`
}

// bootArgs is the demo's boot_args verbatim (run.sh:404). The parts that matter
// to this system: root=/dev/vda ro matches the read-only vda below, rootfstype
// is erofs, and agent.log_vport=1025 is the guest log port.
const bootArgs = "console=ttyS0 root=/dev/vda ro rootfstype=erofs init=/sbin/init " +
	"agent.log_vport=1025 agent.log=debug panic=1"

// buildConfig renders the config for spec.
//
// Two values are deliberately NOT taken from the demo's literals: the TAP name
// and the guest MAC come from spec.Network, because a per-VM TAP is the whole
// point of the attachment and hard-coding tap0 would make every sandbox fight
// over one device. Everything else is the demo's constant.
//
// No "smt" key is written. The brief allows it "if the demo sets it"; the demo
// does not (run.sh:420-423), and its proven boot therefore ran with
// Firecracker's default, so adding the key here would change what was proven.
func buildConfig(spec ports.BootSpec, kernelArg, rootFSArg, writableArg string) vmmConfig {
	drives := []drive{{
		DriveID:      "vda",
		PathOnHost:   rootFSArg,
		IsRootDevice: true,
		IsReadOnly:   true,
	}}
	if spec.WritablePath != "" {
		// The writable drive is the raw ext4 as a whole block device, never a
		// partition of it (run.sh:414-418).
		drives = append(drives, drive{
			DriveID:      "vdb",
			PathOnHost:   writableArg,
			IsRootDevice: false,
			IsReadOnly:   false,
		})
	}
	return vmmConfig{
		BootSource: bootSource{KernelImagePath: kernelArg, BootArgs: bootArgs},
		Drives:     drives,
		MachineConfig: machineConfig{
			VCPUCount:  int(spec.VCPUs),
			MemSizeMiB: int(spec.MemoryMiB),
		},
		NetworkInterfaces: []networkIf{{
			IfaceID:     ifaceID,
			HostDevName: spec.Network.TAP,
			GuestMAC:    spec.Network.MAC,
		}},
		Vsock:  vsock{GuestCID: guestCID, UDSPath: defaultVsockArg},
		Serial: serial{SerialOutPath: consoleArg},
	}
}

// validate rejects a spec before anything is created, so a bad request cannot
// leave a half-staged jail or a running VM behind.
func validate(spec ports.BootSpec) error {
	if err := validateSandboxID(spec.SandboxID); err != nil {
		return err
	}
	if !spec.VCPUs.Valid() {
		return fmt.Errorf("%w: vcpu count %d is invalid", ErrInvalidSpec, spec.VCPUs)
	}
	if !spec.MemoryMiB.Valid() {
		return fmt.Errorf("%w: memory %v is invalid", ErrInvalidSpec, spec.MemoryMiB)
	}
	if spec.KernelPath == "" {
		return fmt.Errorf("%w: no kernel path", ErrInvalidSpec)
	}
	if spec.RootFSPath == "" {
		return fmt.Errorf("%w: no rootfs path", ErrInvalidSpec)
	}
	if spec.WritablePath != "" && spec.WritablePath == spec.RootFSPath {
		// vdb is opened read-write and the rootfs is a shared image; pointing
		// the writable drive at it would let one sandbox write into every
		// sandbox's image.
		return fmt.Errorf("%w: writable path is the root filesystem %q", ErrInvalidSpec, spec.WritablePath)
	}
	// The TAP name and MAC are written into the VMM config verbatim, so an
	// empty one is a VM that boots without a working NIC.
	if spec.Network.TAP == "" {
		return fmt.Errorf("%w: network attachment has no TAP device", ErrInvalidSpec)
	}
	// The guest address and prefix are what UpdateInterface must repeat, and a
	// config without a NIC cannot serve any of them, so they are validated with
	// the fields that reach the VMM config.
	if spec.Network.IP == "" {
		return fmt.Errorf("%w: network attachment has no guest IP", ErrInvalidSpec)
	}
	if spec.Network.MAC == "" {
		return fmt.Errorf("%w: network attachment has no MAC", ErrInvalidSpec)
	}
	if spec.Network.NetworkID == "" {
		return fmt.Errorf("%w: network attachment has no network namespace id", ErrInvalidSpec)
	}
	// The console names are jail-relative file names, never host paths: the
	// adapter chooses the base of each one (see consoleLogNames). An empty list
	// is legal and means the adapter's own two.
	for _, name := range spec.ConsoleLogPaths {
		if err := validateConsoleLogName(name); err != nil {
			return err
		}
	}
	return nil
}

// validateSandboxID keeps the id usable as one path component in the jail
// layout and as the jailer's --id.
//
// The ALPHABET is not restated here: it is domain.ValidateSandboxID, the single
// source of truth (domain.SandboxIDCharset, derived from the jailer's rule). A
// second copy in this file is precisely how the original defect happened — the
// copy said [A-Za-z0-9._-], the jailer said [A-Za-z0-9.-], and an id the API
// accepted ("alpine_3.20") reached the jailer and made it exit 1. What IS
// adapter-specific is the path rule below: "." and ".." pass the alphabet and
// would escape the per-sandbox directory.
func validateSandboxID(id string) error {
	if id == "" {
		return fmt.Errorf("%w: empty sandbox id", ErrInvalidSpec)
	}
	if id == "." || id == ".." {
		return fmt.Errorf("%w: sandbox id %q is not a usable directory name", ErrInvalidSpec, id)
	}
	if err := domain.ValidateSandboxID(id); err != nil {
		return fmt.Errorf("%w: sandbox id %q: %s", ErrInvalidSpec, id, err)
	}
	return nil
}

// Boot implements ports.Runtime.
//
// The order is the demo's: stage the jail, write the config, launch the jailer,
// then take the pid from the pid file the jailer leaves behind. Nothing in it
// reads the process table.
//
// Every failure after the jail has been staged removes the staged tree before
// returning. The staged kernel and rootfs are ~196 MiB per attempt, and a create
// that fails here is not going to be stopped by anyone: the caller never
// received a machine handle, so Stop cannot be its cleanup. The error text
// carries the VMM's own tail (see jailerExited and awaitFailed), so removing the
// files does not also remove the explanation.
func (r *Runtime) Boot(ctx context.Context, spec ports.BootSpec) (ports.Machine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validate(spec); err != nil {
		return nil, err
	}
	if err := r.stage(spec); err != nil {
		// stageOne can fail midway: whatever it already copied is this
		// attempt's and nothing else's.
		_ = removeJailTree(r.sandboxDir(spec.SandboxID))
		return nil, err
	}
	cfg := buildConfig(spec, r.cfg.KernelArg, r.cfg.RootFSArg, r.cfg.WritableArg)
	if err := writeConfig(r.jailRoot(spec.SandboxID), cfg); err != nil {
		_ = removeJailTree(r.sandboxDir(spec.SandboxID))
		return nil, err
	}
	w, err := r.launch(spec)
	if err != nil {
		// launch is where the cleanup responsibility changes hands: BEFORE
		// cmd.Start nothing of this attempt is running, so the tree goes;
		// after it, launch either reaped the child itself or returned a watch
		// the caller owns (see launch's doc).
		if w == nil {
			_ = removeJailTree(r.sandboxDir(spec.SandboxID))
		}
		return nil, err
	}
	ref, err := r.awaitPidFile(ctx, spec.SandboxID, w)
	// The launch handle is only needed until the pid file has been read; after
	// that the pid it names is the machine's identity and Stop needs no
	// bookkeeping. It is dropped on both paths: holding one per attempt would
	// grow without bound in a long-lived daemon, and the waiter goroutine only
	// ever updates an entry the map still holds (see launch).
	r.forgetLaunch(spec.SandboxID, w)
	if err != nil {
		// Nobody received a handle, so this is the last chance to stop the
		// process: reap the jailer if it is already gone, otherwise kill and
		// reap it, and remove the tree. awaitFailed reports what could not be
		// stopped, and keeps the jail in that case the way Stop does.
		return nil, r.awaitFailed(ctx, spec.SandboxID, w, err)
	}
	return &machine{
		ref: ref,
		// The paths the VMM WROTE, not the names the caller passed: the serial
		// log is inside the jail root and the jailer's stderr is beside it, so
		// the adapter is the only layer that can resolve either.
		consolePaths: r.consoleLogPaths(spec.SandboxID, spec.ConsoleLogPaths),
		vsock:        r.vsockPath(spec.SandboxID),
		network:      spec.Network,
		// The directory this adapter staged, carried on the handle so Stop can
		// remove it. It is the sandbox level, not the jail root: the ~196 MiB
		// kernel and rootfs copies live above root/.
		jailDir: r.sandboxDir(spec.SandboxID),
	}, nil
}

// stage copies the boot artifacts into the jail the way run.sh:361-392 does:
// the config's paths are chroot-relative, so a file that is not in the jail does
// not exist at boot. Copies are reflinks where the filesystem allows it and full
// copies otherwise — the demo reports which, and so does this.
func (r *Runtime) stage(spec ports.BootSpec) error {
	jail := r.jailRoot(spec.SandboxID)
	if err := os.MkdirAll(jail, 0o755); err != nil {
		return fmt.Errorf("firecracker: create jail %s: %w", jail, err)
	}
	type stagedFile struct {
		src string
		dst string
		// mode is the demo's mode for this file (run.sh:387-388).
		mode os.FileMode
		// vmmWrites marks the drive the VMM opens read+write, which therefore
		// has to be OWNED by the uid the VMM runs as. See the chown below.
		vmmWrites bool
	}
	staged := []stagedFile{
		// 0444 for the two read-only images (the boot args say ro); run.sh:387.
		// Read-only for the VMM too: vda is is_read_only in the config and the
		// kernel image is only ever read, so 0444 is enough for a RunUID reader
		// and no chown is needed. Giving them away would only remove the
		// root-readability the staging process relies on.
		{src: spec.KernelPath, dst: filepath.Join(jail, strings.TrimPrefix(r.cfg.KernelArg, "/")), mode: 0o444},
		{src: spec.RootFSPath, dst: filepath.Join(jail, strings.TrimPrefix(r.cfg.RootFSArg, "/")), mode: 0o444},
	}
	// serial.log is created before the VMM starts, the way run.sh:391 touches
	// it, so a missing serial_out_path is never the thing that fails a boot.
	serialPath := r.serialLogPath(spec.SandboxID)
	if err := truncateForRun(serialPath); err != nil {
		return fmt.Errorf("firecracker: create console log %s: %w", serialPath, err)
	}
	if spec.WritablePath != "" {
		// 0644 because the guest may need to write its ext4 journal, and the
		// VMM opens it read-write as RunUID (run.sh:384,389-391).
		staged = append(staged, stagedFile{
			src:       spec.WritablePath,
			dst:       filepath.Join(jail, strings.TrimPrefix(r.cfg.WritableArg, "/")),
			mode:      0o644,
			vmmWrites: true,
		})
	}
	for _, s := range staged {
		if err := r.stageOne(s.src, s.dst, s.mode); err != nil {
			return err
		}
		if !s.vmmWrites {
			continue
		}
		// DO NOT DELETE THIS CHOWN as redundant with the 0644 above. Ownership
		// and mode are different questions, and only the owner can write: the
		// VMM runs as RunUID (the jailer's --uid), and it opens a non-read-only
		// drive READ+WRITE while parsing the config — Firecracker's
		// vmm/src/devices/virtio/block/virtio/device.rs:70-76 sets
		// `.write(!is_read_only)`, reached from main.rs:597-599 ->
		// drive.rs:159-161. A root:root 0644 artifact is therefore EACCES for
		// the VMM, which exits before it ever attaches the NIC. The demo states
		// the requirement outright at run.sh:393-395:
		//
		//	Firecracker opens vdb read-write as $RUN_UID inside the jail, so the
		//	artifact must be owned by that uid -- root:root 0644 cannot be
		//	opened for writing.
		//
		// The chown goes through Config.Chown so a test can assert it without
		// CAP_CHOWN; production uses os.Chown.
		if err := r.cfg.Chown(s.dst, int(r.cfg.RunUID), int(r.cfg.RunGID)); err != nil {
			return fmt.Errorf("firecracker: give %s to the VMM user %d:%d: %w "+
				"(the VMM opens this drive read-write as RunUID, so it must own it; "+
				"run.sh:393-395)", s.dst, r.cfg.RunUID, r.cfg.RunGID, err)
		}
	}
	return nil
}

// stageOne links or copies src to dst and applies mode.
func (r *Runtime) stageOne(src, dst string, mode os.FileMode) error {
	if err := linkOrCopy(src, dst); err != nil {
		return fmt.Errorf("firecracker: stage %s into the jail: %w", src, err)
	}
	if err := os.Chmod(dst, mode); err != nil {
		return fmt.Errorf("firecracker: set mode on %s: %w", dst, err)
	}
	return nil
}

// linkOrCopy is the demo's copy_into_jail (run.sh:361-371): a reflink when the
// filesystem supports one, a full copy otherwise. The result must be a regular
// file, because the jail cannot follow a symlink to a host path that does not
// exist inside it.
//
// A SYMLINK SOURCE IS ALWAYS COPIED, never linked. os.Link does not dereference,
// so hard-linking a symlinked kernel stages a copy of the LINK: inside the jail
// it points at a relative host path that does not exist, and Firecracker cannot
// open /vmlinux. The demo's vmlinux.container is exactly such a link
// (run.sh:377-380), and cp follows it. Linking only when the source is a regular
// file is what makes this independent of which filesystem the operator chose.
func linkOrCopy(src, dst string) error {
	if fi, err := os.Lstat(src); err == nil && fi.Mode().IsRegular() {
		if err := os.Link(src, dst); err == nil {
			return nil
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// writeConfig writes fc.json into the jail root.
func writeConfig(jail string, cfg vmmConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("firecracker: marshal config: %w", err)
	}
	b = append(b, '\n')
	path := filepath.Join(jail, "fc.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return fmt.Errorf("firecracker: write %s: %w", path, err)
	}
	return nil
}

// launch execs the jailer exactly as run.sh:568-579 does.
//
// --netns is passed to the JAILER, not to the VMM: the jailer setns(2)s into the
// namespace before it chroots and execs, so Firecracker is born inside the
// netns and finds the TAP there (run.sh:552-555).
//
// The jailer is NOT waited on. It re-execs, so the process witnessed here is
// short-lived while the VMM keeps running; waiting would either block until the
// VM died or reap the pid the VMM still needs. What is waited on is the pid file.
//
// OWNERSHIP OF THE CHILD. The returned watch is non-nil only when cmd.Start
// succeeded, and from that moment the caller owns the child: it must pass the
// watch to awaitPidFile, and on any failure either stop it itself or hand it to
// awaitFailed. On every error path here the child has already been waited for,
// or no child was ever started, and the watch is nil — so a caller that sees an
// error and a nil watch removes the staged jail, and a caller that sees an error
// and a watch must not.
func (r *Runtime) launch(spec ports.BootSpec) (*launchWatch, error) {
	argv := []string{
		"--id", spec.SandboxID,
		"--exec-file", r.cfg.ExecPath,
		"--uid", fmt.Sprint(r.cfg.RunUID),
		"--gid", fmt.Sprint(r.cfg.RunGID),
		"--chroot-base-dir", r.cfg.ChrootBase,
		"--netns", filepath.Join(r.cfg.NetNSDir, spec.Network.NetworkID),
		"--resource-limit", r.cfg.ResourceLimit,
		"--",
		"--config-file", "/fc.json",
		"--no-api",
	}
	cmd := exec.Command(r.cfg.JailerPath, argv...)
	cmd.Env = append(os.Environ(), r.cfg.JailerEnv...)
	// A fresh session, because the VMM must not die with the process that
	// launched it (run.sh:568 runs under setsid).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// stdin closed: with --no-api nothing reads the console from a terminal,
	// and an inherited stdin is a descriptor the VMM would hold forever.
	cmd.Stdin = nil
	// serial.log is created (and truncated) before the VMM starts, the way
	// run.sh:391 touches it: the VMM opens serial_out_path to write the guest
	// console, and a missing file would be a boot failure unrelated to anything
	// the caller did.
	//
	// It is truncated HERE rather than in stage() because this is the moment
	// the run begins: a stale console from a previous attempt at the same
	// sandbox id would otherwise be quoted as if the current VMM had written it.
	serialPath := r.serialLogPath(spec.SandboxID)
	if err := truncateForRun(serialPath); err != nil {
		return nil, fmt.Errorf("firecracker: create console log %s: %w", serialPath, err)
	}

	// The jailer's own stderr is where Firecracker's startup failure lands,
	// since the jailer redirects nothing (run.sh:627-628). It goes to the
	// sandbox directory -- OUTSIDE root/, so it survives independently of the
	// chroot -- and is one of the two paths Boot reports as a console candidate
	// (consoleLogPaths), which is how a failed boot can be quoted back.
	stderrPath := r.stderrLogPath(spec.SandboxID)
	f, err := os.OpenFile(stderrPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("firecracker: open jailer stderr log %s: %w", stderrPath, err)
	}
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		f.Close()
		return nil, fmt.Errorf("firecracker: start jailer %s: %w", r.cfg.JailerPath, err)
	}
	// The parent closes its copy so the child is the only holder; the child
	// keeps writing to the same file.
	if err := f.Close(); err != nil {
		// The child IS running and nothing owns it yet, so it must not be
		// abandoned: a child nobody waits on is a zombie holding its pid, and a
		// jailer that never wrote its pid file would leave a VMM nobody can
		// name.
		closeErr := fmt.Errorf("firecracker: close jailer stderr after start: %w", err)
		if serr := r.reapStarted(spec.SandboxID, cmd); serr != nil {
			// The kill or the reap did not complete. The error names the pid so
			// the process can still be found; Boot removes the staged jail
			// because the watch is nil.
			return nil, errors.Join(closeErr, serr)
		}
		_ = os.Remove(stderrPath)
		return nil, closeErr
	}
	// The process is tracked so Boot can learn its exit status without reading
	// the process table, and because a child that is never waited on becomes a
	// zombie holding its pid. The reaper below is the only Wait: the jailer
	// re-execs, so this process exiting says nothing about the VMM, which is
	// why the machine ref comes from the pid file and not from here.
	//
	// Once Boot has its ref the entry is no longer needed and is dropped, so a
	// long-lived daemon does not accumulate one *exec.Cmd per booted VM.
	w := &launchWatch{cmd: cmd, signal: make(chan struct{})}
	r.mu.Lock()
	r.pending[spec.SandboxID] = w
	r.mu.Unlock()
	go r.reap(w)
	return w, nil
}

// reap waits for the jailer and records its exit status on its watch.
//
// It is the ONLY caller of cmd.Wait: Boot's cleanup kills the process and then
// waits for this goroutine to record the status (waitForExit), rather than
// calling Wait a second time, which the runtime forbids on one *exec.Cmd.
//
// The status is recorded on w and nowhere else. The map is not written here: a
// relaunch of the same sandbox id installs a new entry, so an old launch must
// neither write its exit status into that new entry — which would make the new
// boot report a jailer exit that never happened — nor re-insert the entry
// forgetLaunch deleted, which would leak it for the life of the daemon.
func (r *Runtime) reap(w *launchWatch) {
	_ = w.cmd.Wait()
	w.markExited(w.cmd.ProcessState.ExitCode())
}

// reapStarted stops and reaps a jailer that was started but cannot be handed to
// the caller, and reports what could not be done.
//
// It covers the window between cmd.Start and the watcher being installed: an
// error returned there would otherwise leave a process with no pid file, no
// watch and no owner.
func (r *Runtime) reapStarted(sandboxID string, cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	var errs []error
	if err := r.kill(pid); err != nil {
		errs = append(errs, err)
	}
	if err := r.awaitGone(cleanupContext(context.Background()), pid); err != nil {
		errs = append(errs, fmt.Errorf("%w: jailer pid %d for sandbox %q", err, pid, sandboxID))
	}
	// Wait is what reaps it, and it must run even if the kill failed: the
	// process is this one's child either way.
	_ = cmd.Wait()
	return errors.Join(errs...)
}

// forgetLaunch drops the tracked jailer once Boot is done with it.
//
// Only an entry that is still w is deleted. A relaunch may already have replaced
// it, and deleting the new launch's entry would take away the only record of a
// child that is still running.
func (r *Runtime) forgetLaunch(sandboxID string, w *launchWatch) {
	r.mu.Lock()
	if cur, ok := r.pending[sandboxID]; ok && cur == w {
		delete(r.pending, sandboxID)
	}
	r.mu.Unlock()
}

// awaitPidFile polls for the jailer's pid file and returns the pid it names.
//
// This is the ONLY source of a machine ref (README constraint 1). The jailer
// parent's argv contains every post-`--` argument, so a process-table match
// finds the parent as readily as the child and can return several pids; the
// file the jailer itself wrote is the only value that names the child.
//
// If the jailer exits before the file appears, Boot fails with the exit code and
// the tail of its stderr instead of waiting out the budget.
//
// The watch, not the sandbox id, names the launch being waited on: two boots of
// one id must not answer for each other's process.
func (r *Runtime) awaitPidFile(ctx context.Context, sandboxID string, w *launchWatch) (domain.MachineRef, error) {
	path := r.pidFilePath(sandboxID)
	deadline := time.Now().Add(jailerWaitBudgetDuration())
	tick := time.NewTicker(pidPollInterval)
	defer tick.Stop()
	for {
		if b, err := os.ReadFile(path); err == nil {
			ref, perr := parsePid(b)
			if perr != nil {
				return 0, fmt.Errorf("%w: %s", perr, path)
			}
			return ref, nil
		}
		if exitErr := r.jailerExited(sandboxID, w); exitErr != nil {
			return 0, exitErr
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%w: %s did not appear within %v", ErrPidFileMissing, path, jailerWaitBudgetDuration())
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-tick.C:
		}
	}
}

// jailerExited reports the jailer's exit if it has already failed, reading the
// stderr it wrote. A jailer that exited 0 without a pid file is reported as a
// missing pid file, not as a crash: it did not claim to have started anything.
//
// The status is the one the reaper recorded for the *exec.Cmd Boot started,
// never a scan of the process table, and it is read from THE launch's watch: an
// entry another boot installed for the same id says nothing about this one.
func (r *Runtime) jailerExited(sandboxID string, w *launchWatch) error {
	exited, code := w.status()
	if !exited {
		// The jailer is still running, or its exit has not been reaped yet; in
		// either case it may still write the pid file.
		return nil
	}
	if code == 0 {
		// Exited cleanly with no pid file. This is reported immediately rather
		// than waited out: the statement is positively "the jailer finished and
		// wrote nothing", not "nothing appeared within the budget".
		return fmt.Errorf("%w: jailer for %q exited 0 without writing %s",
			ErrPidFileMissing, sandboxID, r.pidFilePath(sandboxID))
	}
	stderr, _ := os.ReadFile(r.stderrLogPath(sandboxID))
	return &JailerExitError{
		Code:   code,
		Stderr: strings.TrimSpace(string(stderr)),
		// The bounded tails are what make this failure explain itself: the
		// sandbox directory that holds them is deleted by create's
		// compensation (app/stop.go:185-201), so anything not quoted here is
		// gone by the time an operator looks.
		Diagnosis: bootDiagnosis(r.stderrLogPath(sandboxID), r.serialLogPath(sandboxID)),
	}
}

// pidPollInterval is how often Boot looks for the pid file. It is a variable
// only so a test can shorten it; production uses the constant.
var pidPollInterval = 5 * time.Millisecond

// awaitFailed is Boot's cleanup for a launch that never produced a pid file.
//
// The caller has no machine handle — that is the point of the failure — so
// nothing outside this call can stop the process or remove the staged tree.
// What happens depends on what is still running:
//
//   - the jailer was reaped and wrote no pid: nothing is running; the tree goes
//     and the original error is returned;
//   - a pid file appeared after all: that pid is the process the jailer started
//     (it writes the file before it execs the VMM), so it is killed and awaited
//     the way Stop does, before the tree goes;
//   - the jailer is still running, whether or not the pid file is there: it is
//     SIGKILLed and reaped by the one Wait that owns it (the reaper goroutine),
//     and then the tree goes;
//   - a process survives, or a pid cannot be signalled: the tree is KEPT, the
//     way Stop keeps it for ErrProcessSurvived, and the error names the pid and
//     the directory that survived.
func (r *Runtime) awaitFailed(ctx context.Context, sandboxID string, w *launchWatch, cause error) error {
	dir := r.sandboxDir(sandboxID)

	var survivors []error
	// An orphaned VMM is stopped first: its pid is the only handle that exists
	// once the jailer is gone.
	if ref, ok := r.readPidFile(sandboxID); ok {
		pid := int(ref)
		if pid == w.pid() {
			// The jailer turned itself into the VMM (or wrote its own pid): the
			// reaper already owns this child's Wait, so it is killed and the
			// reaper's result awaited rather than waited on twice.
			if err := r.kill(w.pid()); err != nil {
				survivors = append(survivors, err)
			}
			if err := r.waitForExit(cleanupContext(ctx), w); err != nil {
				survivors = append(survivors, fmt.Errorf("pid %d: %w", pid, err))
			}
		} else if err := r.kill(pid); err != nil {
			survivors = append(survivors, err)
		} else if err := r.awaitGone(cleanupContext(ctx), pid); err != nil {
			survivors = append(survivors, fmt.Errorf("pid %d: %w", pid, err))
		}
	}
	// Then the jailer, if it is still running.
	if exited, _ := w.status(); !exited && w.pid() != 0 {
		if err := r.kill(w.pid()); err != nil {
			survivors = append(survivors, err)
		}
		if err := r.waitForExit(cleanupContext(ctx), w); err != nil {
			survivors = append(survivors, err)
		}
	}
	if len(survivors) > 0 {
		return fmt.Errorf("%w; the boot jail %s is kept because %s", cause, dir,
			errors.Join(survivors...))
	}
	// The jailer's stderr and the guest console are quoted in the error
	// (bootDiagnosis / JailerExitError), so removing the staged ~196 MiB of
	// kernel and rootfs does not also remove the explanation.
	if err := removeJailTree(dir); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// waitForExit waits for the reaper to record w's exit, without calling Wait
// itself: the reaper goroutine is the sole owner of that call, and a second one
// on the same *exec.Cmd is a data race (and a documented misuse).
//
// It returns ctx.Err() if the record does not arrive before the (detached,
// bounded) cleanup context expires, so a process that ignores SIGKILL is reported
// as a survivor rather than blocking forever.
func (r *Runtime) waitForExit(ctx context.Context, w *launchWatch) error {
	if exited, _ := w.status(); exited {
		return nil
	}
	select {
	case <-w.signal:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// readPidFile returns the pid the jailer wrote for sandboxID, if there is one
// that names a positive pid.
func (r *Runtime) readPidFile(sandboxID string) (domain.MachineRef, bool) {
	b, err := os.ReadFile(r.pidFilePath(sandboxID))
	if err != nil {
		return 0, false
	}
	ref, err := parsePid(b)
	if err != nil {
		return 0, false
	}
	return ref, true
}

// cleanupContext returns ctx without its cancellation, bounded by
// cleanupBudget.
//
// Cleanup must not be skipped because the caller gave up: a create whose
// request context was cancelled has still staged a jail and may have started a
// process, and neither goes away by being ignored. Kept as a function so a test
// can observe the bound without sleeping for it.
func cleanupContext(ctx context.Context) context.Context {
	d, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupBudget)
	_ = cancel // the deadline bounds it; the timer is released when d is done
	return d
}

// cleanupBudget bounds every cleanup that runs on a context the caller may
// already have cancelled: stop.scratch(syscall.Kill) is instantaneous, and the
// only wait it covers is for the kernel to reap a SIGKILL. Thirty seconds is far
// past that, and small enough that a wedged process fails the cleanup instead of
// hanging a daemon shutdown.
const cleanupBudget = 30 * time.Second

// jailerWaitBudgetDuration is jailerWaitBudget as a duration.
func jailerWaitBudgetDuration() time.Duration {
	d, err := time.ParseDuration(jailerWaitBudget)
	if err != nil {
		panic("firecracker: bad jailerWaitBudget: " + err.Error())
	}
	return d
}
