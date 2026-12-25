package config

import (
	"path/filepath"
	"strings"
)

// The jail layout: the three levels the jailer creates and every path this
// adapter resolves. They live in their own file, not in config.go, because the
// per-file line cap counts production files, and one layout definition that
// every caller shares is worth more than a second copy beside each user.
//
// THE LEVEL NAMES ARE DEFINED ONCE, HERE. JailRootName is the one definition of
// the level under the sandbox directory that the jailer chroots into. Every
// chroot-relative path — JailRoot, PidFilePath, VsockPath, SerialLogPath,
// ConsoleLogBase — and the copy-back's read of the staged writable drive go
// through it, so a layout change is one edit here instead of a silent split
// between two hard-coded "root" literals.
//
// That split was a real hazard, not a tidy-up: the copy-back reads the staged
// drive from inside the jail, and a wrong level there is a MISSING source, which
// the copy-back treats as success. The guest's writes would then have been
// dropped on every clean stop with every test green.
// boot/tests/copyback_layout_test.go closes it: it boots the real staging and
// requires Stop to publish exactly the path `Config.JailRoot` names.

// SandboxDir is <chroot-base>/<exec-basename>/<id>, the jail parent the jailer
// creates and the level that holds the staged tree, the pid file and the
// xattrs the jailer sets (run.sh's `JAIL_PARENT`/`JAIL_ROOT` layout).
func (c Config) SandboxDir(sandboxID string) string {
	return filepath.Join(c.ChrootBase, c.ExecBase(), sandboxID)
}

// JailRootName is the level under the sandbox directory that the jailer chroots
// into: the last component of run.sh's `JAIL_ROOT`, <jail-parent>/root. It is the
// single definition of that name; see the note at the top of this file.
const JailRootName = "root"

// JailRoot is the chroot root: everything Firecracker opens is relative to it
// (run.sh's "WHY EVERY PATH LOOKS ODD" note).
func (c Config) JailRoot(sandboxID string) string {
	return filepath.Join(c.SandboxDir(sandboxID), JailRootName)
}

// JailRootIn is the chroot root of a sandbox directory the caller already holds
// (<sandbox-dir>/<JailRootName>).
//
// It exists for the callers that have the DIRECTORY and not an id: Stop reads
// Machine.JailDir, which is the sandbox directory the boot staged, and joining
// that with the jail-root level is exactly what the copy-back needs to find the
// staged writable drive. It goes through JailRootName for the same reason
// JailRoot does — one definition of the layout, so the copy-back cannot read a
// level the jailer never chrooted into (which would be a missing source, and a
// missing source is success, so the guest's writes would be dropped silently).
func JailRootIn(sandboxDir string) string {
	return filepath.Join(sandboxDir, JailRootName)
}

// PidFilePath is <chroot-root>/<exec-file-basename>.pid (README constraint 1,
// run.sh's `PIDFILE`).
func (c Config) PidFilePath(sandboxID string) string {
	return filepath.Join(c.JailRoot(sandboxID), c.ExecBase()+".pid")
}

// VsockPath is the HOST-side socket. The config's uds_path is chroot-relative,
// so the dialable path is the jail root joined with it (run.sh's `UDS_HOST`).
func (c Config) VsockPath(sandboxID string) string {
	return filepath.Join(c.JailRoot(sandboxID), strings.TrimPrefix(DefaultVsockArg, "/"))
}
