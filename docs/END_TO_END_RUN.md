# An end-to-end run on a live host

This document walks through the `aiboxd` daemon on a live host, from a health
check through booting a Firecracker microVM, running commands inside it, moving
files into it, reaching the internet from it, tearing it down, and removing its
record. Every command below is an ordinary shell command answered by the
installed `-backend=real` daemon; nothing here is simulated. It describes the
build at commit `9ab23eb` on the `public` branch.

Values that differ from run to run (the sandbox id, the session ids, the
addresses the host and guest report) appear as `<...>` placeholders.
Substitute whatever your own run prints. If you are new to the project, follow
along from the top: the sequence is written so that an operator who has never
seen this repository can reproduce it and recognise success at each step.

**One worked example.** The concrete values quoted throughout are from a single
run on this build: sandbox `sb-OYEOIFEW55B7ARRM`, session
`sess_sb-OYEOIFEW55B7ARRM` (`sess_sb-OYEOIFEW55B7ARRM_2` after the resume in
step 7), and a second sandbox `sb-WUEUKI2KW7XMYJ3F`, session
`sess_sb-WUEUKI2KW7XMYJ3F`, for steps 10 to 12; host public address
`203.0.113.7` and the guest's `/30` address. Those ids, both addresses, and
the `ls -l` timestamp in step 4 are yours to substitute; do not expect another
run to produce them. The guest kernel `6.18.62`, Alpine `3.20.10`, one vCPU, a
54.7 MB rootfs on `/dev/vdb`, and `uid=0(root) gid=0(root)` are properties of
the assets this build pins, so expect them on any host.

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
  * [9. Remove the record: delete](#9-remove-the-record-delete)
  * [10. Environment at create](#10-environment-at-create)
  * [11. Delete refusal: running sandbox](#11-delete-refusal-running-sandbox)
  * [12. The server-side 409 gate](#12-the-server-side-409-gate)
* [What this proves](#what-this-proves)
* [Limitations and follow-ups](#limitations-and-follow-ups)
* [The same surface from an SDK](#the-same-surface-from-an-sdk)
* [Ports and environment](#ports-and-environment)

## Before you start

### The access model

The daemon speaks an HTTP API guarded by a single bearer token. It writes that
token to a file readable only by the `aiboxd` group (mode `0640`, owner
`root:aiboxd`), so any user in that group can read the token, and reading the
token grants full access to the daemon API. That is the same trust model as the
`docker` group: membership is effectively root-equivalent, because the API
creates and drives root-privileged sandboxes. Add only trusted users.

Because of that model you add yourself to the group **once**:

```sh
sudo usermod -aG aiboxd "$USER"
```

After that, every client verb (`status`, `create`, `exec`, `fs`, `stop`,
`start`, and the rest) runs **as yourself, with no `sudo`**. The client
auto-discovers the config and the token file, so there is nothing to export and
nothing to paste.

An existing shell does not pick up a group added after it started, so if your
shell predates the `usermod`, open a new login shell before continuing. After a
fresh login run the verbs directly:

```sh
aiboxd status
```

If a command complains it cannot read the token, log out and back in (or open a
new terminal) so the session sees the group; do not reach for `sudo`.

### What must already be true

This walkthrough assumes the daemon is installed and running as a systemd unit
in `-backend=real` mode. If an existing install is on the other backend,
switching it is `aiboxd install -backend real`, run as root: it rewrites the
existing `config.toml`'s backend line in place (and inserts `firewall-backend`
if that key is absent) and leaves every other setting alone. The sequence is
written for a single x86_64 host with KVM, systemd,
cgroup v2 unified, `iptables`, a read-only `/usr` (rpm-ostree) and SELinux
enforcing; none of those details are special to the sequence, but they are the
environment it is written for.

Before step 0, three things are true: the binary and unit are installed, the
service is running, and the VM assets (kernel, Kata rootfs, jailer and
Firecracker) are present. [OPERATIONS](OPERATIONS.md) covers installing the
daemon, provisioning those assets and switching the backend. If you need to
prove a host before trusting it with real work, run the full gate suite in
[VERIFICATION](VERIFICATION.md) first; this document is the shorter, hands-on
walkthrough, not the acceptance suite.

## The sequence

Each step below is one command (or a small group), what it does, and what a
correct run looks like. If a "what you should see" block does not match, stop
and fix that step before continuing; later steps depend on it.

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
| 9 | `aiboxd delete <id>` (or `curl -X DELETE …/v2/sandboxes/<id>`) | remove the record and purge its artifacts |
| 10 | `aiboxd create -image alpine:3.20 -env KEY=VALUE …`, `aiboxd exec` | set environment at create and see it inside the guest |
| 11 | `aiboxd delete <id>` (no `-force`), then `aiboxd delete <id> -force` | refuse a running sandbox, then delete it with `-force` |
| 12 | `curl -X DELETE …/v2/sandboxes/<id>` (no opt-in, then `?force=true`) | prove the daemon enforces the same running-delete gate |

### 0. Baseline: aiboxd status

```sh
aiboxd status
```

`status` is a read-only health check: it probes the daemon without changing
anything. Treat it as the gate for the whole run. If any line is not healthy,
nothing downstream will work, and you should fix the daemon before continuing.

**What you should see.** The unit is both `active` and `enabled`; the backend is
`real`; the listener is `127.0.0.1:8081 accepting`; the token is reported
`present, readable`; and the assets check reports `ok`. Those five facts (a
running, enabled, real-backend daemon with a reachable listener, a token this
user can read, and complete assets) are exactly the preconditions the remaining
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
<sandbox-id>
created <sandbox-id>: session=sess_<sandbox-id> status=running image=alpine:3.20
```

The id on its own line is deliberate: it makes `create` scriptable, so you can
capture the handle directly and use it in later commands.

```sh
id=$(aiboxd create -image alpine:3.20)
```

The summary line confirms the state is `running` and names the session the
daemon registered. Record the id: every later step takes it.

### 2. Confirm and inspect: list and get

```sh
aiboxd list
aiboxd get <sandbox-id>
```

`list` reads the daemon's own state, which is the point: the sandbox lives in
the daemon, not in the CLI, so it survives across separate CLI invocations. A
new terminal, a new shell, a re-run: they all see the same sandbox because the
daemon holds it. `get` shows a single record in full.

**What you should see.** In `list`, the sandbox appears with status `running`.
In `get`, the record reports `running`, `PERSISTENT false`, and the session
`sess_<sandbox-id>`. Note the `PERSISTENT false`: that field answers a different
question from durability across `stop` and `start`. A sandbox carries no
per-sandbox persistence setting, so the daemon always reports `false` and
refuses a create body that asks for `persistent: true` with
`400 unsupported_parameter`. The writable disk is preserved across a stop and
resumed by `start` regardless of that field, as step 7 shows.

### 3. Run inside the guest: aiboxd exec

```sh
aiboxd exec <sandbox-id> -- /bin/sh -c "uname -a; id; cat /etc/alpine-release; nproc; df -h /"
```

Everything after `--` runs **inside the microVM**, not on the host. This is the
heart of the matter: the command executes against the guest's own kernel and
rootfs, and its output is streamed back.

**What you should see.** The guest kernel is `6.18.62 x86_64`, the kernel this
build pins and a different kernel from the host. `id` reports
`uid=0(root) gid=0(root)` inside the guest. `/etc/alpine-release` prints
`3.20.10`, the point release the `alpine:3.20` image pulled. `nproc` is `1`, the
default single vCPU. `df -h /` shows the rootfs on its own virtio disk,
`/dev/vdb`, 54.7 MB. Those numbers follow from the pinned assets, not from the
run, so expect them on any host. This is real hardware isolation: you
are root on a machine that exists only as a Firecracker guest, backed by its
own virtual CPU and virtual disk.

### 4. File transfer: the fs group

The `fs` verbs are the host-to-guest file channel. Underneath, they drive the
same filesystem routes the SDK exposes as `Sandbox.fs.writeFile` and
`readFile`, so what you practise here is what an SDK client does.

Stage a file with a known content first, so that the size and digest below are
reproducible:

```sh
printf 'aiboxd end-to-end file round-trip\n' > /tmp/upload.txt
```

```sh
aiboxd fs mkdir <sandbox-id> /work/data -cwd /
aiboxd fs write <sandbox-id> /work/data/upload.txt -cwd / -source /tmp/upload.txt
aiboxd fs read <sandbox-id> /work/data/upload.txt -cwd /
```

`mkdir` creates a directory in the guest; `write` copies a host file into the
guest at the named path, reading the bytes from `-source`; `read` streams the
guest file's bytes back to stdout. The `-cwd /` argument anchors all three at
the guest root so the paths are unambiguous.

The exact byte count and digest that follow belong to the content shown above,
so a reader who uploads a different file will see a different size and hash;
that is expected, not a failure of the file channel.

**What you should see.** The directory is created, the write reports
`wrote /work/data/upload.txt to <sandbox-id> (34 bytes)`, and the read returns
those same bytes back, identical to the source you staged. The 34 is right: the
content above is 33 characters plus the newline `printf` appends.

To prove the two channels agree (that `fs` and the guest's own disk are one and
the same), read the file with a command *inside* the guest:

```sh
aiboxd exec <sandbox-id> -- /bin/sh -c "ls -l /work/data; cat /work/data/upload.txt; md5sum /work/data/upload.txt"
```

**What you should see.** `ls -l` shows the same file at the same path and the
same 34-byte length:
`-rw-r--r--    1 root     root            34 <timestamp> upload.txt`, where the
timestamp is the moment of the write and varies from run to run. `cat` prints
the same content, and `md5sum` reports `887e50eb8243bf925812f6d8cfdbe2f9`,
which is also what `md5sum /tmp/upload.txt` prints on the host for the content
you staged. The file `fs write` delivered is the file `exec` can see on the
guest's filesystem.

### 5. Network egress

```sh
aiboxd exec <sandbox-id> -- /bin/sh -c "wget -qO- https://httpbin.org/ip; ip -4 addr show eth0"
```

This proves the sandbox reaches the internet through the daemon's NAT, and shows
the address it does so from on both sides.

**What you should see.** `httpbin` reports an `origin` of `<host-public-ip>`:
the host's public IP, which is what masquerade presents to the outside world
(`203.0.113.7` in the example run). Inside the guest, `eth0` holds
`<guest-address>/30`, its own private `/30` segment. The two facts together say
the guest has no public address of its own; it goes out through the host, on a
small private segment dedicated to this sandbox.

### 6. Tear down: aiboxd stop

```sh
aiboxd stop <sandbox-id>
```

`stop` halts the VM and removes the pieces the daemon built for it: the network
namespace, the egress firewall rules, and the jail directory. It exits 0 and
confirms on stderr. It does **not** throw away what you wrote: before the jail
goes, the guest's writable filesystem is preserved, so the sandbox is stopped
but resumable.

**What you should see.** Exit status 0 and a confirmation reporting
`status=stopped`; in the example run:
`stopped sb-OYEOIFEW55B7ARRM: session=sess_sb-OYEOIFEW55B7ARRM status=stopped`.
Verify the host is clean: there is no network namespace left
for the sandbox, the firewall holds no rule for it, and the jail
directory is empty. If any of those linger, the teardown did not complete and
you should investigate before trusting the next sandbox's isolation. Teardown
removes an `nft` rule by the handle `nft` reports (the `iptables` path removes
its rules by specification), so on a build older than the one this document
describes a rule that stays behind may be the known behaviour of that build
rather than a regression here.

### 7. Resume: aiboxd start

```sh
aiboxd start <sandbox-id>
```

`stop` is not terminal. `start` resumes the same sandbox, but on a new session
epoch: a fresh boot, not a thaw.

**What you should see.** The new session id is `sess_<sandbox-id>_2`: the
epoch has advanced from `_1` to `_2`. In the example run the command printed
`sess_sb-OYEOIFEW55B7ARRM_2` and then
`resumed sb-OYEOIFEW55B7ARRM as sess_sb-OYEOIFEW55B7ARRM_2`. A command inside
the guest answers normally, for example:

```sh
aiboxd exec <sandbox-id> -- /bin/sh -c "echo alive"
```

prints `alive`.

**Your files are still there.** The `/work/data/upload.txt` you wrote in step 4
survives the stop: the daemon preserved the writable disk before removing the
jail, and `start` reopened that disk for the new boot. Check it explicitly:

```sh
aiboxd exec <sandbox-id> -- /bin/sh -c "cat /work/data/upload.txt; md5sum /work/data/upload.txt"
```

**What you should see.** The same 34 bytes from step 4, and
`887e50eb8243bf925812f6d8cfdbe2f9`, the digest the guest reported before the
stop. Everything else you wrote is present too, at the paths you left it. A
resume boots a fresh VM and a fresh session epoch, and nothing carries over from
the previous boot except the disk: running processes and the boot's memory are
gone. The only verb that destroys files is `delete` (step 9), which purges the
sandbox's artifacts including the preserved disk.

### 8. Final stop

```sh
aiboxd stop <sandbox-id>
```

Stop it once more to leave the host as you found it.

**What you should see.** Exit status 0 and `status=stopped`; the example run
confirms with
`stopped sb-OYEOIFEW55B7ARRM: session=sess_sb-OYEOIFEW55B7ARRM_2 status=stopped`
and the host is clean: no network namespace, and no leftover firewall rules.

### 9. Remove the record: delete

```sh
aiboxd delete <sandbox-id>
```

`stop` and `delete` do different jobs. `stop` halts the VM and frees its host
resources but keeps the sandbox's record as an inert, stopped entry. `delete`
removes the record and purges the sandbox's artifacts, including any preserved
disk. It takes no snapshot on the way down, and it will not take down a live VM
on your behalf: you stop it first, or pass force.

`delete` refuses a **running** sandbox before it sends anything: stop it first,
or pass `-force` to delete it in one step. `-orphan-snapshots` sends
`?deleteOrphanSnapshots=true` with the request, which also removes snapshots
captured from this sandbox that no remaining sandbox still references.

The verb drives `DELETE /v2/sandboxes/{name}`, the route the SDK's delete call
uses, so from a shell without the CLI you can call the same route with the
bearer token the client verbs read:

```sh
curl -fsS -X DELETE "http://127.0.0.1:8081/v2/sandboxes/<sandbox-id>" \
  -H "Authorization: Bearer $(cat /var/lib/aiboxd/token)"
```

**What you should see.** The verb prints its confirmation on stderr and exits 0;
in the example run:

```
deleted sb-OYEOIFEW55B7ARRM: session=sess_sb-OYEOIFEW55B7ARRM_2 status=stopped
```

The session id is the `_2` epoch from the resume in step 7, the session the
record still names when it is removed, and the status is `stopped`: the wire
enum has no `deleted` value, so a delete removes the record rather than parking
it in a state. The route itself answers HTTP 200 with the sandbox object as
JSON. Immediately afterwards `aiboxd list` prints `no sandboxes`: the record is
**gone** from the list, not shown as deleted. `aiboxd get <sandbox-id>` fails
with `FAILED: sandbox_not_found: sandbox "<sandbox-id>" not found` and exit 1,
and the sandboxes row in `aiboxd status` is one lower. A second delete of the
same id answers 404: the record is gone, not marked deleted.

If the teardown could not finish, the record stays and the delete answers an
error; fix the leftover host state and repeat the call.

### 10. Environment at create

```sh
aiboxd create -image alpine:3.20 -env FOO=bar -env BAZ=qux -env WITH_EQ=a=b,c
aiboxd exec <sandbox-id> -- /bin/sh -c 'echo FOO=$FOO BAZ=$BAZ WITH_EQ=$WITH_EQ'
```

`-env KEY=VALUE` sets an environment variable for the guest's processes at
create time and may be repeated. It takes one assignment per flag rather than a
single comma-separated string because a value may legitimately contain `=` and
`,`; only the first `=` splits the key from the value, so the rest survives
untouched.

**What you should see.** `create` prints the new sandbox id and the same
summary as step 1. The `exec` prints the three values exactly as passed. In
the example run:

```
FOO=bar BAZ=qux WITH_EQ=a=b,c
```

The value `WITH_EQ=a=b,c` is intact: the extra `=` and the comma were not
parsed as syntax. Every later `exec` on this sandbox sees the same environment.

### 11. Delete refusal: running sandbox

```sh
aiboxd delete <sandbox-id>
aiboxd delete <sandbox-id> -force
```

`delete` refuses a running sandbox rather than stopping it implicitly. Without
`-force` the verb stops before sending anything and fails with the sandbox
named; `-force` is the opt-in that lets the daemon stop the VM and remove the
record in one request.

**What you should see.** The first command fails and names the sandbox:

```
FAILED: sandbox "sb-WUEUKI2KW7XMYJ3F" is running; stop it first or pass -force
```

The second deletes it:

```
deleted sb-WUEUKI2KW7XMYJ3F: session=sess_sb-WUEUKI2KW7XMYJ3F status=stopped
```

The confirmation says `status=stopped` because the daemon stops the sandbox as
part of the delete; `-force` does not skip the stop, it only opts in to it.
`aiboxd list` then prints `no sandboxes`.

### 12. The server-side 409 gate

The CLI's refusal in step 11 is local: it checks the sandbox's state and never
sends the DELETE. That means the CLI alone cannot show whether the **server**
also enforces the rule. To see the server gate, create a running sandbox (as in
step 1) and call the route directly, bypassing the CLI:

```sh
curl -sS -o /dev/null -w '%{http_code}\n' -X DELETE \
  "http://127.0.0.1:8081/v2/sandboxes/<sandbox-id>" \
  -H "Authorization: Bearer $(cat /var/lib/aiboxd/token)"
curl -sS -o /dev/null -w '%{http_code}\n' -X DELETE \
  "http://127.0.0.1:8081/v2/sandboxes/<sandbox-id>?force=true" \
  -H "Authorization: Bearer $(cat /var/lib/aiboxd/token)"
```

**What you should see.** The request without the opt-in answers `409` and
leaves the sandbox running; the same request with `?force=true` answers `200`
and removes it. `aiboxd list` then prints `no sandboxes`. This proves the
refusal is enforced by the daemon, not only by the CLI: an SDK or raw HTTP
caller cannot delete a running sandbox without opting in.

## What this proves

| Aspect | Evidence |
|---|---|
| Real VM isolation | guest kernel 6.18.62 distinct from the host; `uid=0` inside; 1 vCPU; virtio disk |
| Image handling | Alpine 3.20 booted from `alpine:3.20` |
| Guest exec | `uname`/`id`/`cat`/`md5sum`/`wget` all exit 0 inside the VM |
| File channel | byte-identical round-trip via `fs` equals the bytes `exec cat` sees inside the guest |
| Networking | guest egress reaches the host's public IP; private `/30` on `eth0` |
| Clean teardown | handle-based nft delete works where nft is the backend; no netns/jail/rule leaks |
| Disk survives stop | `md5sum` of `/work/data/upload.txt` after `start` matches the digest the guest reported before `stop` |
| Clean removal | delete returns the record as `stopped`, purges artifacts, and drops it from `list` |
| Environment at create | `-env FOO=bar -env BAZ=qux -env WITH_EQ=a=b,c` reaches the guest intact (`FOO=bar BAZ=qux WITH_EQ=a=b,c`) |
| Running-delete refusal | `delete` without `-force` names the running sandbox and refuses; `-force` deletes it and reports `status=stopped` |
| Server-side 409 gate | direct DELETE of a running sandbox answers 409 without `?force=true` and 200 with it; `list` is empty after |
| No-sudo UX | every command ran as the user via group membership, not root |

## Limitations and follow-ups

**Delete is a separate verb from stop.** `aiboxd delete` (step 9) drives
`DELETE /v2/sandboxes/{name}` (the route the SDK's delete call drives), which
tears down, purges the sandbox's artifacts and removes the record. `stop` halts
the sandbox and frees its resources but keeps the record as an inert, stopped
entry. A running sandbox is refused by the verb unless you pass `-force`; the
daemon enforces the same gate, answering 409 to a direct DELETE without
`?force=true`. If you only ever `stop`, old stopped records still accumulate in
`list`; no resources are held by them, but the list gets noisy over time.

**The writable disk lives until `delete`.** A sandbox keeps one writable
filesystem, and `stop` preserves it rather than discarding it: `start` reopens
that preserved disk, so files you wrote before a stop are there after the
resume, at the same paths (step 7 checks this). `stop` frees the VM, the network
and the jail; it keeps the disk and the record. Only `delete` destroys them: it
purges the sandbox's artifacts, preserved disk included, and removes the record,
which is why a deleted sandbox cannot be started again. The record's
`PERSISTENT false` is not a statement about that disk: no per-sandbox
persistence setting exists, and a create body asking for `persistent: true` is
refused with `400 unsupported_parameter`.

That preservation is filesystem-only. A resume boots a fresh VM on the
preserved disk, so processes and memory from the previous boot are gone, which
is also why `boot_id` changes on every resume. Snapshots are the other, explicit
way to keep a disk: capture one and create a new sandbox from it.

## The same surface from an SDK

Every verb above talks to the same API that the `@vercel/sandbox` SDK drives.
The CLI is one client of that surface; the SDK is another, and both exercise the
same create, exec, filesystem, stop, resume and delete routes. For the SDK-level
proof (the real, unmodified SDK driving a live daemon and the file round-trip
seen from an agent loop), read [VERIFICATION](VERIFICATION.md) and the
[demo agent loop](../demo/agent-loop/README.md).

## Ports and environment

Two fields the SDK's `Sandbox.create` can set are `ports` and `env`. The CLI
exposes `env` as a repeatable `-env KEY=VALUE` flag (step 10); `ports` has no
CLI flag. Neither can be changed afterwards: there is no update verb for them.

**`ports`** declares the ports the sandbox's service listens on. Each declared
port comes back as a route the client can look up by port: the response's
`routes` array carries one entry per declared port, with the port number, a
subdomain, and a `url` that is a per-port address of the form
`scheme://host:port`: the daemon's own host and the declared port. The SDK's
`domain(port)` resolves the declared port from that route; asking for a port
that was not declared throws. A value outside 1..65535 is refused before
anything is created. Declaring nothing returns an empty list rather than leaving
the key out. A later update can replace the declaration and answers the new
routes. Traffic is not forwarded to the guest port: the route records which
ports exist and where the daemon that knows about them is.

**`env`** is the environment the guest's processes start from, fixed at create.
It is delivered into the guest when the container is built, and every `exec` on
the sandbox sees it; a command that names its own environment still wins for the
keys it sets. The environment lives with the sandbox, so a resume or a fork
keeps it. On the CLI, `-env KEY=VALUE` may be repeated; the key is validated and
everything after the first `=` is the value, so `=` and `,` survive inside a
value.

To exercise `ports`, and the SDK's `env` path, use the SDK conformance suite:
`aiboxd dev conformance` from the repository root drives the real SDK against a
daemon it starts itself and creates a sandbox with `ports: [3000]` and
`env: { FOO: "bar" }`, checking the route and `domain(3000)`;
`make conformance-guest`, pointed at a live `-backend=real` daemon through
`AIBOXD_URL` and `AIBOXD_AUTH_TOKEN`, proves on a real guest that the create-time
environment reached it. See [conformance/README.md](../conformance/README.md)
for what each gate needs.

The wire gate is now a `aiboxd dev` verb; the guest gates are still individual
`make` targets. The transcript above is the recorded run and is left as it was
measured.
