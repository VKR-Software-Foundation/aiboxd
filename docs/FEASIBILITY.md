# Feasibility and design record — self-hosted AI-SDK-compatible sandbox

This is the research and decision record for aiboxd. It explains why the
architecture looks the way it does and what was measured. For what to run and
what success looks like, see [VERIFICATION.md](VERIFICATION.md). For the
observed vendor wire contract, see
[conformance/FINDINGS.md](../conformance/FINDINGS.md).

Claims are labelled `verified` where they were checked against the named source,
`unverified` where they were not. Measured results are in
[Measured results](#10-measured-results); what was not exercised is in
[Not verified](#11-not-verified).

> **Reading note.** The original feasibility study explored a containerd-based
> lifecycle. Later decisions (recorded in
> [Decisions](#5-decisions-what-later-research-changed)) dropped containerd from
> the lifecycle path and replaced the shim with a direct supervisor over
> kata-agent. Where older reasoning and the decision record disagree, the
> decision record and the measured results win.

---

## 1. Verdict

**Feasible, and demonstrated.** The basis is running code and measured output,
not argument.

- **Core sandboxing is proven.** `demo/jailer-net/run.sh` returns
  `ALL CHECKS PASSED`: jailer confinement, guest boot at a 256 MiB floor, two
  virtio-blk drives (read-only EROFS rootfs on `vda`, read-write artifact on
  `vdb`), guest networking in both directions, and exec through `kata-agent`.
- **The wire contract is proven against the vendor's own client.** `aiboxd dev
  conformance` drives the unmodified `@vercel/sandbox@5.4.1` against the
  daemon and asserts 9/9 steps with the SDK's own zod validators as the oracle:
  create, the declared-ports route check, get, list, streaming and non-zero
  exits, stop, the stop/resume round-trip, and the explicit-snapshot lifecycle.
- **A real microVM has been driven end to end.** `make conformance-guest`
  passes 32/32 against `-backend=real`, `make conformance-fs` passes 13/13, and
  `make agent-demo` completed a multi-step file-write task in a real guest.
- **The default backend is still the in-memory doubles** (`-backend=fake`).
  `-backend=real` constructs the Firecracker runtime, netns/TAP network, OCI
  artifact store and kata-agent client, and a missing asset fails startup rather
  than silently falling back. `aiboxd dev conformance` runs the fake backend
  deliberately: it proves the wire layer on any host with no root, Firecracker
  or network.
- **The real-guest suite is the primary evidence of guest identity.** It
  requires `AIBOXD_URL`, never starts or builds a server, and therefore can only
  be pointed at a `-backend=real` daemon. Its assertions are things only a
  booted microVM can answer: `uname -sr` returns `Linux 6.18.62`, `uname -a`
  carries no `microsoft`/`wsl` marker, `echo <per-run token>` returns the token,
  a file written in one exec is read back in a second exec, and two sandboxes
  report different `boot_id`s.

**What remains is wiring the last mile, not feasibility.** The measured create
time was 4,661 ms on the real backend against 24 ms on the doubles. The guest
suite measured `Sandbox.create` at 4,492 ms cold and 2,861 ms warm.

**An AI SDK agent wrote a real file inside a real microVM, verified by the
guest's own `cat`.** On 2026-12-18, `make agent-demo` ran the `lorem` scenario
against `-backend=real` with a real model over an OpenAI-compatible endpoint.
The model called `write_file` for `/vercel/sandbox/notes/README.md` first; the
write landed and created the missing parent, then `ls -l`, `cat` and
`wc -l -w -c` from the guest reported a 441-byte, 7-line file (`7 67 441`).
After the loop the harness issued its own `cat` and matched the bytes against
what the tool was handed. This cannot pass against the doubles: `fs/write`
answers a typed `501` unless `-backend=real` wires the guest filesystem.

**The residual unknowns are listed in [Not verified](#11-not-verified).** None is
promoted to a risk to this verdict.

---

## 2. Architecture overview

```
unmodified @vercel/sandbox SDK          ← the vendor's HTTP contract is the seam
  → control plane (ours): API · auth · quota · journal · session lifecycle
      ├─ artifacts (ours): pull → apply layers → mkfs.ext4 -d → blob
      │    └─ per-sandbox reflink clone of the cached ext4 artifact
      ├─ network (ours): per-VM network namespace + TAP owned by the VMM's uid
      └─ VMM lifecycle (ours): jailer (uid 1000) → firecracker --config-file --no-api
            → vsock UDS: "CONNECT 1024\n" → "OK <host_port>\n" → ttrpc
              → microVM: kernel (osbuilder) · vda read-only rootfs · vdb read-write ext4
                   └─ kata-agent → rustjail → OCI runtime spec → process
```

`kata-agent` (Rust), the OCI runtime spec it applies, and the kernel and rootfs
built by `osbuilder` are the reused Kata half. Ours are the control plane and the
three host services above — artifacts, network and VMM lifecycle. Deliberately
absent: no containerd daemon, no shim, no `TaskService`, no CRI, no Kubernetes.

The jailer is in the path, not optional. Firecracker runs with
`--config-file`/`--no-api`; the guest kernel and rootfs come from the VM assets
described in [VM assets](#12-vm-assets).

---

## 3. The four corrections, and how each resolved

The original design carried four load-bearing corrections. Two became moot, one
was resolved upstream, and the fourth became settled scope.

| Correction | Status now |
|---|---|
| **C1** — runtime class name `io.containerd.kata-fc.v2` does not select Firecracker | **Moot.** containerd is out of the lifecycle path, so there is no shim and no runtime class to name. Firecracker is selected by configuration, not by a runtime name. |
| **C2** — the AI SDK interface does not exist as named | **Moot as a correction.** The daemon serves the vendor's HTTP contract; that contract, not an AI SDK provider interface, is what is proven. |
| **C3** — `@vercel/sandbox ^3.9.0` had no `baseUrl` | **Resolved upstream.** v5.4.0 ships `baseUrl` and `VERCEL_SANDBOX_API_URL`, and the seam was exercised against a local server. |
| **C4** — pause/resume is not a containerd primitive for microVMs | **Stands, as scope rather than a correction.** Memory snapshots are out of scope; stop/resume and explicit snapshots are filesystem-only and boot a fresh VM. |

**C4 in practice.** `stop` preserves the writable rootfs and a
stopped-with-preserved sandbox resumes in-process. A session route on it
answers `410 sandbox_stopped` — the SDK's resume signal — and `GET
?resume=true` boots a fresh VM. An explicit snapshot captures the rootfs as a
reflink copy. Neither restores memory, and the guest clock jumps to the new
boot. See [conformance/FINDINGS.md](../conformance/FINDINGS.md) §8.

---

## 4. What the Kata guest half gives us

| Component | Status | Reused by us? |
|---|---|---|
| `kata-agent` (Rust) | shared by both runtimes, not deprecated | reused as-is |
| `agent.proto` | shared canonical proto, marked `// unstable` | reused; churn risk |
| `osbuilder` | independent | reused to build guest kernel + ext4 rootfs |
| guest kernel | independent | reused |
| `containerd-shim-kata-v2` (Go) | deprecated since 4.0.0 | replaced by our supervisor |

The deprecation applies to the host-side Go shim only. The guest half is shared
Rust code with an independent build toolchain, and it is the half that does the
security-relevant work. Replacing the host side is a port against a stable
proto, not a rewrite of Kata.

**Host↔guest contract.** The protocol is **ttRPC, not gRPC**, despite `package
grpc;` in the proto. The agent listens on `vsock://-1:1024`; the host connects
to CID 3 for Firecracker. Required agent RPCs include `Check` (readiness,
~30 s timeout), `CreateSandbox`, `DestroySandbox`, `CreateContainer`,
`StartContainer`, `RemoveContainer`, `ExecProcess`, `SignalProcess`,
`WaitProcess`, `WriteStdin`/`ReadStdout`/`ReadStderr`, `CloseStdin`,
`TtyWinResize`, `UpdateContainer`, `StatsContainer`, `ReseedRandomDev`,
`UpdateInterface`/`UpdateRoutes` and `CopyFile`.

**Hidden costs the proto does not reveal:** Firecracker configuration is a
multi-call sequence; kernel cmdline construction must carry
`agent.server_addr=vsock://-1:1024` and `console=ttyS0`; block devices are
passed as `grpc.Storage` with `driver="mmioblk"`; post-boot `Check` is the only
readiness signal; `ReseedRandomDev` is a correctness item; initrd and ext4 image
boots are different code paths; and the OCI capability list is the container's
capability set, so use Moby's `DefaultCapabilities` rather than a hand-written
list.

---

## 5. Decisions: what later research changed

| Decision | Was | Now | Why |
|---|---|---|---|
| containerd | hard requirement | **dropped from the lifecycle path** | Vercel's own explainer says its infrastructure is independent of Kata; containerd's unique contribution reduces to refcounted GC/leases and pull robustness, which are available as libraries; the shim is the largest single work item; and two sources of truth create the orphan-reaper race |
| containerd shim | write `containerd-shim-<name>-v2` translating `TaskService` → `AgentService` | **write a supervisor that speaks `AgentService` directly** | removes a translation layer; halves processes per VM; `GET /v1/vms` becomes a journal read |
| devmapper | required once OCI images are in scope | **not required** | pull → merge → `mkfs.ext4 -d` → virtio-blk needs no device-mapper; the direct path was run end to end with no devmapper, snapshotter or containerd daemon |
| writable layer | pack overlayfs directory to ext4 per boot | **reflink clone from a cached ext4 artifact** | measured 23 ms for a 4 GiB clone on XFS versus 1,737 ms on ext4; needs nothing in the guest; the reflinked file is itself the snapshot delta; XFS or btrfs for reflink, otherwise falls back to a full copy |
| warm pool | pool of pre-booted leased VMs, 5-minute lease TTL | **dropped; warm snapshot cache with on-demand restore** | neither Vercel nor E2B runs a pool of leased running VMs; cold boot is small relative to a session; a 5-minute TTL cannot bound a 1–24 hour session |
| memory snapshot/restore | deferred to v2 | **not needed for Vercel parity** | Vercel's `stop()` snapshots the filesystem only; resume boots a fresh session from that artifact; lazy memory restore is out of scope, not deferred |
| density | ~337 VMs per 64 GiB host for idle snapshot-restored forks | **~34 concurrent agentic sessions per 64 GiB host, RAM-bound in practice** | guest pages never return to the host; `-max-sandboxes` is the only admission check; `aiboxd status` reports the bounds side by side |
| parity scope | create/exec/stop | **two tiers**: AI-SDK-adapter parity versus full `@vercel/sandbox` parity | keeps the adapter scoped to the surface an agentic demo needs; `NetworkPolicy` defaults to `"allow-all"`, not deny-all |

**No effort estimate is given.** Earlier placeholder guesses had no basis and
were removed; do not plan against numbers from an older copy of this document.

---

## 6. Target architecture schema

Consolidated design after the decisions above. Every component is either
maintained upstream or code we own; nothing is archived.

```
┌──────────────────────────────────────────────────────────────────┐
│ control plane (ours)                                             │
│   API · auth · quota · journal · snapshot TTL · refs             │
└──────────────┬────────────────────────────────┬──────────────────┘
               │                                │
     ┌─────────▼──────────┐           ┌─────────▼─────────────────┐
     │ ingestion (ours)   │           │ supervisor (ours)         │
     │ pull + apply layers│           │ spawn FC · vsock dial ·   │
     │ mkfs.ext4 -d → blob│           │ AgentService client       │
     └─────────┬──────────┘           └─────────┬─────────────────┘
               │                                │
     ┌─────────▼──────────┐           ┌─────────▼─────────────────┐
     │ artifact store     │           │ Firecracker (under jailer)│
     │ blobs · refs ·     │           │ uid 1000 · config-file ·  │
     │ snapshots (SQLite) │           │ --no-api · own netns+TAP  │
     └────────────────────┘                     │ virtio-blk ×2 + vsock
                                     ┌──────────▼────────────────┐
                                     │ microVM                   │
                                     │  kernel + guest rootfs    │  ← osbuilder
                                     │  kata-agent (Rust)        │  ← reused
                                     │   └ rustjail              │
                                     │      └ operator process   │
                                     └───────────────────────────┘
```

**Not in the path:** containerd, containerd-shim, `TaskService`, devmapper,
warm pool, memory snapshots.

> **Status versus the tree.** This is the *target*. The shipped tree differs in
> one load-bearing way: there is no SQLite artifact store, no ref table and no
> journal. The artifact store is the reflink tree on disk, and sandboxes and
> snapshot records live in memory with atomic JSON manifests under
> `<cache-dir>/state/` on the real backend (ephemeral on the fake). The API,
> auth, resume, explicit snapshots and reflink artifact path are implemented;
> quota, the journal, snapshot TTL and the `refs`/GC layer are not. Read
> `aiboxd/README.md` and `conformance/FINDINGS.md` for what is actually served.

### Create

```
POST /v3/sandboxes {image, vcpus, mem, timeout}
 1. resolve digest → cache hit? ──no──▶ pull → apply layers → mkfs.ext4 -d → blob
 2. insert sandbox row + ref (ref taken before boot)
 3. cp --reflink artifact.ext4 <sandbox>/rootfs.ext4
 4. write fc.json (boot-source, drives vda+vdb, machine-config, vsock)
 5. ip netns add <netns>; inside it: ip netns exec <netns> ip tuntap add
    <tap> mode tap user <RUN_UID>
 6. spawn jailer (uid 1000, own mount namespace, /dev/kvm + /dev/net/tun
    inside) → firecracker --config-file fc.json --no-api
 7. open vsock UDS → "CONNECT 1024\n" → "OK <host_port>\n"
 8. Check → SERVING; Version → agent 4.4.0
 9. CreateSandbox
10. UpdateInterface
11. UpdateRoutes
12. CreateContainer(pause) then StartContainer(pause)
13. CreateContainer(real, SandboxPidns) then StartContainer(real)
```

The TAP is created **inside** the namespace, not on the host and then moved.
Firecracker opens the device by name in the namespace the jailer entered, and
`TUNSETIFF` needs `CAP_NET_ADMIN`; the kernel grants the unprivileged attach
only because the device's owner is the VMM uid.

The container rootfs is delivered by the agent's **storages** field, not an OCI
mount. `ContainerStorage()` is `{Driver:"mmioblk", Source:"/dev/vdb",
Fstype:"ext4", MountPoint:"/run/kata-containers/rootfs", Options:["rw"]}`;
`vdb` is therefore the rootfs, not an OCI mount. The OCI mount list holds only
`/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm` and `/dev/mqueue`, and
`Spec.Root.Path` equals the storage mount point.

Steps 9–13 are `Provision`: a ttrpc dial, `Check`, then the ordered sequence.
Every step is sequenced because each is a precondition of the next.
`SandboxPidns` belongs on the real container only; the pause container creates
the namespace.

Firecracker appends kernel arguments and the last `root=` wins, so a `boot_args`
containing `root=` is silently overridden. Attach raw filesystems, never
partitioned disk images: a Kata MBR image whose partition 1 is EROFS failed
with `cannot find valid erofs superblock`; the same filesystem carved raw and
attached as `vda` booted. The container artifact is already a bare ext4 from
`mkfs.ext4 -d`.

### Exec

```
POST /v2/sandboxes/sessions/{sessionID}/cmd {cmd, args, …, detached?, stdin?}
 → ExecProcess(container, Process{args,env,cwd,user,stdio})
 → rustjail: namespaces · cgroups · mounts · pivot_root
 → stdout/stderr streamed over vsock (ReadStdout / ReadStderr)
 → WaitProcess → exit code
```

`user` is the image's resolved `User`, applied on both unary and streaming
paths; it is not a hardcoded root. The identity is resolved once at
provisioning and stamped onto every later exec.

The wire surface is mixed-version: create is `POST /v3/sandboxes`; every other
route is `/v2` — sandbox get/list, command exec/stdin/logs, `fs/write`,
`fs/read`, `fs/mkdir`, stop, and the snapshot routes. Streamed command output
is NDJSON on the waiting form and plain JSON when detached. Every non-`/fs/`
request body is capped at 1 MiB; an over-limit body answers `400 bad_request`.

### Stop and resume

```
stop:   RemoveContainer → DestroySandbox → kill VMM → tear down TAP
        rootfs.ext4 IS the delta → preserve it
        a capture adds a reflinked copy under snapshots/<id>/

resume: lookup preserved disk → cp --reflink → boot as Create
        new VM · new session · filesystem preserved · memory not
```

`DestroySandbox` terminates the agent; no agent RPC may follow it. Stop is
`Runtime.Stop → Network.Detach → Preserve` — the writable is preserved, not
discarded. Resume and capture are filesystem-only: memory is not restored and
the guest `boot_id` changes.

On `-backend=real`, sandbox and snapshot records are persisted as two atomic
versioned JSON manifests under `<cache-dir>/state/` and loaded before the
startup artifact sweep. Non-settled sandboxes are reconciled to `Failed` on
restart with `machineRef` 0 and live network handles cleared (address metadata
kept); `Stopped`/`Failed` keep their state. A corrupt manifest fails startup
before the sweep. `-backend=fake` remains ephemeral, and command logs/ledger
stay ephemeral.

A `Failed` sandbox is terminal for resume (`409 sandbox_not_resumable`), but
`POST …/stop` on it is a cleanup retry: it idempotently stops any surviving VMM,
detaches any remaining attachment and preserves the writable, leaving the state
`Failed`.

---

## 7. Ingestion and artifact fidelity

Three conditions decide whether the ext4 artifact is a usable image of the tree.

1. **Apply layers with a whiteout-aware applier before `mkfs.ext4 -d`.**
   `mke2fs -d` does not interpret OCI whiteouts: `.wh.<name>` would land as an
   ordinary zero-byte file and the deleted lower-layer path would survive.
   `containers/storage` `pkg/archive` and containerd `pkg/archive` both resolve
   whiteouts and write uid/gid, xattrs, hardlinks and device nodes without a
   daemon, snapshotter or content store. `go-containerregistry`'s
   `mutate.Extract` resolves both whiteout forms but returns a tar stream, so
   use it for pull and decompression, not application.
2. **Run as root, or map the image's uid/gid range.** The layer applier's
   `Lchown` needs privilege before `mke2fs` is reached; reading
   `security.capability` and `security.selinux` from source files also needs
   privilege. `aiboxd` refuses device entries from the layer header on every
   host rather than leaving the decision to the applier, whose behaviour
   differs under user namespaces.
3. **e2fsprogs ≥ 1.43.3.** Hardlink support in `-d` landed in 1.43.0;
   1.43.0–1.43.2 produce corrupt images when hardlinked files are present.

`mke2fs -d` preserves uid/gid, setuid/setgid/sticky, symlinks, hardlinks,
device nodes, FIFOs, sockets, xattrs, POSIX ACLs, sparse extents and timestamps.
The loop-mount + `rsync -aHAX` alternative offers no additional fidelity and
requires the same privilege.

**Deliberate hardening.** `aiboxd` does not produce a byte-faithful copy of the
image: after layers are applied and before packing, ingest strips `setuid` and
`setgid`, removes `security.capability` only, and refuses character or block
device entries with a typed `ErrDeviceNodeInImage`. The reason is that a
hostile image must not be able to place privilege-gaining metadata on a rootfs
that is cached and shared by every sandbox from that image. The host renderer's
`security.selinux` label survives; blanket xattr clearing is not the remedy
because removing that label fails with `EPERM` on this pipeline's own output.

**What this does not fix.** The container runs with no user namespace, and the
full Moby default capability set (ambient included) is still applied to the
container process and every exec. The exec uid/gid is the image's resolved
`User` rather than root, which fixes identity, not the privilege boundary. Do
not read any of this as "the sandbox is hardened".

**Scope of the demo's measurements.** The demo runs one VM at a time with a
trivial exec, not a real workload. On 2026-12-17 `make conformance-guest`
created two sandboxes in one daemon run, both booted and answered commands, and
reported different `boot_id`s — so the constant `guest_cid = 3` is not a
one-sandbox ceiling. It is a coexistence observation, not a density
measurement.

---

## 8. Isolation and network

`cat /etc/shadow` inside a microVM reads the guest's shadow file and proves
nothing about isolation. The tests that can fail are:

- a host canary file and `/proc/1/root/tmp/host-canary` are unreadable from the
  guest;
- the metadata service `169.254.169.254` is unreachable from the guest;
- guest `ps` shows only guest processes;
- guest sees only its own `/dev`;
- after teardown, no Firecracker process, cgroup, jail chroot, tap device or
  state file remains;
- after `kill -9` of the control plane, the same holds after a grace period,
  except for an unprovable live pid where the jail remains and is logged.

The TAP gateway `10.0.0.1` is deliberately not on the unreachable list: it
answers ICMP from the guest by design. What must stay unreachable is the host
filesystem, host process table and metadata service.

**Network path.** The guest holds `10.0.0.2/30` on `tap0` with `default via
10.0.0.1`. `aiboxd` implements the host rule set — per-sandbox veth + `/30` +
`proxy_arp` + `MASQUERADE` + `FORWARD` ACCEPTs + host route — and delivers a
guest resolver: `-dns`, else `AIBOXD_DNS`, else `/etc/resolv.conf` with
`127.0.0.0/8` skipped; when `/etc/resolv.conf` yields only loopback nameservers
it falls back to `/run/systemd/resolve/resolv.conf`, and an absent, unreadable
or loopback-only fallback keeps the startup error while explicit loopback from
`-dns`, `AIBOXD_DNS` or the config is still refused.

The demo's own measurement (no host forwarding rules) is a host configuration,
not a sandbox property: ICMP was not forwarded, there was no guest resolver at
the time, and TCP to `1.1.1.1` failed with `ENETUNREACH` — no route past the
TAP. Adding a route or NAT changes the result. The microVM boundary does not
cover what the host listens on: a guest that can reach `10.0.0.1` can reach
host services there, subject to host firewall rules.

---

## 9. No orphan VMs

Firecracker does not die with its parent — mainline has no `PR_SET_PDEATHSIG`,
and the jailer does not add one. Leases protect content, not running VMs, so a
crashed control plane leaks VMs until the host runs out. `Pdeathsig` is not the
fix: `PR_SET_PDEATHSIG` is cleared across `execve`, and the jailer `execv`s into
the VMM.

What handles the startup case is a **startup sweep**, taken under an exclusive
lock on the chroot base before `net.Listen`. Per jail directory under
`<ChrootBase>/<exec-base>/` it decides:

- **remove** — no pid file, unparsable pid, dead pid or zombie; no signal;
- **`SIGKILL` then remove** — live pid with ownership proven by `/proc/<pid>/root/fc.json`,
  `/proc/<pid>/exe` and `/proc/<pid>/root/serial.log`;
- **keep** — live pid whose ownership cannot be proven; the directory is kept
  and one line logged, no signal sent.

That last rule is what makes the sweep safe to run as root. A sweep error is
logged and startup continues; a lock error fails startup, so two daemons cannot
own one chroot base.

**Still open:** whether a `Setsid` VMM actually survives a `SIGKILL` of the
daemon at the kernel level is `unverified`. The sweep is correct either way. A
journaled reconciler that covers a VMM outliving the daemon with unprovable
ownership is not built; the sweep is a start-of-process reconciliation against
`/proc` and jail directories, not a continuous one.

---

## 10. Measured results

Numbers are from the demo and the real-guest gates, not estimates. Each row
says how it was obtained; upper bounds are labelled.

**Full vertical in one run.** `demo/jailer-net/run.sh --mem 256` returned
`ALL CHECKS PASSED` with 0 failures: artifact (pull → apply → `mkfs.ext4 -d` →
reflink) → jailer chroot (uid 1000, own mount namespace, `/dev/kvm` and
`/dev/net/tun` inside) → per-VM network namespace plus TAP `tap0` at
`10.0.0.1/30` → Firecracker v1.17.0 `--config-file --no-api` → guest kernel
6.18.62 with EROFS `vda` and ext4 `vdb` → `Reached target
kata-containers.target` → vsock `Check` SERVING, `Version` agent 4.4.0 →
`CreateSandbox` → `UpdateInterface`/`UpdateRoutes` → pause container →
`CreateContainer` → `StartContainer` → `ExecProcess` → `WaitProcess` exit 0.

| Measurement | Value |
|---|---|
| `alpine:3.20` flatten, end to end | 1,431 ms — pull 1,320 · apply 28 · `mkfs.ext4 -d` 83 |
| 50 reflink clones of a 64 MiB artifact | 68 ms total, ~1 ms each, 0 cross-contamination |
| Guest boot to `kata-containers.target` | ~1.4 s of kernel/systemd time in the serial log |
| Guest boot to `kata-containers.target`, wall clock | 2–3 s across runs, polling every 0.5 s (upper bound) |
| Guest memory floor | 256 MiB booted and served; nothing smaller was tried |
| Guest → host ICMP across the TAP | 2/2 received, rtt 0.207 / 0.267 / 0.328 ms |
| Guest → host TCP | `nc -w 2 10.0.0.1 18080` exit 0 |
| Host → guest ICMP | 2/2 received, rtt 0.147 / 0.192 / 0.238 ms |
| Guest `eth0` | `mtu 1500 state UP`, `link/ether aa:fc:00:00:00:01`, `inet 10.0.0.2/30` |
| Guest route table | default via `10.0.0.1`; on-link `10.0.0.0/30` |
| Real-backend create (`aiboxd dev conformance`) | 4,661 ms versus 24 ms on the doubles |
| Guest-suite `Sandbox.create` | 4,492 ms cold, 2,861 ms warm |
| `aiboxd dev conformance` | 9/9 steps OK (fake backend, wire only) |
| `make conformance-guest` | 32/32 steps OK (real guest) |
| `make conformance-fs` | 13/13 steps OK (real guest) |
| `make agent-demo` | 4 steps, guest `cat` matched the written 441-byte file |
| `make resume-spike` | `PASS marker-persisted boot-id-changed exec-ok` |

**Dependency counts are three different numbers.** For `aiboxd/` on
`go 1.27.5`: **6** direct requires, **18** modules actually compiled into the
binary, and **232** modules in the build list. 214 of the 232 are never
imported; they are the requirement set of `containerd/v2` and
`go-containerregistry`. The number that governs the binary and CVE triage is
18.

**Artifact fidelity** was verified from the packed image with `debugfs`: whiteout
and opaque-directory removal, a hardlinked pair on one inode, sticky directory
at 041777, FIFO at 010644, symlinks stored unresolved, and a `user.test` xattr
byte-identical. The only difference from the source tree was `mkfs`'s own
`/lost+found`. The current pipeline strips `setuid`/`setgid` and
`security.capability` and refuses device entries, as described above.

**`fs/write` delivery.** The old `CopyFile` mechanism did not deliver into the
container: it wrote under `/run/kata-containers/shared/containers/…`, while the
container's `/run` is a different path object, and the container spec mounts
only the six pseudo/tmpfs paths. That mechanism is deleted. `fs/write`,
`fs/read` and `fs/mkdir` all deliver by `Exec` inside the container.

The delivery path is chunked, because one `Exec` message cannot carry 64 MiB
while one entry is still admitted to 64 MiB. What bounds one message is
`MAX_ARG_STRLEN`, the kernel's per-argument limit of 32 pages = 131,072 bytes
including the NUL. Three bands:

1. **Up to one payload chunk** — `guestfs.PayloadMax` = 98,031 bytes, computed
   from the kernel limit less the NUL and the non-payload part of the append
   statement, divided down at base64's 4/3 expansion. Delivered in a single
   `printf … | base64 -d` exec.
2. **Larger than one chunk, up to 64 MiB** — delivered by
   `guestfs.ChunkCount(size)` appends (685 appends at the 64 MiB maximum),
   preceded by `mkdir -p` plus a truncating staging file and followed by
   `chmod` + `mv -f`. All chunks land in a staging file under `/tmp`; the
   target is created only by the final rename, so it never exists partially.
3. **Over 64 MiB** — `guestfs.MaxEntry`, refused as a typed `400`. The 256 MiB
   total bound is enforced while decompressing.

The safety of band 2 rests on the final step being a rename within one mount.
On the measured guest image (`vercel/sandbox/universal:latest`, guest Alpine
3.20.10) the rootfs is one ext4 filesystem on `/dev/vdb`, shared by `/tmp`,
`/vercel/sandbox` and every normal container path, so the rename is same-mount
there (measured 2026-12-19). The only separate mounts are the pseudo/tmpfs
ones; a target on one of those (e.g. `/dev/shm`) would be cross-device and is
not covered. Entry paths are bounded too: `ReadTarGz` refuses a resolved guest
path at or above `writePathMax`, and the staging name is a fixed-length SHA-256
(`ChunkTmp`).

**What was measured past the TAP (demo configuration).** From inside the same
guest: `ping -c1 -W2 10.0.0.1` exited 0; `ping -c1 -W2 1.1.1.1` exited 1 with
100% loss and ICMP was not forwarded; there was no `/etc/resolv.conf`;
`wget -T 8 -O /tmp/out http://1.1.1.1/` printed
`wget: can't connect to remote host (1.1.1.1): Network unreachable` with
`WGET=1`. That is `ENETUNREACH` — the kernel returned no route immediately, so
the timeout was never reached. It is a routing condition, not a policy block or
a sandbox property.

**The writable layer is mounted, not exercised by the demo.** The guest log
records `driver:"mmioblk"`, `source:"/dev/vdb"`, `storage-type:"mmioblk"`,
`mount-destination:"/run/kata-containers/rootfs"`, the baremount and the bind
into the bundle, and `readonly: Some(false)`. The demo's exec commands are
reads; `ALL CHECKS PASSED` proves the mount and rootfs selection, not
persistence. The contract-level half — a write readable by the next exec — is
measured by `make conformance-guest` and `make conformance-fs`.

---

## 11. Not verified

No claim elsewhere in this document should be read as resting on these.

| Untested | What would test it |
|---|---|
| interactive stdio and backpressure | drive concurrent `stdin` + `stdout` + `stderr` with a producer faster than the consumer; the demo's agent runs with `passfd_listener_port == 0`, so the passfd stream path is untested too |
| sparse files | a genuinely sparse fixture comparing `allocated_blocks` and `SEEK_HOLE` extents between source tree and packed image; none has been built |
| writable-layer storage attribution | **not asserted, deliberately.** `aiboxd` supplies an ext4 built from the image as `vdb`; what Kata mounts it as is Kata's layout, so a device check would fail on a legitimate Kata change. A `df -P /` check was written, printed nothing while exiting 0, and was removed. The contract-level half is measured (cross-exec visibility); persistence across `stop` is verified by `make conformance-guest` |

Snapshot resume and stop/resume **are** verified on a real guest by
`make conformance-guest` (32/32) and `aiboxd/cmd/resume-spike` (PASS): the
preserved writable rootfs re-boots as a fresh VM (`boot_id` changes), the
marker survives, and a snapshot copy behaves the same. See
[conformance/FINDINGS.md](../conformance/FINDINGS.md) §8.3–§8.4.

---

## 12. VM assets

The `-backend=real` asset defaults are checked with `os.Stat` before anything
is constructed. Four are downloadable files, in two upstream releases:

- **Firecracker v1.17.0** —
  <https://github.com/firecracker-microvm/firecracker/releases/tag/v1.17.0> —
  supplies `firecracker-v1.17.0-<arch>` and `jailer-v1.17.0-<arch>`, where
  `<arch>` is `x86_64` on amd64 or `aarch64` on arm64.
- **kata-containers 4.4.0** —
  <https://github.com/kata-containers/kata-containers/releases/tag/4.4.0> —
  supplies the guest kernel `vmlinux.container` (a symlink to
  `vmlinux-6.18.62-211`) in `kata-static-4.4.0-amd64.tar.zst` or
  `kata-static-4.4.0-arm64.tar.zst`.

`p1.erofs` is the shared read-only `vda` and is download-only: it is a prebuilt
Kata guest OS that needs Kata's osbuilder toolchain to build, and it is copied
into every jail rather than cloned. The writable `vdb` is not an asset — it is
built at runtime from the OCI image and reflink-cloned per sandbox (falling back
to a full copy when reflink is unsupported). The two required directories
`-chroot-base` and `-cache-dir` are created by `aiboxd install` under its state
directory; `-netns-dir` is created by `run` if absent and it can. OVMF/edk2,
`System.map-*`, `vmlinuz-*`, initrds and
`kata-containers*.img` have no code reference: Firecracker boots with `--no-api`
and direct kernel boot, so there is no firmware stage.

`assets/` is gitignored and reproduced by `aiboxd assets fetch` (which
`make assets` wraps), not committed. The command is a verb of the one `aiboxd`
binary (`fetch` / `verify` / `status` / `clean`), not a shell recipe — the
erofs cannot be fetched from a URL. It pins `firecracker 1.17.0` and
`kata 4.4.0` and verifies every asset against a per-architecture hash compiled
into the program, so checksum and enforcer cannot drift. The host architecture
selects the release spelling and pins (`amd64`/`x86_64` or `arm64`/`aarch64`);
an unsupported architecture is refused before any path is planned.
Firecracker's two binaries use hashes from the release's own `SHA256SUMS`.
**Kata publishes no checksum file**, so its artifacts are **TOFU
(trust-on-first-use)**: the amd64 observed sha256 was pinned on 2026-12-18 and
the arm64 observed sha256 on 2026-12-22, with the dates recorded.

`p1.erofs` is not a member of the kata static tarball (amd64 or arm64): the tarball
lists `kata-containers*.img` and no `.erofs` file. It is carved instead: the
image is an MBR disk whose partition 1 (type `0x83`, first LBA 6144, 190464
sectors = 97,517,568 bytes) is an erofs filesystem. The provisioner parses the
MBR, streams the partition out, and verifies the erofs magic `0xE0F5E1E2` at
offset 1024 before installing; the carve is byte-identical to a known-good
`p1.erofs`. That is also why attaching the image whole fails: the superblock is
not at offset 1024 of the disk, only of the partition.

---

## 13. Market and positioning

This section is market and economics, not engineering. It does not restate,
support or weaken the engineering verdict. Every retrieval date is 2026-12-17.

> Vercel cannot occupy the self-hosted sandbox segment, so a self-hosted
> sandbox is not a market the incumbent will take from underneath this project.

The claim is false if either branch fires: **A** — Vercel exits metered sandbox
compute; **B** — Vercel licenses a self-hosted sandbox below this project's
operating cost. Both were tested against primary sources; **neither fired**.

- **Branch A did not fire.** Vercel's sandbox pricing page carries eight metered
  dimensions across Hobby / Pro / Enterprise with no sunset language (active CPU
  `$0.128/hour`, provisioned memory `$0.0212/GB-hour`, creations `$0.60/1M`,
  data transfer `$0.15/GB`, snapshot storage `$0.08/GB-month`, drive storage
  `$0.05/GB-month`). The regions page lists 19 regions, `arm64` in public beta
  in `iad1`, and failover regions. The changelog over the preceding six months
  is expansion only. No sunset notice, EOL or migration deadline was found —
  a null result from a targeted search, not proof of absence.
- **Branch B did not fire.** Vercel's own comparison page says Sandbox runs on
  Vercel's managed infrastructure, and its comparison table marks "sandboxes in
  your own cloud account or on your own machine" as satisfied by E2B only.
  Bring-your-own-cloud is a Functions product and lists container runtime as
  unsupported. Harness self-hosting still runs the CLI in a Vercel Sandbox.
  `defineSandboxProvider()` is an extension point whose custom providers the
  adopter builds; Vercel ships no provider that runs microVMs on hardware you
  own. (A search hit mentioning `gemini-self-hosted` is a false positive: it
  refers to the Gemini API's managed-agent concept, not a self-hosted Vercel
  Sandbox.)
- **The `baseUrl` seam is not a self-hosting path.** `baseUrl` and
  `VERCEL_SANDBOX_API_URL` shipped in `@vercel/sandbox` v5.4.0; the commit
  describes the use case as "local sandbox daemons or proxies". A proxy still
  points at Vercel. The seam permits local daemons and proxies; it is not
  evidence of a standards strategy or a self-hosted product.

**Why self-substitution is the incentive (inference).** A self-hosted Vercel
Sandbox is a substitute for Vercel Sandbox revenue. Docker occupies eve's
provider slot because Docker is not Vercel's product; Firecracker plus
kata-agent is the product, so shipping it would be self-substitution. No Vercel
document states this.

**Cost ceiling.** Provisioned memory at `$0.0212/GB-hour` held continuously for
30 days (720 hours) is a floor, not a bill — it excludes active CPU above idle,
creations, egress, storage, regional variation and enterprise pricing:

| provisioned memory | GB-hours | cost |
|---|---|---|
| 2 GB | 1,440 | $30.53 |
| 4 GB | 2,880 | $61.06 |
| 8 GB | 5,760 | $122.11 |
| 16 GB | 11,520 | $244.22 |

For a buyer whose constraint is "the workload cannot leave my infrastructure",
Vercel's meter is not their alternative at any price; their alternative is DIY,
E2B self-hosted or gVisor on their own cluster. For a buyer currently on Vercel
who could leave, the meter is the ceiling.

**The gap: no measured host cost.** "Below our operating cost" cannot be
evaluated from this repository; there is no measured per-sandbox host cost
anywhere in it. Closing it needs an all-in measured 30-day cost for one
sandbox-equivalent microVM on owned hardware, including amortised hardware,
power, storage, network and operator time. That number does not exist here and
is not invented here.

**What would change the answer.** A fires on a sunset notice, removal of the
pricing page, discontinued creations or a migration deadline. B fires on a
self-hosted Sandbox runtime, a BYOC offering that includes Sandbox, an
on-premises appliance or "Sandbox in your AWS account". The cost comparison
becomes possible if a measured per-sandbox host cost exists.

**What the incumbent does instead: buy it (inference).** If the incumbent
cannot enter by building because it would substitute its own metered revenue,
its cheapest available response to a second implementation of the same wire
contract is to acquire it. The asset at risk is the contract, not the segment's
revenue: today `@vercel/sandbox` speaks only to Vercel, but once a second
implementation exists the SDK is an interface, and an interface is not a moat.
The premium peaks in the middle — enough adoption to create fear, not enough
for the code to outlive the acquisition. Acquisition buys time on adoption and
nothing on the cap: once working code is public, a buyer's alternative to a
licensed self-host is to take the free implementation and maintain it. The
licence price is anchored to the cost of maintaining a fork. Changing the wire
contract would strand every user who set `baseUrl`; out-operating the free
implementation is not available when self-hosting is the buyer's constraint.
The cap lands on the multiple, not the price.

**The licence is the acquisition instrument (strategy, not evidence).**
Permissive licences maximise adoption and pre-pay for acquisition (anyone may
fork, so acquiring removes nothing defensively). Open-core — a permissive
wire-compatibility layer plus a proprietary enterprise surface — keeps the
standardisation threat alive while leaving something that can be bought and
cannot be forked away. AGPL does not help: its network clause is not triggered
by internal deployment, so it deters neither the self-hoster nor the acquirer.

**The seam is the substitute's distribution channel (inference and strategy).**
Anyone already writing `@vercel/sandbox` has paid the learning, integration and
mental-model cost; repointing at another implementation is one string. The
substitute's problem is attention, not friction. The incumbent's client is the
substitute's regression suite: `aiboxd dev conformance` drives the unmodified SDK and
uses its zod validators as the oracle, so every release the incumbent ships is a
compatibility test the substitute did not write. Documentation outlives code: a
published page saying "set `baseUrl`" advertises any implementation of the
contract. The exposure is real — a contract change breaks the substitute — but
detection is one command and the fix lands on the substitute's maintainers, not
on the user who changed a URL. Maintaining the code is estimated at under two
hours per month; that estimate holds only while nobody is using it.

---

## 14. Sources

- containerd `docs/runtime-v2.md` —
  <https://github.com/containerd/containerd/blob/main/docs/runtime-v2.md>
- containerd `api/runtime/bootstrap/v1/bootstrap.proto`
- containerd `containerd-config.toml.5.md`
- kata `docs/migrating-config-go-runtime-to-runtime-rs.md`
- kata `docs/kata-deploy-runtimeclasses.md`
- kata `docs/Limitations.md`
- kata `docs/how-to/how-to-use-kata-containers-with-firecracker.md`
- kata `src/runtime/config/configuration-fc.toml.in`
- kata `src/runtime-rs/config/configuration-rs-fc.toml.in`
- kata `src/agent/src/config.rs`
- kata `src/runtime/virtcontainers/fc.go`
- kata `versions.yaml`
- kata issues #12558, #12581, #11500
- <https://raw.githubusercontent.com/vercel/ai/main/architecture/sandbox-abstraction.md>
- <https://registry.npmjs.org/@ai-sdk%2Fsandbox-vercel>
- <https://api.github.com/repos/vercel/sandbox/commits/634b15d>
- <https://ai-sdk.dev/docs/ai-sdk-core/tools>
- firecracker `docs/device-api.md`
- firecracker `docs/snapshotting/snapshot-support.md`
- <https://vercel.com/docs/sandbox/pricing>
- <https://vercel.com/docs/sandbox/concepts/regions>
- <https://vercel.com/kb/guide/vercel-sandbox-vs-e2b>
- <https://vercel.com/docs/networking/bring-your-own-cloud>
- <https://vercel.com/docs/agent-harnesses/self-hosting>
- <https://eve.dev/docs/sandbox/custom-providers>
- <https://vercel.com/docs/sandbox/ecosystem/gemini-api>
