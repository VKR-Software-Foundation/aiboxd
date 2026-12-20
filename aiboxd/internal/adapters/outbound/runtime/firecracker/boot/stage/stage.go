package stage

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/domain/sandbox/ports"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Stage copies the boot artifacts into the jail the way run.sh:361-392 does:
// the config's paths are chroot-relative, so a file that is not in the jail does
// not exist at boot. Copies are reflinks where the filesystem allows it and full
// copies otherwise — the demo reports which, and so does this.
func Stage(cfg config.Config, spec ports.BootSpec) error {
	jail := cfg.JailRoot(spec.SandboxID)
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
		{src: spec.KernelPath, dst: filepath.Join(jail, strings.TrimPrefix(cfg.KernelArg, "/")), mode: 0o444},
		{src: spec.RootFSPath, dst: filepath.Join(jail, strings.TrimPrefix(cfg.RootFSArg, "/")), mode: 0o444},
	}
	// serial.log is created before the VMM starts, the way run.sh:391 touches
	// it, so a missing serial_out_path is never the thing that fails a boot.
	serialPath := cfg.SerialLogPath(spec.SandboxID)
	if err := truncateForRun(serialPath); err != nil {
		return fmt.Errorf("firecracker: create console log %s: %w", serialPath, err)
	}
	if spec.WritablePath != "" {
		// 0644 because the guest may need to write its ext4 journal, and the
		// VMM opens it read-write as RunUID (run.sh:384,389-391).
		staged = append(staged, stagedFile{
			src:       spec.WritablePath,
			dst:       filepath.Join(jail, strings.TrimPrefix(cfg.WritableArg, "/")),
			mode:      0o644,
			vmmWrites: true,
		})
	}
	for _, s := range staged {
		if err := StageOne(s.src, s.dst, s.mode); err != nil {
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
		if err := cfg.Chown(s.dst, int(cfg.RunUID), int(cfg.RunGID)); err != nil {
			return fmt.Errorf("firecracker: give %s to the VMM user %d:%d: %w "+
				"(the VMM opens this drive read-write as RunUID, so it must own it; "+
				"run.sh:393-395)", s.dst, cfg.RunUID, cfg.RunGID, err)
		}
	}
	return nil
}

// StageOne links or copies src to dst and applies mode.
func StageOne(src, dst string, mode os.FileMode) error {
	if err := LinkOrCopy(src, dst); err != nil {
		return fmt.Errorf("firecracker: stage %s into the jail: %w", src, err)
	}
	if err := os.Chmod(dst, mode); err != nil {
		return fmt.Errorf("firecracker: set mode on %s: %w", dst, err)
	}
	return nil
}

// LinkOrCopy is the demo's copy_into_jail (run.sh:361-371): a reflink when the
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
func LinkOrCopy(src, dst string) error {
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

// truncateForRun creates path if absent and empties it, so a run starts with a
// log that only contains what this run wrote.
func truncateForRun(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}
