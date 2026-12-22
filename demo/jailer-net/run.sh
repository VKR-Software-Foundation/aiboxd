#!/usr/bin/env bash
# demo/jailer-net/run.sh -- ONE privileged run that proves three things at
# once, on the same booted microVM:
#
#   1. the jailer confines Firecracker in a chroot and drops it to uid 1000
#   2. a per-VM network namespace holds a TAP that Firecracker opens
#   3. the guest reaches that TAP over virtio-net
#
# Run it with sudo, from the repo root:
#
#   sudo bash demo/jailer-net/run.sh
#
# Recommended two-step form (see "build the probe" below):
#
#   # build the probe as yourself first (root's PATH has no go on this host):
#   (cd demo/agent-probe && go build -o /tmp/jailer-net-agent-probe .)
#   sudo bash demo/jailer-net/run.sh
#
# That pre-built binary is reused ONLY if it is newer than every probe source
# and go.mod/go.sum. Touch or edit a source and it is rebuilt (or the run dies
# if root has no go), so the verdict always describes the current source.
#
# Nothing here is safe to run twice concurrently; the cleanup at the top makes
# it safe to run again after a failure.
#
# WHY EVERY PATH LOOKS ODD
#   The jailer chroot()s into <base>/<exec-file-basename>/<id>/root and
#   hardlinks the firecracker binary there. Firecracker then resolves every
#   path in its --config-file relative to that chroot, not to the host. So the
#   JSON says /vmlinux, /rootfs.erofs, /artifact.ext4 and /fc.sock, and the
#   host side of the socat connection is <base>/<exec-file-basename>/<id>/
#   root/fc.sock. Getting this wrong produces "No such file or directory" from
#   a path that plainly exists on the host.
set -u

# ---------------------------------------------------------------------------
# Layout
# ---------------------------------------------------------------------------
# THE ROOT IS DERIVED from this script's own location, not hardcoded, so the
# tree works from any checkout on any disk. A hardcoded root pins the script
# to one path: move the directory and every path below points at a tree that
# no longer exists, and the failure arrives as "No such file or directory"
# from FC/JAILER/KERNEL rather than as "this script was moved". A path
# relative to this file cannot go stale that way.
#
# It is still ABSOLUTE: readlink resolves the script path, and the check
# below inspects /proc/$FC_PID/root against "$ROOT", which is only meaningful
# when it begins with a slash.
ROOT=$(cd -- "$(dirname -- "$(readlink -f -- "${BASH_SOURCE[0]}")")/../.." && pwd)
HOST_ARCH=$(uname -m)
case "$HOST_ARCH" in
  x86_64) FC_ARCH=x86_64; GO_ARCH=amd64 ;;
  aarch64|arm64) FC_ARCH=aarch64; GO_ARCH=arm64 ;;
  *) echo "unsupported host architecture: $HOST_ARCH (supported: x86_64/amd64 and aarch64/arm64)" >&2; exit 1 ;;
esac
FC_VERSION=1.17.0
FC_SERIES=1.17
FC=$ROOT/assets/firecracker-$FC_SERIES/release-v$FC_VERSION-$FC_ARCH/firecracker-v$FC_VERSION-$FC_ARCH
JAILER=$ROOT/assets/firecracker-$FC_SERIES/release-v$FC_VERSION-$FC_ARCH/jailer-v$FC_VERSION-$FC_ARCH
KERNEL=$ROOT/assets/kata/root/opt/kata/share/kata-containers/vmlinux.container
ROOTFS=$ROOT/assets/kata/p1.erofs
ARTIFACT=$ROOT/demo/work/alpine.ext4
PROBE_SRC=$ROOT/demo/agent-probe

SB=jailer-net-demo
JAIL_BASE=${JAIL_BASE:-/var/lib/jailer-net-demo}
# The jailer nests the jail one level deeper than --chroot-base-dir suggests:
# it creates <base>/<exec-file-basename>/<id>/root. Measured, not assumed --
# the first run staged into <base>/<id>/root while the jailer used
# <base>/firecracker-v1.17.0-x86_64/<id>/root, so Firecracker found no /fc.json
# and exited immediately.
JAIL_PARENT=$JAIL_BASE/$(basename "$FC")/$SB
JAIL_ROOT=$JAIL_PARENT/root
NETNS=jn-demo
# IFNAMSIZ is 16 including the NUL, so a TAP name is 15 bytes at most. Longer
# names are silently TRUNCATED by the kernel in some paths and rejected in
# others; keeping it short avoids both.
TAP=tap0
GUEST_MAC=aa:fc:00:00:00:01
HOST_IP=10.0.0.1
GUEST_IP=10.0.0.2
RUN_UID=1000
RUN_GID=1000
# TCP counterpart of the ICMP check: the guest connects to this port on
# $HOST_IP, inside the netns. 18080 is unprivileged so the listener needs no
# capability of its own, and it sits outside the ephemeral range the guest
# picks from. Must match tcpProbePort in demo/agent-probe/guesttcp.go.
PROBE_TCP_PORT=${PROBE_TCP_PORT:-18080}
MEM_MIB=${MEM_MIB:-2048}
while [ $# -gt 0 ]; do
	case "$1" in
	--mem)
		MEM_MIB=${2:?--mem requires a value in MiB}
		shift 2
		;;
	--mem=*)
		MEM_MIB=${1#--mem=}
		shift
		;;
	*)
		printf 'unknown argument: %s\n' "$1" >&2
		exit 2
		;;
	esac
done
case "$MEM_MIB" in
'' | *[!0-9]*)
	printf 'invalid --mem value: %s (expected a positive integer number of MiB)\n' "$MEM_MIB" >&2
	exit 2
	;;
esac
if [ "$MEM_MIB" -eq 0 ]; then
	printf 'invalid --mem value: 0 (expected a positive integer number of MiB)\n' >&2
	exit 2
fi

FAILED=0
STEP=0
declare -a RESULTS=()

say() { printf '\n=== %s\n' "$*"; }

# show_log prints the last 80 lines of a file. Firecracker's serial console and
# its error log share one fd under --no-api, so this is also the boot log.
show_log() {
	local f=$1
	if [ -s "$f" ]; then
		tail -n 80 "$f"
	else
		printf '(empty: %s)\n' "$f"
	fi
}

step() {
	STEP=$((STEP + 1))
	printf '\nSTEP %d: %s\n' "$STEP" "$*"
}

pass() {
	RESULTS+=("PASS  STEP $STEP  $*")
	printf 'PASS: %s\n' "$*"
}

fail() {
	FAILED=1
	RESULTS+=("FAIL  STEP $STEP  $*")
	printf 'FAIL: %s\n' "$*"
}

die() {
	FAILED=1
	RESULTS+=("FAIL  STEP $STEP  $*")
	printf 'FAIL: %s\n' "$*" >&2
	cleanup
	summary
	exit 1
}

summary() {
	printf '\n================ VERDICT ================\n'
	local r
	for r in "${RESULTS[@]}"; do printf '%s\n' "$r"; done
	printf '=========================================\n'
	if [ "$FAILED" -eq 0 ]; then
		printf 'ALL CHECKS PASSED\n'
	else
		printf 'SOME CHECKS FAILED\n'
	fi
}

# ---------------------------------------------------------------------------
# Teardown -- safe to call when nothing was ever created
# ---------------------------------------------------------------------------
FC_PID=
# PID of the guest-facing TCP listener started in the netns before the probe.
# Empty means "not started"; cleanup must be able to say it is gone either way.
TCP_LISTENER_PID=
cleanup() {
	local pids pid
	# The TCP listener lives in the netns, so deleting the netns below would
	# take it down indirectly -- but only after the device is gone, and never
	# on the paths that die before the netns exists. Kill it explicitly and
	# first, so the probe's last connection cannot be answered by a dying
	# process during teardown.
	if [ -n "${TCP_LISTENER_PID:-}" ]; then
		kill "$TCP_LISTENER_PID" 2>/dev/null || true
		for _ in $(seq 1 20); do
			kill -0 "$TCP_LISTENER_PID" 2>/dev/null || break
			sleep 0.1
		done
		TCP_LISTENER_PID=
	fi
	# Anything the netns itself started (a listener whose pid we lost) is
	# reaped here. Matched on the port, which appears in every candidate
	# listener's argv; filtered against our own pid so the pgrep cannot match
	# this script or its own subshell.
	pids=$(pgrep -f "TCP-LISTEN:$PROBE_TCP_PORT|nc -l $HOST_IP $PROBE_TCP_PORT" 2>/dev/null || true)
	for pid in $pids; do
		[ "$pid" = "$$" ] && continue
		kill "$pid" 2>/dev/null || true
	done

	# Match on the firecracker exec path, which the jailer passes through to
	# the cloned binary's argv. `pgrep -f jailer-net-demo` would also match
	# this script (its own path contains the directory name), so every match
	# below is filtered against our own pid tree.
	pids=$(pgrep -f "exec-file $FC" 2>/dev/null || true)
	for pid in $pids; do kill "$pid" 2>/dev/null || true; done

	# $FC_PID may come from the jailer's pid file rather than from the
	# pgrep above, and the exec-path match is not guaranteed to cover it, so
	# kill it explicitly and give it a moment to die.
	if [ -n "${FC_PID:-}" ] && [ "$FC_PID" != "$$" ] &&
		kill -0 "$FC_PID" 2>/dev/null; then
		kill "$FC_PID" 2>/dev/null || true
		for _ in $(seq 1 20); do
			kill -0 "$FC_PID" 2>/dev/null || break
			sleep 0.1
		done
	fi
	if [ -n "${JAILER_PID:-}" ]; then kill "$JAILER_PID" 2>/dev/null || true; fi

	sleep 1

	ip netns del "$NETNS" 2>/dev/null || true
	# Deleting the netns destroys its TAP. Only chase a host-visible TAP if
	# one somehow leaked into the root namespace.
	ip link del "$TAP" 2>/dev/null || true

	# The chroot tree is owned by uid 1000 once the jailer has run, so a plain
	# rm -rf as root works. Keep the base dir itself.
	rm -rf "$JAIL_PARENT" 2>/dev/null || true
	rmdir "$JAIL_BASE/$(basename "$FC")" 2>/dev/null || true
	rm -f /tmp/fc-jailer-net.sock 2>/dev/null || true
}

trap 'FAILED=1; cleanup; summary; exit 130' INT TERM
# EXIT covers an unexpected exit or shell error that skips die/cleanup. One
# comment block only: aiboxd/**.go cite this file by line number.
trap 'rc=$?; cleanup; exit $rc' EXIT

# tcplisten_start brings up the TCP counterpart of the ICMP check: something
# listening on $HOST_IP:$PROBE_TCP_PORT inside the netns. The guest connects to
# it, which proves guest-initiated traffic reaches the host TAP and comes back
# without needing CAP_NET_RAW in the container (ICMP needs it; TCP does not).
#
# It must be listening BEFORE the probe runs, or the guest's connect is refused
# for a scheduling reason rather than a network one.
#
# The binary is discovered, not assumed: this host has socat and no nc at all.
# `socat ... fork` accepts any number of connections; every candidate the probe
# tries therefore finds the port open, so a refused connect is real evidence and
# not an artifact of a one-shot listener having already exited.
TCP_LISTENER_KIND=
tcplisten_start() {
	local bin
	if [ -n "${TCP_LISTEN_BIN:-}" ]; then
		bin=$TCP_LISTEN_BIN
	else
		bin=$(command -v socat || command -v nc || command -v ncat || true)
	fi
	[ -n "$bin" ] || return 1
	TCP_LISTENER_KIND=$(basename "$bin")
	# The listener MUST be backgrounded. Started in the foreground it never
	# returns, so the caller blocks before the probe and the run looks like a
	# probe/guest failure. TCP_LISTENER_PID is captured here, immediately after
	# the `&`, because only here is `$!` the listener and not the caller's last
	# command. The caller's `>log 2>&1` redirect is inherited by the child, so
	# the listener's diagnostics still land in tcp-listener.log.
	case "$TCP_LISTENER_KIND" in
	socat)
		# fork: one handler per connection, so several attempts all succeed.
		ip netns exec "$NETNS" socat -u \
			"TCP-LISTEN:$PROBE_TCP_PORT,bind=$HOST_IP,reuseaddr,fork" \
			/dev/null &
		;;
	ncat)
		ip netns exec "$NETNS" ncat -l "$HOST_IP" "$PROBE_TCP_PORT" --keep-open --exec /bin/cat &
		;;
	*)
		# BusyBox nc and openbsd nc both take `-l <ip> <port>` positionally.
		ip netns exec "$NETNS" nc -l "$HOST_IP" "$PROBE_TCP_PORT" &
		;;
	esac
	TCP_LISTENER_PID=$!
	[ -n "$TCP_LISTENER_PID" ] || return 1
}

# tcplisten_sockets counts listening TCP sockets on the port inside the netns.
# A live pid is not proof of a bound listener: any of these tools stays alive
# after a failed bind, and a failed bind is exactly what turns STEP6 into a
# false failure. Confirmed with the kernel's own socket table.
tcplisten_sockets() {
	local n
	n=$(ip netns exec "$NETNS" ss -lntH "sport = :$PROBE_TCP_PORT" 2>/dev/null | grep -c LISTEN || true)
	printf '%s\n' "${n:-0}"
}

# ---------------------------------------------------------------------------
# Preflight -- fail fast, before anything is created
# ---------------------------------------------------------------------------
step "preflight: root, /dev/kvm, netns support, sources"

[ "$(id -u)" -eq 0 ] || die "must run as root: sudo bash $0"

for f in "$FC" "$JAILER" "$KERNEL" "$ROOTFS" "$ARTIFACT"; do
	[ -e "$f" ] || die "missing source: $f"
done
[ -x "$FC" ] || die "not executable: $FC"
[ -x "$JAILER" ] || die "not executable: $JAILER"
pass "all five sources present (fc, jailer, kernel, erofs rootfs, alpine.ext4)"

# Firecracker opens /dev/kvm O_RDWR. Under a chroot the jailer creates the
# node inside the jail itself (jailer::env::mknod_and_own_dev), so the only
# prerequisite is that the HOST node exists and is writable by uid 1000 --
# the uid Firecracker will be running as.
if [ ! -e /dev/kvm ]; then
	die "/dev/kvm absent: enable KVM, Firecracker cannot boot here"
fi
if [ ! -w /dev/kvm ]; then
	die "/dev/kvm not writable by root; check the kvm group and ACLs"
fi
pass "/dev/kvm present and writable"

# A TAP needs /dev/net/tun. Without it the jails boot with no NIC and every
# network check below fails for the wrong reason.
[ -e /dev/net/tun ] || die "/dev/net/tun absent: load the tun module (modprobe tun)"
pass "/dev/net/tun present"

ip netns add "${NETNS}-probe" 2>/dev/null ||
	die "cannot create a network namespace (ip netns add failed); is the netns module available?"
ip netns del "${NETNS}-probe" 2>/dev/null || true
pass "network namespaces usable"

# STEP5 pings the guest from inside the netns, so the host needs a ping binary.
# Without it the check fails for a reason that has nothing to do with the VM.
command -v ping >/dev/null 2>&1 ||
	die "ping not found on the host: install iputils (STEP5 pings the guest from the netns)"
pass "ping available for the STEP5 host-side check"

# STEP6 has a TCP half as well as the ICMP one: the guest connects to a
# listener this script starts inside the netns. Without a listener binary that
# half cannot run, and the ICMP half is the only evidence -- say so now rather
# than let the probe report a refused connection that means nothing.
TCP_LISTEN_BIN_FOUND=$(command -v socat || command -v nc || command -v ncat || true)
[ -n "$TCP_LISTEN_BIN_FOUND" ] ||
	die "no listener binary for the STEP6 TCP check: install socat or netcat"
# The listener is verified with the kernel's socket table, not with the pid:
# ss must exist or "is it listening" has no trustworthy answer.
command -v ss >/dev/null 2>&1 ||
	die "ss not found: needed to verify the STEP6 TCP listener actually bound"
pass "STEP6 TCP listener binary available: $TCP_LISTEN_BIN_FOUND (verified with ss)"

# The artifact is an ext4 with a dirty journal (mkfs -d then chmod): the guest
# recovery is fine, but mounting it read-write on the host would be a race.
# Only the copy below touches it, read-only.
pass "host uid $RUN_UID/gid $RUN_GID will own the jailed process"
pass "guest memory requested: ${MEM_MIB} MiB"

# ---------------------------------------------------------------------------
# Idempotent cleanup of a previous run
# ---------------------------------------------------------------------------
step "cleanup of any previous run"

cleanup
pass "previous sandbox, netns, TAP and chroot tree removed"

# ---------------------------------------------------------------------------
# STEP: stage the chroot
# ---------------------------------------------------------------------------
step "building the chroot tree at $JAIL_ROOT"

# The jailer creates <base>/<exec-file-basename>/<id>/root itself and hardlinks
# the firecracker binary into it. Everything else Firecracker opens must
# already be there: kernel, rootfs, container artifact, config, socket dir.
mkdir -p "$JAIL_ROOT"
pass "created $JAIL_ROOT"

# cp --reflink=always makes the ~196 MiB of guest images metadata-only CoW
# copies. Verified: a reflink inside /var/home btrfs allocated 190464 blocks
# instead of the full 97517568 bytes. But reflink only works within one btrfs
# filesystem, and /var/lib lives in the SAME device as /var/home with a
# different subvolume -- whether that specific pair is permitted is NOT
# verified (it needs root to write under /var/lib to test). So the fallback
# is real and is reported per file rather than assumed away.
copy_into_jail() {
	local src=$1 dst=$2
	if cp --reflink=always -f "$src" "$dst" 2>/dev/null; then
		echo "   reflink: $src"
	else
		echo "   full copy: $src (reflink refused; ~$(($(stat -Lc%s "$src") / 1048576)) MiB written)"
		cp -f "$src" "$dst" || die "cp $src -> $dst failed"
	fi
	[ -s "$dst" ] || die "copy produced an empty file: $dst"
	[ ! -L "$dst" ] || die "copy left a symlink at $dst; the chroot needs a real file"
}

# KERNEL: vmlinux.container is a SYMLINK into the kata root/ tree. cp follows
# it, which is what we want -- the chroot needs a real file, not a dangling
# link to a host path that does not exist inside the jail.
copy_into_jail "$KERNEL" "$JAIL_ROOT/vmlinux"
copy_into_jail "$ROOTFS" "$JAIL_ROOT/rootfs.erofs"
copy_into_jail "$ARTIFACT" "$JAIL_ROOT/artifact.ext4"
pass "kernel, guest rootfs and container artifact copied into the chroot"

# 0444 for the two read-only images (the boot args say ro), 0644 for the
# artifact because the guest may need to write its ext4 journal.
chmod 0444 "$JAIL_ROOT/vmlinux" "$JAIL_ROOT/rootfs.erofs"
chmod 0644 "$JAIL_ROOT/artifact.ext4"
# Firecracker runs as uid 1000 after the jailer drops privileges, so the
# images and the serial log must be writable/readable by that uid.
touch "$JAIL_ROOT/serial.log"
chown "$RUN_UID:$RUN_GID" "$JAIL_ROOT/serial.log"
# Firecracker opens vdb read-write as $RUN_UID inside the jail, so the artifact
# must be owned by that uid -- root:root 0644 cannot be opened for writing.
chown "$RUN_UID:$RUN_GID" "$JAIL_ROOT/artifact.ext4"
pass "image modes set readable by uid $RUN_UID; serial.log and artifact.ext4 owned by uid $RUN_UID"

# ---------------------------------------------------------------------------
# STEP: write the config -- every path relative to the chroot root
# ---------------------------------------------------------------------------
step "writing fc.json with chroot-relative paths"

CFG=$JAIL_ROOT/fc.json
cat > "$CFG" <<JSON
{
  "boot-source": {
    "kernel_image_path": "/vmlinux",
    "boot_args": "console=ttyS0 root=/dev/vda ro rootfstype=erofs init=/sbin/init agent.log_vport=1025 agent.log=debug panic=1"
  },
  "drives": [
    {
      "drive_id": "vda",
      "path_on_host": "/rootfs.erofs",
      "is_root_device": true,
      "is_read_only": true
    },
    {
      "drive_id": "vdb",
      "path_on_host": "/artifact.ext4",
      "is_root_device": false,
      "is_read_only": false
    }
  ],
  "machine-config": {
    "vcpu_count": 2,
    "mem_size_mib": $MEM_MIB
  },
  "network-interfaces": [
    {
      "iface_id": "eth0",
      "host_dev_name": "$TAP",
      "guest_mac": "$GUEST_MAC"
    }
  ],
  "vsock": {
    "guest_cid": 3,
    "uds_path": "/fc.sock"
  },
  "serial": {
    "serial_out_path": "/serial.log"
  }
}
JSON
[ -s "$CFG" ] || die "failed to write $CFG"

# uds_path is chroot-relative: Firecracker binds /fc.sock INSIDE the chroot,
# so the socket the host can dial is $JAIL_ROOT/fc.sock. This is the single
# most confusing path in the whole setup and it is stated explicitly here so
# it is never guessed at again.
UDS_HOST=$JAIL_ROOT/fc.sock
# serial_out_path is also chroot-relative and, like the socket, lands inside
# the jail -- so the guest boot log is readable from the host at this path.
# Writing it explicitly is better than relying on inherited stdout surviving
# the jailer's setsid/nohup, which is what the earlier no-jailer demo did.
SERIAL_LOG=$JAIL_ROOT/serial.log
python3 - "$CFG" <<'PY' || die "fc.json failed JSON validation"
import json, sys
with open(sys.argv[1]) as f:
    cfg = json.load(f)
assert cfg["vsock"]["uds_path"] == "/fc.sock", cfg["vsock"]
assert cfg["drives"][0]["path_on_host"] == "/rootfs.erofs", cfg["drives"][0]
assert cfg["network-interfaces"][0]["host_dev_name"] == "tap0", cfg["network-interfaces"]
print("fc.json parses and all paths are chroot-relative")
PY
pass "fc.json written and validated (mem ${MEM_MIB} MiB); host-side vsock socket will be $UDS_HOST"

# ---------------------------------------------------------------------------
# STEP: network namespace + TAP
# ---------------------------------------------------------------------------
step "creating netns $NETNS and TAP $TAP"

ip netns add "$NETNS" || die "ip netns add $NETNS failed"
pass "netns $NETNS created"

# tap0 lives INSIDE the netns. Firecracker does not create it -- it opens an
# existing device by name, resolved in the namespace the jailer setns'd it
# into. If this TAP is missing from the netns Firecracker fails with
# "Failed to open tap device" and the guest boots with no NIC.
# The jailer drops Firecracker to $RUN_UID before exec, and TUNSETIFF needs
# CAP_NET_ADMIN -- which uid 1000 does not have. The kernel grants an
# unprivileged attach when the device's owner uid matches the caller's euid,
# so the TAP must be created owned by $RUN_UID. Without this, Firecracker dies
# with "Open tap device failed: ... Operation not permitted (os error 1)".
ip netns exec "$NETNS" ip tuntap add "$TAP" mode tap user "$RUN_UID" ||
	die "ip tuntap add $TAP in netns failed (is /dev/net/tun available?)"
ip netns exec "$NETNS" ip addr add "$HOST_IP/30" dev "$TAP" ||
	die "ip addr add $HOST_IP/30 failed"
ip netns exec "$NETNS" ip link set "$TAP" up || die "ip link set $TAP up failed"
ip netns exec "$NETNS" ip link set lo up || true
pass "TAP $TAP created in netns with $HOST_IP/30"

# STEP 1 of the deliverables, checked immediately so a wrong netns is caught
# before a VM ever starts.
#
# DO NOT "fix" this back into an operstate check. `ip -br addr` reports the
# OPERATIONAL state, and a TAP with no process attached to its tun fd has no
# carrier, so the kernel reports DOWN/NO-CARRIER even though the link was set
# administratively up on purpose. This check runs before Firecracker exists,
# so an operstate assertion fails on every host. What is assertable here is
# the administrative flag list in `ip -o link show` (UP inside <...>) plus the
# address. Carrier is Firecracker's job, settled by STEP5/6.
TAP_LINK=$(ip netns exec "$NETNS" ip -o link show dev "$TAP")
TAP_ADDR=$(ip netns exec "$NETNS" ip -o -4 addr show dev "$TAP")
say "TAP $TAP raw state in netns $NETNS:"
printf '%s\n' "$TAP_LINK"
printf '%s\n' "$TAP_ADDR"
TAP_FLAGS=${TAP_LINK#*<}
TAP_FLAGS=${TAP_FLAGS%%>*}
case ",$TAP_FLAGS," in
*",UP,"*) ;;
*) die "STEP1: $TAP flags do not include UP (flags: '$TAP_FLAGS')" ;;
esac
case "$TAP_ADDR" in
*"$HOST_IP/30"*) ;;
*) die "STEP1: $TAP is administratively UP but has no $HOST_IP/30 address" ;;
esac
pass "STEP1: $TAP present with $HOST_IP/30 and administratively UP (carrier arrives when Firecracker attaches)"

# ---------------------------------------------------------------------------
# STEP: boot under the jailer
# ---------------------------------------------------------------------------
step "building the probe and booting Firecracker under the jailer"

PROBE=/tmp/jailer-net-agent-probe

# probe_inputs_fresh_binary reports 0 only when $PROBE is a regular executable
# and STRICTLY NEWER than every input that can change its behaviour. Existence
# alone is not sufficient: a binary left behind by an earlier run, or one built
# before the source was edited, would make the verdict below describe code that
# was never compiled -- the run would print ALL CHECKS PASSED for a probe the
# source no longer produces.
#
# The inputs are the probe's Go sources and its module files. directory mtimes
# are deliberately not consulted: adding a file changes the directory, but a
# file's mtime is the thing that changes when the file is edited. A modified
# go.mod/go.sum changes the build, so both are inputs.
#
# -nt is the comparison, but it is not spelled as a bare `-nt` in the condition:
# the loop names the decision and the caller reports which input won.
probe_inputs_fresh_binary() {
	[ -f "$PROBE" ] || return 1
	[ -x "$PROBE" ] || return 1
	local input
	for input in "$PROBE_SRC"/*.go "$PROBE_SRC"/go.mod "$PROBE_SRC"/go.sum; do
		# A missing go.mod/go.sum means the source tree is incomplete; that
		# is not a freshness question and is handled by the caller.
		[ -e "$input" ] || continue
		[ "$PROBE" -nt "$input" ] || return 1
	done
	return 0
}

# probe_rebuild_reason prints the first input that is not older than $PROBE, so
# the log says why a rebuild happened instead of just that one did.
probe_rebuild_reason() {
	local input
	if [ ! -f "$PROBE" ]; then
		printf 'no probe at %s' "$PROBE"
		return 0
	fi
	if [ ! -x "$PROBE" ]; then
		printf '%s is not executable' "$PROBE"
		return 0
	fi
	for input in "$PROBE_SRC"/*.go "$PROBE_SRC"/go.mod "$PROBE_SRC"/go.sum; do
		[ -e "$input" ] || continue
		if [ ! "$PROBE" -nt "$input" ]; then
			printf '%s is not older than the probe (input: %s)' "$PROBE" "$input"
			return 0
		fi
	done
	printf 'no input is newer than the probe (nothing to report)'
}

if [ -d "$PROBE_SRC" ] && probe_inputs_fresh_binary; then
	# sudo resets PATH to secure_path, which has no go on this host, so a
	# pre-built probe is the reliable path: build as yourself, run as root.
	# It is only accepted because it is newer than every input, so it does
	# correspond to the source above.
	pass "using pre-built probe at $PROBE (newer than every source in $PROBE_SRC)"
elif [ -d "$PROBE_SRC" ]; then
	# A stale, absent or unusable binary forces a build. There is no path from
	# here to running $PROBE without building it: the only way past this branch
	# is a successful go build, and a failure dies below.
	if [ -e "$PROBE" ]; then
		say "not reusing $PROBE: $(probe_rebuild_reason)"
	fi
	GO=$(command -v go 2>/dev/null || true)
	if [ -z "$GO" ]; then
		# PATH failed (sudo's secure_path drops user toolchains): try common
		# install roots. Order is convention, not preference.
		for CAND in \
			/usr/local/go/bin/go \
			$HOME/go/bin/go \
			/opt/homebrew/bin/go \
			/home/linuxbrew/.linuxbrew/bin/go \
			/usr/lib/go/bin/go \
			/usr/bin/go; do
			if [ -x "$CAND" ]; then
				GO=$CAND
				break
			fi
		done
	fi
	[ -n "$GO" ] || die "go not found on root's PATH (sudo secure_path omits user toolchains). Pre-build the probe as yourself:
    cd $PROBE_SRC && go build -o /tmp/jailer-net-agent-probe .
  then re-run this script."
	(
		cd "$PROBE_SRC" &&
			CGO_ENABLED=0 GOOS=linux GOARCH=$GO_ARCH "$GO" build -o "$PROBE" .
	) || die "go build of the probe failed in $PROBE_SRC (go=$GO)"
	[ -x "$PROBE" ] || die "probe did not build at $PROBE"
	pass "probe built at $PROBE with $GO"
else
	die "probe sources missing at $PROBE_SRC"
fi

# Belt and braces: whatever produced $PROBE, refuse to run it unless it is
# provably newer than the source. The reuse branch above already established
# this; re-checking here closes the gap where a build silently wrote an older
# file (a clock jump, a restore from cache) and makes the guarantee local to
# the point of use rather than an invariant of control flow.
probe_inputs_fresh_binary ||
	die "probe at $PROBE is not newer than its source ($(probe_rebuild_reason)); refusing to run it, because the verdict would describe code that was not compiled"

# --netns makes the jailer setns(2) into the namespace BEFORE it chroots and
# execs, so the Firecracker process is born inside $NETNS and finds tap0
# there. That ordering is the whole trick; passing the netns to Firecracker
# itself is not possible.
#
# The arguments after `--` are handed to firecracker verbatim and MUST be
# chroot-relative for the same reason the JSON is.
#
# --no-api: Firecracker does not open an API socket, so there is nothing to
# configure after boot and the vsock UDS is the only host surface. This is
# the whole point of using --config-file.
#
# Note the jailer does NOT bind-mount device nodes; it creates /dev/kvm,
# /dev/net/tun, /dev/urandom and /dev/userfaultfd itself inside the jail
# (jailer::env::Env::mknod_and_own_dev). So no --bind-dev style prerequisite
# exists; the host nodes only need to be present for the jailer to clone.
setsid nohup "$JAILER" \
	--id "$SB" \
	--exec-file "$FC" \
	--uid "$RUN_UID" \
	--gid "$RUN_GID" \
	--chroot-base-dir "$JAIL_BASE" \
	--netns "/var/run/netns/$NETNS" \
	--resource-limit no-file=4096 \
	-- \
	--config-file /fc.json \
	--no-api \
	>"$JAIL_ROOT/fc-stderr.log" 2>&1 </dev/null &
JAILER_PID=$!

# The jailer re-execs, so the pid we have is short-lived. Poll for the socket
# it leaves behind rather than for the pid.
for _ in $(seq 1 100); do
	[ -S "$UDS_HOST" ] && break
	sleep 0.1
done

# STEP 2: find the jailed Firecracker and prove it is confined.
#
# PID DISCOVERY. The jailer writes the authoritative pid of the process it
# exec'd to <chroot-root>/<exec-file-basename>.pid, so that file is the first
# source. Do NOT trust `pgrep -f -- "--config-file /fc.json"` on its own: the
# jailer's own argv carries every post-`--` argument, so that pattern also
# matches the jailer parent. The fallback below therefore only accepts a
# candidate whose *root* exposes /fc.json, which is exactly what distinguishes
# the chrooted child from the parent.
PIDFILE=$JAIL_ROOT/$(basename "$FC").pid
FC_PID=""
if [ -s "$PIDFILE" ]; then
	CAND=""
	read -r CAND <"$PIDFILE" || true
	if [ -n "$CAND" ] && kill -0 "$CAND" 2>/dev/null; then
		FC_PID=$CAND
		pass "STEP2: pid $FC_PID taken from the jailer's pid file $PIDFILE"
	fi
fi

if [ -z "$FC_PID" ]; then
	PIDS_RAW=$(pgrep -f -- "--config-file /fc.json" 2>/dev/null || true)
	for CAND in $PIDS_RAW; do
		if [ -e "/proc/$CAND/root/fc.json" ]; then
			FC_PID=$CAND
			break
		fi
	done
	if [ -z "$FC_PID" ]; then
		say "pgrep -f -- \"--config-file /fc.json\" returned:"
		printf '%s\n' "${PIDS_RAW:-(no output)}"
		say "jailer stderr:"
		show_log "$JAIL_ROOT/fc-stderr.log"
		die "STEP2: could not identify the jailed Firecracker pid: pid file $PIDFILE was missing, empty or stale, and no candidate from pgrep -f -- \"--config-file /fc.json\" exposes /fc.json through its root"
	fi
	pass "STEP2: pid $FC_PID selected from pgrep because $PIDFILE was unusable"
fi

# The jail's own stderr is inside the chroot: the jailer redirects nothing, so
# check the host-side log first if boot fails below.
pass "STEP2: Firecracker running as pid $FC_PID"

# CONFINEMENT. These checks are functional on purpose. `readlink /proc/<pid>/
# root` is a path string whose value depends on mount-namespace visibility, so
# it is printed for the record only and never asserted; what actually matters
# is whether the host tree is reachable through that process's root.
ROOT_LINK=$(readlink "/proc/$FC_PID/root" 2>/dev/null || true)
say "informational only, not asserted: readlink /proc/$FC_PID/root = '$ROOT_LINK'"

# 1. The jail's config is reachable as /fc.json through the process root.
if [ -e "/proc/$FC_PID/root/fc.json" ]; then
	pass "STEP2: /fc.json is visible through /proc/$FC_PID/root (process is chrooted into the jail)"
else
	fail "STEP2: /fc.json is NOT visible through /proc/$FC_PID/root"
fi

# 2. The host repo tree is NOT reachable through the same root.
if [ ! -e "/proc/$FC_PID/root$ROOT" ]; then
	pass "STEP2: host tree $ROOT is not visible through /proc/$FC_PID/root"
else
	fail "STEP2: host tree $ROOT is still reachable through /proc/$FC_PID/root"
fi

# 3. The uid was dropped to the configured run uid.
FC_UID=$(ps -o uid= -p "$FC_PID" 2>/dev/null || true)
FC_UID=${FC_UID//[[:space:]]/}
if [ "$FC_UID" = "$RUN_UID" ]; then
	pass "STEP2: Firecracker dropped to uid $FC_UID"
else
	fail "STEP2: Firecracker uid is '$FC_UID', expected $RUN_UID"
fi

# 4. The process has its own mount namespace. --netns only joins a network
#    namespace, so this pins down that the chroot is backed by a distinct
#    mount namespace rather than a plain chroot in ours.
FC_MNTNS=$(readlink "/proc/$FC_PID/ns/mnt" 2>/dev/null || true)
SELF_MNTNS=$(readlink "/proc/self/ns/mnt" 2>/dev/null || true)
if [ -n "$FC_MNTNS" ] && [ "$FC_MNTNS" != "$SELF_MNTNS" ]; then
	pass "STEP2: Firecracker has its own mount namespace ($FC_MNTNS vs script's $SELF_MNTNS)"
else
	fail "STEP2: Firecracker mount namespace '$FC_MNTNS' does not differ from the script's '$SELF_MNTNS'"
fi

# Device nodes the jailer fabricated, visible only through the jail root.
for dev in kvm net/tun; do
	if [ -e "$JAIL_ROOT/dev/$dev" ]; then
		pass "STEP2: jailer created /dev/$dev inside the chroot"
	else
		say "note: /dev/$dev not found under $JAIL_ROOT/dev"
	fi
done

[ -S "$UDS_HOST" ] || {
	show_log "$JAIL_ROOT/fc-stderr.log"
	die "vsock socket never appeared at $UDS_HOST"
}
pass "vsock socket present at $UDS_HOST"

# Confirm the TAP really has a peer: Firecracker holding the tap device open
# is what makes the link carry traffic at all.
#
# DO NOT assert on the literal token "UP" in `ip -br link` output. That word
# sits in the flag list unconditionally once the link is administratively up
# (we set it up ourselves before boot), so matching it proves nothing about
# Firecracker -- and "LOWER_UP" matches it as a substring anyway, which is how
# such a check looks right while being unable to fail. Carrier is the signal
# that matters: LOWER_UP is set only while some process holds the tun fd, so
# its presence is what actually demonstrates Firecracker attached to the NIC.
#
# Non-fatal on purpose: the STEP5/6 pings are the real proof the link carries
# traffic, and continuing past a missing carrier yields more diagnostics than
# aborting here.
TAP_LINK_AFTER=$(ip netns exec "$NETNS" ip -o link show dev "$TAP" 2>/dev/null || true)
TAP_FLAGS_AFTER=${TAP_LINK_AFTER#*<}
TAP_FLAGS_AFTER=${TAP_FLAGS_AFTER%%>*}
case ",$TAP_FLAGS_AFTER," in
*",LOWER_UP,"*) pass "STEP1b: $TAP carrier is up (LOWER_UP set); Firecracker holds the tap fd" ;;
*) fail "STEP1b: $TAP has no carrier (flags: '$TAP_FLAGS_AFTER') — no process holds the tap fd; Firecracker may not have attached to the NIC" ;;
esac

# Post-boot confirmation of the address only. The operstate is printed for the
# record but NOT asserted: a TAP keeps reporting DOWN/NO-CARRIER until a process
# holds its tun fd, and whether the guest really carries traffic is what the
# STEP5/6 pings settle. A lost address, on the other hand, is fatal here.
TAP_ADDR_AFTER=$(ip netns exec "$NETNS" ip -o -4 addr show dev "$TAP" 2>/dev/null || true)
say "TAP $TAP state in netns $NETNS after Firecracker boot:"
ip netns exec "$NETNS" ip -br addr show dev "$TAP" || true
printf '%s\n' "$TAP_ADDR_AFTER"
case "$TAP_ADDR_AFTER" in
*"$HOST_IP/30"*) pass "STEP1: $TAP retained $HOST_IP/30 after Firecracker boot" ;;
*) die "STEP1: $TAP lost its address after boot" ;;
esac

# ---------------------------------------------------------------------------
# STEP: wait for the guest
# ---------------------------------------------------------------------------
step "waiting for the guest to reach kata-containers.target"

# TWO findings, and BOTH are required; either one alone leaves this a permanent
# false negative.
#
# (1) Firecracker writes the guest serial console to one of two places depending
# on how the serial device is wired: /serial.log inside the jail (config
# "serial": {"serial_out_path": "/serial.log"}), or Firecracker's own stderr,
# which the script redirects to $JAIL_ROOT/fc-stderr.log. Observed on this host:
# with the config above, serial.log stayed 0 bytes for an entire successful boot
# while the full console appeared in fc-stderr.log. Both are therefore scanned;
# neither is assumed.
#
# (2) THE MARKER IS NOT PRESENT IN THE RAW BYTES. systemd colours the unit name
# on the console, so the line is emitted as
#     Reached target ESC[0;1;39mkata-containers.target ESC[0m - Kata Containers Agent Target.
# (ESC = 0x1b). The literal substring "Reached target kata-containers.target"
# simply does not exist in the log, so a plain `in` test can never match — this
# is why a run that plainly reached the target still reported "guest never became
# ready". The log must be stripped of ANSI CSI sequences before matching.
# Third occurrence of this same class of bug: a correct-looking matcher over
# text that the producer never writes verbatim.
GUEST_LOG=""
wait_guest() {
	local deadline=$((SECONDS + 90)) f
	while [ "$SECONDS" -lt "$deadline" ]; do
		for f in "$SERIAL_LOG" "$JAIL_ROOT/fc-stderr.log"; do
			if [ -f "$f" ] &&
				python3 -c '
import re, sys
try: d = open(sys.argv[1], "rb").read().decode("utf-8", "replace")
except FileNotFoundError: sys.exit(1)
d = re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", d)
sys.exit(0 if "Reached target kata-containers.target" in d else 1)
' "$f"; then
				GUEST_LOG=$f
				return 0
			fi
		done
		sleep 0.5
	done
	return 1
}

WAIT_START=$SECONDS
if wait_guest; then
	pass "guest reached kata-containers.target after $((SECONDS - WAIT_START))s (console log: $GUEST_LOG)"
else
	say "tail of $SERIAL_LOG:"
	show_log "$SERIAL_LOG"
	say "tail of $JAIL_ROOT/fc-stderr.log:"
	show_log "$JAIL_ROOT/fc-stderr.log"
	die "guest never became ready in 90s (mem ${MEM_MIB} MiB)"
fi

# ---------------------------------------------------------------------------
# STEP: the agent, over vsock, through the chroot socket
# ---------------------------------------------------------------------------
step "Check + ExecProcess over the vsock socket (probe)"

# STEP 3 is inside the probe: it dials $UDS_HOST and issues Check. `-net` then
# makes it push UpdateInterface/UpdateRoutes, run the guest interface dump
# (STEP 4) and probe $HOST_IP from inside the guest twice over: ICMP (STEP 6,
# needs CAP_NET_RAW in the container) and TCP (STEP 6b, needs nothing beyond an
# ordinary socket). Both are reported on their own line and neither can mask
# the other.
#
# The TCP listener MUST be listening before the probe starts: a guest connect
# that is refused because nobody bound the port yet is indistinguishable, in
# the probe's log, from a guest that cannot reach the host at all. Its state is
# therefore confirmed with `ss` and reported -- "started" is not "listening".
TCP_LISTENER_PID=
if ! tcplisten_start >"$JAIL_ROOT/tcp-listener.log" 2>&1; then
	say "tcp listener failed to start; log:"
	show_log "$JAIL_ROOT/tcp-listener.log"
	die "STEP6b: could not start the guest-facing TCP listener on $HOST_IP:$PROBE_TCP_PORT"
fi
# tcplisten_start backgrounds the listener and sets TCP_LISTENER_PID itself; the
# function runs in this shell, so the value is already here. Do not reassign it
# from a bare `$!` -- after the call that describes the function's own command.
TCP_LISTEN_UP=0
for _ in $(seq 1 50); do
	if [ "$(tcplisten_sockets)" -gt 0 ]; then
		TCP_LISTEN_UP=1
		break
	fi
	kill -0 "$TCP_LISTENER_PID" 2>/dev/null || break
	sleep 0.1
done
if [ "$TCP_LISTEN_UP" -eq 1 ]; then
	pass "STEP6b: TCP listener ($TCP_LISTENER_KIND) listening on $HOST_IP:$PROBE_TCP_PORT in netns $NETNS"
else
	say "tcp listener never bound; log:"
	show_log "$JAIL_ROOT/tcp-listener.log"
	die "STEP6b: the guest-facing TCP listener ($TCP_LISTENER_KIND, pid ${TCP_LISTENER_PID:-none}) never bound $HOST_IP:$PROBE_TCP_PORT in netns $NETNS; a guest connect would be refused for the wrong reason, so the probe result could not be trusted"
fi

PROBE_OUT=$(mktemp)
if timeout 180 "$PROBE" -uds "$UDS_HOST" -net -guest-mac "$GUEST_MAC" >"$PROBE_OUT" 2>&1; then
	PROBE_RC=0
else
	PROBE_RC=$?
fi
say "probe output:"
show_log "$PROBE_OUT"

# The listener has served its purpose the moment the probe returns. Take it
# down here so the teardown path is not the only thing that ever stops it: a
# run that dies later must not leave a bound port behind. cleanup() also owns
# it, so a die() before this point still tears it down.
if [ -n "$TCP_LISTENER_PID" ]; then
	kill "$TCP_LISTENER_PID" 2>/dev/null || true
	for _ in $(seq 1 20); do
		kill -0 "$TCP_LISTENER_PID" 2>/dev/null || break
		sleep 0.1
	done
	if kill -0 "$TCP_LISTENER_PID" 2>/dev/null; then
		fail "STEP6b: TCP listener $TCP_LISTENER_PID survived SIGTERM"
	else
		say "tcp listener $TCP_LISTENER_PID stopped after the probe"
	fi
	TCP_LISTENER_PID=
fi

# The guest's eth0 address exists only after the probe's UpdateInterface
# push, so the host-side ping must follow the probe. Pinging before it made
# STEP5 fail on a perfectly working system: the guest had no address yet.
step "host reachability to $GUEST_IP"

# A /30 has exactly two usable addresses: .1 on the TAP, .2 in the guest.
# Nothing else can exist, so an ARP entry for .2 can only be the guest.
HOST_PING=$(ip netns exec "$NETNS" ping -c 2 -W 2 "$GUEST_IP" 2>&1 || true)
printf '%s\n' "$HOST_PING"
if printf '%s' "$HOST_PING" | grep -q " 0% packet loss"; then
	pass "STEP5: host ping from netns to $GUEST_IP succeeded"
else
	fail "STEP5: host ping from netns to $GUEST_IP failed (guest NIC may not be up yet)"
fi

if [ "$PROBE_RC" -eq 0 ]; then
	pass "STEP3: Check returned SERVING over $UDS_HOST"
	# STEP4 is informational. The guest address is only PASSed when the probe
	# actually observed it in the guest's ip output. When the probe could not
	# observe it at all it emits the NOTE line, and that is a note, not a
	# failure: an ICMP reply cannot come from an interface without an address
	# and a route, so STEP5 and STEP6 are the authoritative network checks.
	# A probe that ran the dump, saw text, and still could not find the address
	# is contradictory, and that case still FAILs.
	if grep -q "M5 OK: guest eth0 carries $GUEST_IP/30" "$PROBE_OUT"; then
		pass "STEP4: guest eth0 has $GUEST_IP/30"
	elif grep -q "M5 NOTE: guest address not observable from ip output" "$PROBE_OUT"; then
		say "note: STEP4: guest address not observable from the guest's ip output; informational only — STEP5 (host->guest) and STEP6 (guest->host) are the authoritative checks"
	else
		fail "STEP4: guest eth0 address not confirmed and no NOTE emitted; the probe saw ip output that contradicts $GUEST_IP/30"
	fi
	if grep -q "M5 OK: guest reaches $HOST_IP$" "$PROBE_OUT"; then
		pass "STEP6: guest reaches $HOST_IP (icmp)"
	else
		fail "STEP6: guest could not reach $HOST_IP over ICMP"
	fi
	# STEP6b is a separate verdict on purpose: ICMP needs CAP_NET_RAW in the
	# container and TCP does not, so one failing while the other succeeds is
	# information about the container's capability set, not about the network.
	# Either one succeeding is enough to prove the guest reaches the host TAP.
	if grep -q "M5 OK: guest reaches $HOST_IP (tcp $PROBE_TCP_PORT)" "$PROBE_OUT"; then
		pass "STEP6b: guest reaches $HOST_IP (tcp $PROBE_TCP_PORT)"
	elif grep -q "M5 SKIP: guest has no nc" "$PROBE_OUT"; then
		say "note: STEP6b: guest has no nc, so the TCP check could not run; STEP6 (icmp) stays authoritative"
	else
		fail "STEP6b: guest could not reach $HOST_IP (tcp $PROBE_TCP_PORT)"
	fi
else
	fail "STEP3: probe failed (rc=$PROBE_RC); see output above"
fi
rm -f "$PROBE_OUT"

# ---------------------------------------------------------------------------
# Teardown and verdict
# ---------------------------------------------------------------------------
step "teardown"

cleanup
pass "sandbox, netns and TAP removed"

summary
[ "$FAILED" -eq 0 ] || exit 1
exit 0
