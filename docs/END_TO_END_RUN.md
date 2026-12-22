# An end-to-end run on a live host

This document records a real, successful run of the `aiboxd` daemon on a live
host, from a health check through booting a Firecracker microVM, running
commands inside it, moving files into it, reaching the internet from it, and
tearing it down. Every command below was typed into an ordinary shell and
answered by the installed `-backend=real` daemon; every result shown is the
result that came back. Nothing here is simulated. If you are new to the project,
follow along from the top: the sequence is written so that an operator who has
never seen this repository can reproduce it and recognise success at each step.
For installation and startup, read [OPERATIONS](OPERATIONS.md); for the full,
host-specific gate suite behind the project's claims, read
[VERIFICATION](VERIFICATION.md).

## Table of Contents

* [Before you start](#before-you-start)
  * [The access model](#the-access-model)
  * [What must already be true](#what-must-already-be-true)
* [The sequence](#the-sequence)
  * [0. Baseline: aiboxd status](#0-baseline-aiboxd-status)
  * [1. Boot a VM: aiboxd create](#1-boot-a-vm-aiboxd-create)
  * [2. Confirm and inspect: list and get](#2-confirm-and-inspect-list-and-get)
  * [3. Run inside the guest: aiboxd exec](#3-run-inside-the-guest-aiboxd-exec)
  * [4. File transfer: the fs group](#4-file-transfer-the-fs-group)
  * [5. Network egress](#5-network-egress)
  * [6. Tear down: aiboxd stop](#6-tear-down-aiboxd-stop)
  * [7. Resume: aiboxd start](#7-resume-aiboxd-start)
  * [8. Final stop](#8-final-stop)
* [What this proves](#what-this-proves)
* [Limitations and follow-ups](#limitations-and-follow-ups)
* [The same surface from an SDK](#the-same-surface-from-an-sdk)

## Before you start

### The access model

The daemon speaks an HTTP API guarded by a single bearer token. It writes that
token to a file readable only by the `aiboxd` group — mode `0640`, owner
`root:aiboxd` — so any user in that group can read the token, and reading the
token grants full access to the daemon API. That is the same trust model as the
`docker` group: membership is effectively root-equivalent, because the API
creates and drives root-privileged sandboxes. Add only trusted users.

Because of that model you add yourself to the group **once**:

```sh
sudo usermod -aG aiboxd "$USER"
```

After that, every client verb — `status`, `create`, `exec`, `fs`, `stop`,
`start`, and the rest — runs **as yourself, with no `sudo`**. The client
auto-discovers the config and the token file, so there is nothing to export and
nothing to paste.

The transcript below wraps some commands in `sg aiboxd -c '…'`. That was only
because the operator's running shell had started *before* the group was added,
and an existing shell does not pick up a new group. After a fresh login the
wrapper is unnecessary and you should not copy it. Run the verbs directly:

```sh
aiboxd status
```

If a command complains it cannot read the token, log out and back in (or open a
new terminal) so the session sees the group; do not reach for `sudo`.

### What must already be true

This run assumes the daemon is installed and running as a systemd unit in
`-backend=real` mode. It was performed on a single x86_64 host with KVM,
systemd 262, cgroup v2 unified, nftables 1.1.6, a read-only `/usr` (rpm-ostree)
and SELinux enforcing. None of those details are special to the sequence, but
they are the environment it was proven in.

Before step 0, three things are true: the binary and unit are installed, the
service is running, and the VM assets (kernel, Kata rootfs, jailer and
Firecracker) are present. [OPERATIONS](OPERATIONS.md) covers installing the
daemon and provisioning those assets. If you need to prove a host before
trusting it with real work, run the full gate suite in
[VERIFICATION](VERIFICATION.md) first; this document is the shorter, hands-on
walkthrough, not the acceptance suite.

## The sequence

Each step below is one command (or a small group), what it does, and what a
correct run looks like. If a "what you should see" block does not match, stop
and fix that step before continuing — later steps depend on it.

| # | command | purpose |
|---|---|---|
| 0 | `aiboxd status` | confirm the daemon is healthy before touching it |
| 1 | `aiboxd create -image alpine:3.20` | pull the image, boot a microVM, register a session |
| 2 | `aiboxd list`, `aiboxd get <id>` | confirm the sandbox exists and inspect its record |
| 3 | `aiboxd exec <id> -- …` | run a command inside the guest |
| 4 | `aiboxd fs mkdir` / `fs write` / `fs read` | move files between host and guest |
| 5 | `aiboxd exec <id> -- …` (network) | prove the guest reaches the internet |
| 6 | `aiboxd stop <id>` | halt the VM and remove its network and jail |
| 7 | `aiboxd start <id>` | resume the sandbox on a fresh session epoch |
| 8 | `aiboxd stop <id>` | leave the host clean |

### 0. Baseline: aiboxd status

```sh
aiboxd status
```

`status` is a read-only health check: it probes the daemon without changing
anything. Treat it as the gate for the whole run. If any line is not healthy,
nothing downstream will work, and you should fix the daemon before continuing.

**What you should see.** The unit is both `active` and `enabled`; the backend is
`real`; the listener is `127.0.0.1:8081 accepting`; the token is reported
`present, readable`; and the assets check reports `ok`. Those five facts — a
running, enabled, real-backend daemon with a reachable listener, a token this
user can read, and complete assets — are exactly the preconditions the remaining
steps need.

### 1. Boot a VM: aiboxd create

```sh
aiboxd create -image alpine:3.20
```

This is the substantial step. The daemon pulls the OCI image, materialises a
rootfs from it, boots a Firecracker microVM inside a jail, sets up a dedicated
network namespace and NAT for it, and registers a new session. All of that work
happens in the daemon, not in the CLI.

**What you should see.** The sandbox id is printed alone on its own line, then a
summary line:

```
sb-HNAHEGS2IOZLKXT7
created sb-HNAHEGS2IOZLKXT7: session=sess_sb-HNAHEGS2IOZLKXT7 status=running image=alpine:3.20
```

The id on its own line is deliberate: it makes `create` scriptable, so you can
capture the handle directly and use it in later commands.

```sh
id=$(aiboxd create -image alpine:3.20)
```

The summary line confirms the state is `running` and names the session the
daemon registered. Record the id — every later step takes it.

### 2. Confirm and inspect: list and get

```sh
aiboxd list
aiboxd get sb-HNAHEGS2IOZLKXT7
```

`list` reads the daemon's own state, which is the point: the sandbox lives in
the daemon, not in the CLI, so it survives across separate CLI invocations. A
new terminal, a new shell, a re-run — they all see the same sandbox because the
daemon holds it. `get` shows a single record in full.

**What you should see.** In `list`, the sandbox appears with status `running`.
In `get`, the record reports `running`, `PERSISTENT false`, and the session
`sess_sb-HNAHEGS2IOZLKXT7`. Note the `PERSISTENT false` now: it explains the
behaviour in step 7, where `/work` is gone after a resume.

### 3. Run inside the guest: aiboxd exec

```sh
aiboxd exec sb-HNAHEGS2IOZLKXT7 -- /bin/sh -c "uname -a; id; cat /etc/alpine-release; nproc; df -h /"
```

Everything after `--` runs **inside the microVM**, not on the host. This is the
heart of the matter: the command executes against the guest's own kernel and
rootfs, and its output is streamed back.

**What you should see.** The guest kernel is `6.18.62 x86_64` — a different
kernel from the host. `id` reports `uid=0(root)` inside the guest. The Alpine
release is `3.20.10`, matching the `alpine:3.20` image you asked for. `nproc`
is `1`, the default single vCPU. `df -h /` shows the rootfs on a 54.7 MB virtio
disk. This is real hardware isolation: you are root on a machine that exists
only as a Firecracker guest, backed by its own virtual CPU and virtual disk.

### 4. File transfer: the fs group

The `fs` verbs are the host-to-guest file channel. Underneath, they drive the
same filesystem routes the SDK exposes as `Sandbox.fs.writeFile` and
`readFile`, so what you practise here is what an SDK client does.

```sh
aiboxd fs mkdir sb-HNAHEGS2IOZLKXT7 /work/data -cwd /
aiboxd fs write sb-HNAHEGS2IOZLKXT7 /work/data/upload.txt -cwd / -source /tmp/upload.txt
aiboxd fs read sb-HNAHEGS2IOZLKXT7 /work/data/upload.txt -cwd /
```

`mkdir` creates a directory in the guest; `write` copies a host file into the
guest at the named path, reading the bytes from `-source`; `read` streams the
guest file's bytes back to stdout. The `-cwd /` argument anchors all three at
the guest root so the paths are unambiguous.

**What you should see.** The directory is created, the write reports 32 bytes
written, and the read returns those same 32 bytes back, identical to the source.
The staged host file for this run was at `/tmp/upload.txt`.

To prove the two channels agree — that `fs` and the guest's own disk are one and
the same — read the file with a command *inside* the guest:

```sh
aiboxd exec sb-HNAHEGS2IOZLKXT7 -- /bin/sh -c "ls -l /work/data; cat /work/data/upload.txt; md5sum /work/data/upload.txt"
```

**What you should see.** `ls -l` shows the same 32-byte file at the same path,
`cat` prints the same content, and `md5sum` reports
`588cd24d30ef7224a2f4a0812d1892a3`. The file `fs write` delivered is the file
`exec` can see on the guest's filesystem.

### 5. Network egress

```sh
aiboxd exec sb-HNAHEGS2IOZLKXT7 -- /bin/sh -c "wget -qO- https://httpbin.org/ip; ip -4 addr show eth0"
```

This proves the sandbox reaches the internet through the daemon's NAT, and shows
the address it does so from on both sides.

**What you should see.** `httpbin` reports an `origin` of `203.0.113.7` — the
host's public IP, which is what masquerade presents to the outside world. Inside
the guest, `eth0` holds `10.86.116.106/30`, its own private `/30` segment. The
two facts together say the guest has no public address of its own; it goes out
through the host, on a small private segment dedicated to this sandbox.

### 6. Tear down: aiboxd stop

```sh
aiboxd stop sb-HNAHEGS2IOZLKXT7
```

`stop` halts the VM and removes the pieces the daemon built for it: the network
namespace, the nft rules, and the jail directory. It exits 0 and confirms on
stderr.

**What you should see.** Exit status 0 and a confirmation reporting
`status=stopped`. Verify the host is clean: there is no network namespace left
for the sandbox, nftables holds only the empty base chains, and the jail
directory is empty. If any of those linger, the teardown did not complete and
you should investigate before trusting the next sandbox's isolation. This run
was performed at commit `e65ec3a`; teardown removes the masquerade rule by the
handle nft reports, so on an older build a rule that stays behind may be the
known behaviour of that build rather than a regression here.

### 7. Resume: aiboxd start

```sh
aiboxd start sb-HNAHEGS2IOZLKXT7
```

`stop` is not terminal. `start` resumes the same sandbox, but on a new session
epoch — a fresh boot, not a thaw.

**What you should see.** The new session id is `sess_sb-HNAHEGS2IOZLKXT7_2`: the
epoch has advanced from `_1` to `_2`. A command inside the guest answers
normally, for example:

```sh
aiboxd exec sb-HNAHEGS2IOZLKXT7 -- /bin/sh -c "echo alive"
```

prints `alive`.

**One thing will be missing, and it is expected.** The `/work` directory you
created in step 4 is gone. This sandbox is ephemeral — its record says
`PERSISTENT false` — so its writable disk is discarded on stop, and a resume
boots a fresh disk. Only sandboxes created with `persistent: true` retain their
files across a stop. Do not treat a missing file after resume as data loss or a
bug; it is the documented semantics of an ephemeral sandbox.

### 8. Final stop

```sh
aiboxd stop sb-HNAHEGS2IOZLKXT7
```

Stop it once more to leave the host as you found it.

**What you should see.** Exit status 0, `status=stopped`, no network namespace,
and no leftover nft rules. The host is clean.

## What this proves

| Aspect | Evidence |
|---|---|
| Real VM isolation | guest kernel 6.18.62 distinct from the host; `uid=0` inside; 1 vCPU; virtio disk |
| Image handling | Alpine 3.20.10 booted from `alpine:3.20` |
| Guest exec | `uname`/`id`/`cat`/`md5sum`/`wget` all exit 0 inside the VM |
| File channel | 32-byte round-trip via `fs` equals the bytes `exec cat` sees inside the guest |
| Networking | guest egress reaches the host's public IP; private `/30` on `eth0` |
| Clean teardown | handle-based nft delete works; no netns/jail/rule leaks |
| No-sudo UX | every verb ran as the user via group membership, not root |

## Limitations and follow-ups

**There is no CLI verb to delete a stopped sandbox record.** `stop` halts the
sandbox and frees its resources, but the sandbox's record stays behind as an
inert, stopped entry. Old stopped records therefore accumulate in `list`. This is
a known gap, not a leak — no resources are held by a stopped record — but it
makes the list noisy over time. A delete verb is the natural follow-up.

**Ephemeral disks are the default, and they surprise people.** An ephemeral
sandbox (`PERSISTENT false`) discards its writable disk on stop. If you need
files to survive a stop, create the sandbox with `persistent: true`; otherwise
expect `/work` and anything else you wrote to be gone after `start`. This is the
behaviour that step 7 demonstrates, and it is worth internalising before you
rely on a sandbox for anything that needs to outlive a stop.

## The same surface from an SDK

Every verb above talks to the same API that the `@vercel/sandbox` SDK drives.
The CLI is one client of that surface; the SDK is another, and both exercise the
same create, exec, filesystem, stop and resume routes. For the SDK-level proof —
the real, unmodified SDK driving a live daemon and the file round-trip seen from
an agent loop — read [VERIFICATION](VERIFICATION.md) and the
[demo agent loop](../demo/agent-loop/README.md).
