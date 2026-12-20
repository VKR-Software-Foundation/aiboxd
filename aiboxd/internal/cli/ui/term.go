package cliui

import "golang.org/x/sys/unix"

// IsTerminal reports whether fd is a terminal, by asking the kernel for the
// fd's terminal attributes.
//
// It is a TCGETS ioctl and not a character-device check: /dev/null is a
// character device and a pty master is not what a program's stdout usually is,
// so "looks like a terminal by mode" would colour output that runs into a file.
// golang.org/x/sys is already an indirect requirement of this module (go.mod,
// pulled in by containerd), so this import adds no require; golang.org/x/term
// is NOT added, because it holds nothing this one call needs.
//
// The errno is intentionally discarded: every failure (ENOTTY on a pipe, EBADF
// on a closed fd, EINVAL on a fd that cannot answer) means the same thing to a
// caller deciding whether to paint — resolve it to "not a terminal", the quiet
// answer. Only Linux is targeted (the module already takes syscall.Flock
// elsewhere), so there is no fallback file to keep in step.
func IsTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TCGETS)
	return err == nil
}
