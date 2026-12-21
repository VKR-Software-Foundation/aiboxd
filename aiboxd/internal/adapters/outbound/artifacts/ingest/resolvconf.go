package ingest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// The container's resolver file, relative to the assembled rootfs.
//
// THE DEFECT THIS FILE EXISTS FOR: the resolvers reached the kata agent and
// stopped there. agentgrpc.CreateSandboxRequest.Dns (built in
// payload_sandbox.go's CreateSandboxRequest) makes kata 4.4.0 write
// /run/kata-containers/sandbox/resolv.conf and bind-mount it onto the GUEST's
// /etc/resolv.conf in the AGENT's mount namespace. rustjail's init_rootfs
// privatises '/' and binds only spec.Root.Path plus spec.mounts, and containerSpec
// (payload_spec.go) declares /proc /sys /dev /dev/pts /dev/shm /dev/mqueue and
// nothing else. The container therefore read its own image's file — and
// alpine:3.20 ships NONE, verified against
// alpine-minirootfs-3.20.10-x86_64.tar.gz, which has no etc/resolv.conf member
// and no symlink to one. That is `wget: bad address`.
//
// So the file is written HERE, into the tree that becomes the cached artifact and
// then every sandbox's vdb. This is deterministic and does not depend on kata's
// gated bind mount: setup_guest_dns returns Ok(()) without writing when the GUEST
// rootfs lacks the file (network.rs: `fs::metadata(dst)` / `is_err`), which is a
// silent success — the second of the two failure modes.
const resolvconfRelPath = "etc/resolv.conf"

// resolvconfMode is 0644: libc and every unprivileged process in the image read
// it, so it must be world-readable, and nothing needs to execute it.
const resolvconfMode os.FileMode = 0o644

// WriteResolvConf writes resolvers into tree's /etc/resolv.conf as one
// `nameserver <addr>` line each, in the caller's order.
//
// An EMPTY list writes NOTHING and touches nothing. Writing an empty file would
// SHADOW a valid image file with one that names no server — a sandbox that looks
// provisioned and resolves nothing. Leaving the image alone is the honest answer,
// and the composition root already refuses an empty list at startup
// (backend_dns.go: dnsServerList is an error when nothing usable remains), so the
// real backend cannot reach this with zero resolvers.
//
// The order is the caller's and is not sorted or de-duplicated: resolv.conf is
// tried front to back, and dnsValue exists specifically to keep the operator's
// fallback order intact.
//
// A SYMLINK AT THE PATH IS REPLACED, NOT FOLLOWED. An image may ship
// /etc/resolv.conf as a link (an Alpine derivative pointing at
// /run/systemd/resolve/stub-resolv.conf is the realistic case). Following it
// would:
//
//   - create the TARGET, leaving the container's /etc/resolv.conf a symlink to a
//     path that only exists while systemd-resolved runs — in the guest, dangling,
//     which is "bad address" again; and
//   - write outside the path the image intended to describe.
//
// Neither is acceptable, so the link is unlinked first. Unlinkat removes the
// LINK, never the target, which is why this is safe for a link pointing
// anywhere. A symlink in a PARENT component (for example /etc itself) is
// refused outright: following it would place the file outside the staging
// tree. The final open uses O_NOFOLLOW and the mode and owner are set through
// the opened descriptor, so no check-then-open race can follow a link.
//
// The file's mode is exactly resolvconfMode regardless of what the image shipped
// or left behind, and it is chowned to 0:0: the rootfs is root-owned, and a file
// owned by the image's user could be rewritten from inside the container to
// point subsequent execs at an arbitrary resolver.
func WriteResolvConf(tree string, resolvers []string) error {
	if len(resolvers) == 0 {
		return nil
	}

	dirRel := filepath.Dir(resolvconfRelPath)
	dirFd, err := openDirPath(tree, dirRel, true)
	if err != nil {
		return fmt.Errorf("create %s's directory: %w", resolvconfRelPath, err)
	}
	defer syscall.Close(dirFd)

	fd, err := openResolvconfAt(dirFd, filepath.Base(resolvconfRelPath))
	if err != nil {
		return fmt.Errorf("create %s: %w", resolvconfRelPath, err)
	}
	f := os.NewFile(uintptr(fd), resolvconfRelPath)
	if _, werr := f.WriteString(resolvconfBody(resolvers)); werr != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", resolvconfRelPath, werr)
	}
	// O_CREATE honours umask, so the mode is set explicitly on the open
	// descriptor. This is also what normalises a file the image shipped at a
	// different mode.
	if err := f.Chmod(resolvconfMode); err != nil {
		f.Close()
		return fmt.Errorf("chmod %s to %04o: %w", resolvconfRelPath, resolvconfMode, err)
	}
	// Root, unconditionally: the file decides the sandbox's resolver, so the
	// container's own user must not be able to rewrite it.
	if err := f.Chown(0, 0); err != nil {
		f.Close()
		return fmt.Errorf("chown %s to 0:0: %w", resolvconfRelPath, err)
	}
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("close %s: %w", resolvconfRelPath, cerr)
	}
	return nil
}

// resolvconfBody is the file's text: one `nameserver <addr>` line per resolver,
// in order, newline-terminated.
//
// It writes NO `options` line. The only candidate value would be
// `options edns0 trust-ad`, and it is NOT written because:
//
//   - edns0 is a transport capability of the resolver, not something the sandbox
//     knows; forcing it can make a plain forwarder reject queries it would
//     otherwise answer, and the addresses here are operator-supplied and
//     arbitrary.
//   - trust-ad tells libc to BELIEVE the AD bit, which is a validation claim this
//     deployment does not verify.
//
// The defaults the resolver shipped with are the right baseline; this file exists
// to name servers, not to tune the resolver. If an operator needs options, that
// is their image's file to write.
func resolvconfBody(resolvers []string) string {
	var b strings.Builder
	for _, r := range resolvers {
		b.WriteString("nameserver ")
		b.WriteString(r)
		b.WriteString("\n")
	}
	return b.String()
}
