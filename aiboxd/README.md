# aiboxd

A production-shaped, **agnostic** hexagonal (ports & adapters) service extracted
from the proven Firecracker/Kata demo in `../demo`. The domain, the ports and the
use cases are real; a flag selects which adapters they run on.

## Table of Contents

* [Overview](#overview)
  * [Fake backend (default)](#fake-backend-default)
  * [Real backend](#real-backend)
* [Backends and route status](#backends-and-route-status)
* [Layers and the dependency rule](#layers-and-the-dependency-rule)
* [Domain](#domain)
* [The three drives](#the-three-drives)
* [Use cases](#use-cases)
* [The seven constraints](#the-seven-constraints)
* [Density and capacity](#density-and-capacity)
* [Testing](#testing)
* [Ingest strips privileged metadata, and refuses device nodes](#ingest-strips-privileged-metadata-and-refuses-device-nodes)
* [Running](#running)
  * [Flags](#flags)
  * [Driving a running daemon](#driving-a-running-daemon)
  * [VM assets](#vm-assets)
  * [Installing](#installing)
  * [Proving a guest, against a daemon already running](#proving-a-guest-against-a-daemon-already-running)
  * [The resume-spike](#the-resume-spike)
  * [Startup: the chroot-base lock and the orphan sweep](#startup-the-chroot-base-lock-and-the-orphan-sweep)
* [What is still fake or unwired](#what-is-still-fake-or-unwired)
* [What is deliberately absent](#what-is-deliberately-absent)
* [Contributions](#contributions)

## Overview

### Fake backend (default)

- **`-backend=fake` is the default, deliberately.** It wires the in-memory
  doubles, so the binary runs on any host with no root, no Firecracker and no
  network, which is what makes the conformance run reproducible.
  `aiboxd dev conformance` starts the binary with no `-backend` flag, and what
  that gate proves is the **wire layer**: the real `@vercel/sandbox` SDK's
  validators against responses the scripted doubles produce.

### Real backend

- **`-backend=real`** wires Firecracker + jailer, per-sandbox netns/TAP plus
  veth egress (NAT), the OCI artifact store and the kata agent. It needs root,
  the demo's assets, and two paths that have no default (`-chroot-base`,
  `-cache-dir`); every required path is checked before anything is constructed,
  and a missing one fails startup rather than falling back to the doubles. **It
  has completed a create.** A run on 2026-12-17 of the conformance suite's seven
  steps against `aiboxd -backend=real` as root (`-jailer`, `-firecracker`,
  `-kernel`, `-rootfs`, `-chroot-base=/var/lib/aiboxd-jail`,
  `-cache-dir=/var/lib/aiboxd-cache`); all seven returned OK (create, get,
  list, both command forms, stop), with create at 4,661 ms against 24 ms for
  the same suite on the doubles (measured). The suite now has nine steps (the
  explicit snapshot step and the declared-ports route step);
  `aiboxd dev conformance` passes 9/9. The real-guest suite (`make
  conformance-guest`) passed 32/32 including the stop/resume and snapshot
  round-trips, and `aiboxd/cmd/resume-spike` printed its PASS line. The run
  before it failed inside a booted guest (`vsock handshake failed … guest port
  1024`), so the real path was live. Create also got past the carrier wait,
  which is where a `vdb` the VMM could not open would have surfaced, so
  constraint 7's chown is no longer untested, though the failure mode it
  prevents stays derived rather than observed: a VMM that cannot open `vdb` is
  expected to die before it attaches the NIC, and the symptom is a carrier
  timeout, not a permission error. **That suite cannot prove a guest on its
  own**, because its two command assertions are the fake's own script. Guest
  identity is proved by a second suite instead: `make conformance-guest`, which
  requires `AIBOXD_URL` and never starts a server. "What is still fake or
  unwired" says what each proves, and what remains unproven. Full transcripts are
  in [docs/VERIFICATION.md](../docs/VERIFICATION.md).

Five adapters are real code rather than fakes:

- **`runtime/kata`** implements `sandbox.GuestAgent` (`WaitReady`, `Provision`,
  `Resume`, `Sync`) and `command.ExecAgent` (`Exec`) over ttrpc, speaking the
  kata-agent protocol, and `payload` builds the OCI spec and the
  `UpdateInterface`/`UpdateRoutes` messages. Beneath it, `kata/transport` is the
  ttrpc client (including `NewVsock`, which performs Firecracker's
  `CONNECT <port>` / `OK <hostport>` handshake before wrapping the connection)
  and `kata/protocols` holds the generated bindings (kata-containers 4.4.0;
  provenance in `protocols/doc.go`).
- **`runtime/firecracker`** implements `ports.Runtime`: it stages the jail
  (chowning the writable drive to the VMM's uid, which is constraint 7), writes
  `fc.json`, execs the jailer in the argument order `demo/jailer-net/run.sh`
  proved, takes the VMM's pid from the jailer's pid file rather than from the
  process table, and removes the jail tree on `Stop`, but only after confirming
  the pid is gone, because the tree is the evidence. It also owns both console
  log paths and the bounded log tails a failed boot quotes back.
- **`network`** implements `ports.Network`: a per-sandbox network namespace, a
  TAP owned by the uid the VMM runs as, a `LOWER_UP` wait after boot, and
  per-sandbox egress. Egress wires a veth pair into the namespace, gives it its
  own `/30`, sets `proxy_arp` on the namespace end, enables forwarding both
  inside the namespace and on the host, adds the host route back to the guest
  `/30`, and installs `FORWARD` ACCEPTs plus a `MASQUERADE` rule for that `/30`.
  The two `/30`s are distinct on purpose: the guest/TAP segment
  (`GuestIP & /30`) is what is forwarded and NATed, while the veth segment
  (`HostVethIP & /30`) is only the point-to-point link back to the host.
  Re-egress is idempotent: both rules are `-C`-probed before insertion so a
  duplicate cannot stack; a pre-existing host route on this same veth is
  tolerated while one on another device is a typed `ErrSubnetCollision`; and
  teardown **converges**: it deletes until `-C` reports the rule gone, bounded
  by `masqueradeDeleteCap`, so a host carrying historical duplicates loses all
  of them.
- **`artifacts`** implements `ports.ArtifactStore`. `Materialize` pulls the OCI
  image, applies its layers into a rootfs, packs a raw ext4 and caches it by
  ref; it never reports a writable, because its result is shared. `Writable`
  reflink-clones that ext4 per sandbox to
  `<cache-dir>/sandboxes/<sandboxID>/artifact.ext4`; on a filesystem without
  reflink it removes the partial destination and retries with
  `cp --reflink=never` as a full copy. The `-cache-dir` filesystem is probed at
  startup; an unsupported filesystem emits an advisory naming the directory and
  says the daemon will fall back to full copies, while a read-only or unwritable
  directory fails the probe with the underlying I/O error. `Preserve` renames it to `snapshot.ext4` on stop,
  `Reopen` reflinks a fresh writable from that preserved disk on resume,
  `DiscardWritable` removes only the writable, and `SweepTransient` collects
  sandbox/snapshot trees no record references. `Discard` removes the whole
  sandbox directory. `Release` is a documented no-op: the cache outlives the VM.
- **`inbound/daemon`** speaks the `@vercel/sandbox` wire contract, with the SDK's
  error envelope, status mapping and image map. **Every route in the table is
  bound to a handler**, so no route answers `501` from a nil handler: create,
  get, list, command, the two command recovery endpoints, `stdin`, `fs/write`,
  `fs/read`, `fs/mkdir` and `stop` are each served by an implementation. What the
  two backends disagree about is the **wiring**, not the table: the five
  guest-touching routes (`stdin`, `fs/write`, `fs/read`, `fs/mkdir` and
  `cmd/{cmdID}/kill`) are wired only under `-backend=real`, and under the
  default backend each answers a typed `501 not_implemented` from its handler's
  unset dependency. So a `501` from this
  daemon means "that route needs a guest and this backend has none", never "the
  daemon has no handler for it". "Implemented" means the route's own work
  (decoding, path resolution, bounds, payload) is built; `fs/write`, `fs/read`
  and `fs/mkdir` are guest-verified by `make conformance-fs` (13/13), and
  `stdin`, `cmd/{id}/kill` and `fork` have each been driven against a live guest
  on `-backend=real` once. The route-by-route
  table is in "Backends and route status".

The point of this module is to fix the *shape* of the service and to encode the
seven constraints the demo paid for: in the port contracts that carry them, and
in tests that pin the call order rather than only the outcome.

```
aiboxd/
  go.mod
  README.md
  internal/domain/          entities + value objects
  internal/domain/*/ports/           driven (outbound) interfaces only
  internal/domain/sandbox/usecase/             use cases; depends only on domain + ports
  internal/adapters/outbound/fake/   in-memory fakes for every port, with call recording
  internal/adapters/inbound/daemon/  HTTP adapter for the @vercel/sandbox wire contract
  internal/adapters/outbound/runtime/kata/   sandbox.GuestAgent + command.ExecAgent over ttrpc, plus payload builders
  internal/adapters/outbound/runtime/kata/transport/  ttrpc client + the vsock CONNECT/OK handshake
  internal/adapters/outbound/runtime/kata/protocols/  generated kata-agent bindings (kata-containers 4.4.0)
  internal/adapters/outbound/runtime/firecracker/  ports.Runtime: jailer + Firecracker, pid from the pid file
  internal/adapters/outbound/network/  ports.Network: per-sandbox netns + TAP + veth egress (NAT)
  internal/adapters/outbound/artifacts/  ports.ArtifactStore: OCI pull, ext4 artifact, reflink clone
  internal/adapters/inbound/cli/             CLI: the demo run, or -http to serve the API; -backend picks the adapters
```

## Backends and route status

`-backend` selects the adapters; it does not change the route table.

| `-backend` | `Runtime` | `Network` | `ArtifactStore` | `Agent` / `ExecStreamer` | `FileSystem` |
|---|---|---|---|---|---|
| `fake` (default) | `fake.NewRuntime` | `fake.NewNetwork` | `fake.NewArtifactStore` | `fake.NewAgent` / a scripted `fake.Streamer` | unset |
| `real` | `firecracker.New` | `network.New` | `artifacts.New` | `kata.NewAgent`, one object serving both ports | the kata agent |

Sources: `internal/composition/wiring/open.go` for the switch,
`internal/composition/wiring/wiring.go` for `Deps` construction and `fileSystem`
(fs/write, fs/read and fs/mkdir all go through the agent's `Exec`) and the
`ExecStreamer` selections. The fake's streamer is a two-step **script**
(`hello\n`/exit 0, then exit 7) that never reads the command, so under `fake`
a command reports the script rather than a shell's output.

Route status, from the table in
`internal/adapters/inbound/daemon/router_routes.go` and each handler's unset
guard:

| route | status | what it does |
|---|---|---|
| `POST /v3/sandboxes` | implemented | create |
| `GET /v2/sandboxes` | implemented | list; query key `project` |
| `POST /v2/sandboxes/sessions/{sessionID}/snapshot` | implemented | capture the session's disk as a snapshot and stop it; `{snapshot, session}` with `stopReason:"snapshot"` |
| `GET /v2/sandboxes/snapshots` | implemented | list created snapshots; `{snapshots, pagination}` |
| `GET /v2/sandboxes/snapshots/{snapshotID}` | implemented | one snapshot; `410 snapshot_not_found` if deleted or unknown |
| `DELETE /v2/sandboxes/snapshots/{snapshotID}` | implemented | delete it; `200` with `status:"deleted"`; second delete `410 snapshot_not_found` |
| `GET /v2/sandboxes/{name}` | implemented | get; query key `projectId`; plain GET reports `stopped`; `?resume=true` never answers `410`: `200` with `resumed:true/false`, `409 sandbox_not_resumable`/`sandbox_not_ready`, `422` stopping/snapshotting, `404` unknown |
| `PATCH /v2/sandboxes/{name}` | implemented | update; no field changes a running sandbox: unsupported fields are refused by name, an empty body returns the current sandbox |
| `DELETE /v2/sandboxes/{name}` | implemented | delete; optional `?deleteOrphanSnapshots=true`; refuses a running sandbox unless `force`, then purges artifacts |
| `POST /v2/sandboxes/{name}/fork` | implemented; served on both backends; **live-guest run covers a fork of a running source, stopped source not covered** | fork; source is the path segment, body is the create body minus source/architecture/credentials |
| `GET /v2/sandboxes/sessions` | implemented | session history list |
| `POST /v2/sandboxes/sessions/{sessionID}/cmd` | implemented | run a command: waiting form streams NDJSON, detached form returns JSON |
| `POST .../cmd/{cmdID}/stdin` | implemented; **501 under `fake`**; **live-guest verified** (17-byte write echoed back through `logs`, close delivers EOF) | offset probe / data write / close, over kata-agent `WriteStdin`/`CloseStdin`; needs a live guest |
| `POST .../cmd/{cmdID}/kill` | implemented; **501 under `fake`**; **live-guest verified for `SIGTERM`, other signals unverified** | explicit signal, body `{signal?}`, default `SIGTERM`; unknown command `404 command_not_found`; a command with no guest exec id bound refuses rather than signalling it |
| `GET .../cmd/{cmdID}` | implemented | finish marker; `?wait=true` on a running command is `409` |
| `GET .../cmd/{cmdID}/logs` | implemented | NDJSON replay of `{stream,data}` after a truncated stream |
| `POST .../fs/write` | implemented; **501 under `fake`**; **guest-verified by `make conformance-fs` (13/13)** | gzip'd tar + `x-cwd` → `mkdir -p` + chunked staging under `/tmp` + `mv -f` over `command.ExecAgent.Exec` |
| `POST .../fs/read` | implemented; **501 under `fake`** | `test -f` then `cat --` over `command.ExecAgent.Exec`, raw bytes as `application/octet-stream`, `404` for a missing file |
| `POST .../fs/mkdir` | implemented; **501 under `fake`** | `mkdir -p <resolved>` over `command.ExecAgent.Exec`, success body `{}` |
| `POST .../stop` | implemented | stop the session; `200`, idempotent; stale epoch `410 sandbox_stopped`; stopping/snapshotting `422`; a `Failed` sandbox is a cleanup retry: `200` when the idempotent teardown finishes, `409 sandbox_not_ready` while a step still fails, and the sandbox stays `Failed` |
| `POST .../extend-timeout` | registered, **refused** | `400 unsupported_parameter` (there is no session timeout to extend) |
| `POST .../network-policy` | registered, **refused** | `400 unsupported_parameter` (there is no per-session network policy) |
| `POST .../interactive` | implemented | body `{}` → `{url, token}` naming a real, dialable WebSocket on this daemon |
| `GET .../interactive/ws` | real upgrade, **no PTY** | RFC 6455 upgrade then a truthful not-implemented close |

The snapshot routes are registered **before** `GET /v2/sandboxes/{name}` because
lookup takes the first match; a sandbox named `snapshots` is therefore
unreachable by GET. A stopped-with-preserved sandbox's session routes answer
`410 sandbox_stopped` (the SDK's resume signal, which `withResume` answers with
`GET ?resume=true` and retries once); stopped-without-preserved or failed answer
`409 sandbox_not_resumable`. `POST .../stop` is the exception for a `Failed`
sandbox: it re-runs the idempotent cleanup (stop a resident VM, detach a
remaining netns/TAP, preserve, never discard, the writable), answers `200`
once the teardown finishes and `409 sandbox_not_ready` while a step still
fails; the sandbox stays `Failed` and resume stays a terminal `409`. The full
matrix is `conformance/FINDINGS.md` §8.1.1.

Every JSON request body is bounded at 1 MiB by `http.MaxBytesReader` in the
router (`RequestBodyMaxBytes`), applied after authorization and route
resolution so an unauthenticated or unroutable request keeps its `401`/`404`; an
over-cap body is refused `400 bad_request` (`request body exceeds 1048576
bytes`) as it is read, not buffered first. The three `/fs/` routes are exempt
from the JSON cap (`route.isFsRoute()`) and enforce their own: `fs/write` caps
its compressed gzip body at `guestfs.MaxBody` 256 MiB and its decompressed
stream at `guestfs.MaxTotal` 256 MiB and `guestfs.MaxEntry` 64 MiB; `fs/read`
and `fs/mkdir` cap their small JSON bodies at 64 KiB (`fsRequestMaxBytes`).

`501` has exactly two causes: a nil handler in the table, or a nil dependency
at the handler. **No route is in the first state today**: every row binds a
handler, so every `501` this binary emits comes from the second cause, i.e. an
unwired guest-facing dependency under `-backend=fake`. It is never a `404`, so
"we know this route and refuse it" cannot be read as "this URL is wrong".

**The surface mixes `/v3` and `/v2`** because the vendor's does: only create is
`/v3`, every other call is `/v2`. The list and get routes also disagree on
their query key (`project` versus `projectId`), and that inconsistency is
reproduced rather than tidied.

## Layers and the dependency rule

```
internal/adapters/inbound/cli ──▶ internal/domain/sandbox/usecase ──▶ internal/domain/*/ports ──▶ internal/domain
      │               │
      │               └──▶ internal/domain
      └──▶ internal/adapters/{outbound, inbound}

internal/adapters/outbound/fake ──▶ internal/domain/*/ports, internal/domain

internal/adapters/inbound/daemon ──▶ internal/domain/{command,sandbox}, and its
                              own subpackages (dto, handlers, httpx, router,
                              views; handlers is a thin root over shared plus
                              the sandbox/command/snapshot/fs feature packages;
                              handlers and views also depend on
                              internal/domain/{guestfs,snapshot} and
                              internal/shared/{image,kernel}).
                              Every production directory has a closed allow-list
                              and no subpackage imports the root:
                              TestDaemonImportsOnlyItsAllowedSlices
internal/adapters/outbound/runtime/kata ──▶ internal/domain/*/ports, internal/domain,
                           kata/transport, kata/protocols
internal/adapters/outbound/runtime/firecracker ──▶ internal/domain/*/ports, internal/domain
internal/adapters/outbound/network ──▶ internal/domain/*/ports, internal/domain
internal/adapters/outbound/artifacts ──▶ internal/domain/*/ports, internal/domain,
                                containerd/v2 pkg/archive, go-containerregistry, moby/sys/userns
internal/adapters/outbound/runtime/kata/transport ──▶ ttrpc (imports no aiboxd package)
internal/adapters/outbound/runtime/kata/protocols ──▶ generated bindings: protobuf, ttrpc, no ports, no domain
```

The arrows between `aiboxd` packages only point *inwards*. The domain slices
enforce that with per-slice import guards
(`TestCommandImportsOnlyStdlibAndAllowed`,
`TestGuestfsImportsOnlyStdlibAndAllowed`,
`TestSnapshotImportsOnlyStdlibAndAllowed`). For the sandbox slice,
`internal/domain/sandbox/tests/imports_test.go::TestSandboxImportsOnlyStdlibKernelAndImage`
reads every non-test file layer by layer (root, `model`, `ports`, `store`,
`usecase`) and enforces a closed per-layer allow-list: stdlib `context`,
`errors`, `fmt`, `sort`, `strconv`, `strings`, `sync` and `time`; the shared
value objects `internal/shared/kernel` and `internal/shared/image`; and only the
slice's own layers, each in one downward direction. It fails on `os/exec`, `net`,
`net/http`, `syscall`, `aiboxd/cmd`, or anything outside the layer's set.

`ports.Machine` is one interface with four methods: `Ref`, `ConsoleLogs`,
`VsockPath` and `GuestNetwork`. The vsock channel once lived on a separate
`ChannelMachine` that embedded `Machine`; that was deleted, because `Agent.Exec`
receives a `Machine` and the channel is exactly what it cannot do without.
`sandbox.GuestAgent` has four methods: `WaitReady`, `Provision`, `Resume`,
`Sync`, with `Provision` kept separate from `WaitReady` because it is not
idempotent; `command.ExecAgent` adds `Exec`.

## Domain

`Sandbox` is the aggregate root. Its state can only move through
`(*Sandbox).Advance`, which consults the transition table:

```
Pending      → Booting | Failed
Booting      → Ready | Stopping | Failed
Ready        → Stopping | Snapshotting | Failed
Stopping     → Stopped | Failed
Snapshotting → Stopped | Failed
Stopped      → Booting
Failed: terminal
```

`Stopped → Booting` is the **resume** move: a stopped sandbox is no longer
terminal, so a session route on a stopped session answers `410 sandbox_stopped`
and the SDK's `withResume` resumes (`GET ?resume=true`) and retries once. Each
resume advances the session epoch, so the wire session id describes one boot
rather than one name. `Snapshotting → Stopped` is the explicit-capture path
(`POST …/sessions/{id}/snapshot`): the capture stops the session with
`stopReason:"snapshot"` and keeps its writable rootfs. `Failed` is the only
terminal state.

An illegal move returns a `*sandbox.TransitionError` carrying both ends (and
unwrapping to `sandbox.ErrInvalidTransition`) and **leaves the aggregate
untouched**. There is no setter for `State`.

Value objects:

- `MemoryMiB`: `sandbox.MinMemoryMiB = 256`. Measured, not estimated, and the
  measurement is the citation: `demo/jailer-net/run.sh --mem 256` was run twice
  on this host; both runs' guest consoles contained
  `Reached target kata-containers.target`, and the second reported
  `PASS: guest reached kata-containers.target after 3s`. 2 GiB was the prior
  working value, and 512 MiB failed once in an earlier session. Rejection names
  the minimum. This is a floor on ONE guest, not a density ceiling: density is
  decided by whichever of four host bounds runs out first, and `-max-sandboxes`
  is the only bound the daemon enforces; see "Density and capacity". An
  unconfigured daemon holds no sandboxes at all, so this floor cannot be what
  caps it; it may only move on a new measurement.
- `VCPUs`: `>= 1`.
- `ImageRef` is parsed by `ParseImageRef` from the right: the digest, then the
  last `:` after the last `/` as the tag, then a first component that looks like
  a host as the registry. A tag and a digest together are refused with
  `ErrImageRefTagAndDigest`, and a bare `host:port` is a port rather than a tag.
  A URL scheme (`http://…`, `https://…`, `oci://…`) is rejected with an error
  that names the scheme, because that is the mistake callers actually make.
- `UserGroupPolicy`: `GIDRoot` (the default) or `GIDFromUID`, deciding the gid
  for an image whose `User` names only a uid. Selected by `-gid-policy` or
  `AIBOXD_GID_POLICY`, validated at startup, and carried through to the
  container spec and to the artifact's working-directory owner; see "What is
  still fake or unwired" for how far that reaches.

## The three drives

A boot has three file-backed devices and they are not interchangeable. Two come
from flags; the third is minted per sandbox from the OCI image. This is the thing
a reader gets wrong first, because "rootfs" names two different files here.

| device | `ports.Artifact` field | supplied by | what it is |
|---|---|---|---|
| kernel | `KernelPath` | `-kernel` | the guest kernel, written to `boot-source.kernel_image_path`. An OCI image carries no kernel blob, so it cannot be derived from the ref |
| `vda` | `RootFSPath` | `-rootfs` | the **kata guest rootfs** (the erofs image), booted read-only as the root device; the boot args are `root=/dev/vda ro rootfstype=erofs` |
| `vdb` | `WritablePath` | no flag, minted per sandbox | the ext4 **packed from the OCI image**, reflink-cloned per sandbox by `ArtifactStore.Writable`; opened read-write |

`ImagePath` is the ext4 `Materialize` packed from the OCI image. It is the clone
**source**, never a boot device: it is shared by every sandbox from that ref, so
booting it read-write would let one sandbox write into another's filesystem
(`boot/config` rejects a writable equal to the rootfs for that reason). `-rootfs`
is therefore not "the image"; it is the guest OS, and the image is what lands on
`vdb`.

The wiring is `-kernel`/`-rootfs` → `artifacts.Config.KernelPath` /
`GuestRootFSPath` → `Materialize`'s `Artifact` → `BootSpec`. `WritablePath` is
set only by `Writable`, and `Materialize` returns it empty on purpose: the port
says a path minted there would be one disk shared by every sandbox from the image.

The assertions are deliberately two-sided:
`TestBootSpecCarriesTheKernelAndTheGuestRootFS` and
`TestBootSpecDoesNotUseTheImageAsTheRootFS` pin the app's hop, while
`TestArtifactSeparatesTheGuestRootFSFromTheImage` and `TestWritableIsPerSandbox`
pin the store's. The second app test states the reason: "the image is not the
rootfs" alone would also pass with an empty `WritablePath`, which is exactly the
state that hid the bug.

## Use cases

`CreateSandbox` runs the proven order and compensates in reverse:

```
Materialize → Writable → Attach → Boot → Carrier → WaitReady → Provision → Ready
```

`Writable` sits between `Materialize` and `Attach`: the per-sandbox clone is
minted once, before the VM exists, so a failure there unwinds the completed
`Materialize` (`Release`) and nothing is booted (`TestCreateFailsWhenWritableFails`).

`Carrier` sits after `Boot` because a TAP has no carrier until a process holds
its tun fd, and that process is the VMM. `WaitReady` is a liveness gate and
`Provision` creates the guest sandbox and its containers exactly once, in that
order: provisioning an agent that has not answered health would send creation
RPCs into a guest that may not be serving, and a repeat would re-send what the
guest rejects for duplicate ids.

Every completed step is a side effect. A failure at any step rolls back the
steps before it **in reverse order**, then marks the aggregate `Failed`:

| failure at   | compensation                                                |
|--------------|-------------------------------------------------------------|
| `Materialize`| none (no side effect)                                       |
| `Writable`   | `Release`                                                   |
| `Attach`     | `Release`, `Discard`                                        |
| `Boot`       | `Detach`, `Release`, `Discard`                              |
| `Carrier`    | `Stop` + drop the handle, `Detach`, `Release`, `Discard`     |
| `WaitReady`  | `Stop` + drop the handle, `Detach`, `Release`, `Discard`     |
| `Provision`  | `Stop` + drop the handle, `Detach`, `Release`, `Discard`     |

`Discard` is last in the unwind, and it runs even when `Stop` failed: the clone
is per sandbox, so `Release` (which is per ref) cannot remove it, and a
`Failed` sandbox is terminal, so no later stop will come for it.

`internal/domain/sandbox/tests/create_test.go::TestCreateSandboxCompensation`
asserts the exact call sequence for every row except a failure of `Writable`
itself, through a shared recorder, not just the outcome; that row is pinned by
`TestCreateFailsWhenWritableFails`, which asserts the sandbox is `Failed` and
nothing booted. A compensation error does not abort the remaining compensations
(a failed `Stop` must not leak the netns); every compensation error is joined
into the returned error.

A sandbox that ends `Failed` releases its machine handle:
`TestCreateSandboxFailureReleasesTheMachineHandle` asserts the ref is no longer
resolvable through `Deps.Machines`, so failed creates do not accumulate resident
handles. `StopSandbox` does the same on the success path
(`TestStopSandboxDropsTheMachineHandle`).

`ExecProcess` requires `Ready`: anything else is `domain.ErrNotReady` and the
agent is never called. A non-zero guest exit is a *result*, not an error.

### A command runs as the image's `User`, not as root

The identity is resolved once, during provisioning, by the same
`image.ImageConfig.UserIDs` call that builds the container's init process, and
is carried on `ports.Command.UID`/`.GID`; every later exec is stamped with it by
`Machines.withUser`. Both exec paths build their request through the shared
`ExecProcess`, which sets `Process.User` from them: the unary call site and the
streaming one. Historically `ExecProcess` hardcoded `User{UID: 0, GID: 0}`, so
the container honoured `USER` while every command ran as root; an unprivileged
image could have its files rewritten and its commands escalated through `fs/*`
and `cmd/*`. The zero value is still `0:0`, which is what an image declaring no
`USER` actually asks for. `internal/domain/command/tests/exec_user_test.go` and
`internal/adapters/outbound/runtime/kata/tests/exec_user_test.go` pin the
resolution and the copy into the request.

That identity is the *user*, and only the user: see "Ingest strips privileged
metadata" for what it does **not** fix (no user namespace; the full capability
set including Ambient).

`StopSandbox` moves `Ready|Booting → Stopping → Stopped`, and is **idempotent**:
stopping a `Stopped` sandbox returns nil and touches nothing
(`TestStopSandboxIsIdempotent` asserts the absence of side effects on the second
and third call). From `Ready` it syncs the guest, calls `Runtime.Stop`, drops
the handle, then `Network.Detach`, then **`Artifacts.Preserve`** (the writable
is renamed to the resumable snapshot, not discarded) and settles the aggregate
with `SettleStop` (`TestStopPreservesWritableAndDoesNotDiscard` pins the order).
From `Booting` there is no consistent filesystem to keep, so the writable is
**`Discard`ed** and the sandbox settles `Stopped` with `WritablePreserved` false
(`TestStopFromBootingDiscardsWhatItBuilt`). A runtime-stop failure leaves the
disk untouched and the handle resident, and marks the sandbox `Failed`; `Failed`
is terminal for resume but **not** for cleanup, so a later `StopSandbox` on it
retries the idempotent steps (stop a surviving machine, detach the remaining
attachment, preserve the disk if not already preserved) and never discards it
(`stop_failed_cleanup_test.go`). A sandbox that never got a machine ref is
detached without a `Stop`, because there is nothing to stop.

## The seven constraints

These shape the port contracts; each is referenced from the port or interface
whose contract it encodes. Constraints 1, 2, 3 and 7 are implemented by
`internal/adapters/outbound/runtime/firecracker` and
`internal/adapters/outbound/network`; 6 is split between `Network.Attach`
(administrative flags) and `Network.Carrier` (post-boot `LOWER_UP`), which
`CreateSandbox` calls after `Runtime.Boot`. Constraint 2 is enforced fail-closed
by `Boot`: after the jailer's pid file names the VMM and before a machine is
returned, `CheckConfinement` runs as a post-start verification over `/proc`; a
failure kills the VMM, removes the staged tree and fails the boot. `Stop` does
not run it, because Stop must stay safe for an already-exited VM. The check
validates the sandbox id, requires the pid to be alive and not the daemon,
matches the process uid/gid to the configured run uid/gid, requires a non-root
uid and a mount namespace distinct from `/proc/self/ns/mnt`, and checks the jail
config is visible through `/proc/<pid>/root` with the host tree unreachable. 4
and 5 are carried by the `Agent`/`BootSpec` contract, but the kata adapter gates
readiness on a `grpc.Health` check after the vsock handshake rather than on the
console, so console scanning and ANSI stripping are exercised by no code here.

### 1. A jailed process's pid comes from the jailer's pid file

The jailer writes the jailed child's pid to
`<chroot-root>/<exec-file-basename>.pid`. The jailer **parent's** own argv
contains every post-`--` argument, so `pgrep -f -- "--config-file /fc.json"`
matches the parent too, and can return multiple pids: a single-value
assignment captures a list. Pid discovery must prefer the pid file (validated
with `kill -0`); any pattern-matching fallback may only accept a candidate for
which `/proc/<pid>/root/fc.json` exists.

*Encoded in:* `ports.Machine.Ref`: the domain stores an opaque `MachineRef`
and documents that a real adapter must take that pid from the pid file.

### 2. Confinement is asserted functionally, never by a readlink string

Do not compare `readlink /proc/<pid>/root` against an expected path: that
string depends on mount-namespace visibility, and on one failing run it printed
`/` for a correctly chrooted child (cause unexplained, deliberately not
asserted on). Assert instead that the jail's config **is** visible through the
process root (`/proc/<pid>/root/fc.json` exists), that the host tree is **not**
(`!/proc/<pid>/root$ROOT`), that the uid matches the run uid, and that
`/proc/<pid>/ns/mnt` differs from `/proc/self/ns/mnt`.

*Encoded in:* `ports.Runtime.Stop` doc comment, and
`firecracker.Runtime.CheckConfinement`, which `Boot` runs after the pid file
names the VMM and before returning a machine; it measures reachability, uid/gid
and mount-namespace identity rather than a path string, and a failure fails the
boot after killing the VMM and removing the tree. The startup sweep's ownership
proof is the second enforcement of this constraint: `sweep/ownership.go` states
the rejection and builds the proof from `/proc/<pid>/root` reachability and
`/proc/<pid>/exe` identity instead. See "Startup: the chroot-base lock and the
orphan sweep".

### 3. A TAP must be owned by the uid the VMM runs as

`TUNSETIFF` returns `EPERM` for a process lacking `CAP_NET_ADMIN` in the netns
that owns the TAP. The kernel's unprivileged attach path requires the device
owner uid to equal the caller's euid, so the TAP must be created as
`ip tuntap add <dev> mode tap user <uid>` where `<uid>` is exactly the jailer's
`--uid`. A root-created TAP with no owner leaves the unprivileged VMM with only
a privileged path it does not have, and Firecracker dies with
`Open tap device failed: … Operation not permitted`.

*Encoded in:* `ports.Network.Attach` doc comment and `ports.BootSpec.Network`.

### 4. The guest console may land on the VMM's stderr

With `--config-file`/`--no-api` and `"serial": {"serial_out_path":
"/serial.log"}`, the console was observed in the jailer's stderr redirect
(`fc-stderr.log`) while `serial.log` stayed 0 bytes for the whole boot. Cause
unexplained; the config was deliberately not changed. Consequence: readiness
detection must scan **both** files, not assume the configured one.

*Encoded in:* `ports.BootSpec.ConsoleLogPaths` carries **jail-relative file
names only** (`fc-stderr.log` and `serial.log`), and the adapter is what maps
each name to a base. The two do not share one: `serial.log` is `serial_out_path`
and lives inside the jail root, while `fc-stderr.log` is the jailer's own stderr
and lives beside `root/` in the sandbox directory. The name is validated as a
bare file name, so an absolute path or anything with a separator is rejected
before the VMM starts and a caller cannot point the scanner at a file the VMM
never writes (`TestConsoleLogPathsRejectHostPaths`,
`TestConsoleLogPathsNameTheFilesTheVMMWrites`). `ports.Machine.ConsoleLogs`
returns what the adapter resolved, in the order given to `Boot`, and
`TestCreateSandboxBootSpecCarriesArtifactsAndAttachment` fails if fewer than two
names reach `Boot`.

### 5. systemd colour-codes the readiness marker

Matching the boot marker requires ANSI-stripped text. The marker substring
itself survives the codes, but a byte-equal comparison of the line does not.

*Encoded in:* `sandbox.GuestAgent.WaitReady` doc comment.

### 6. A TAP reports NO-CARRIER until a process holds its fd

An unattached TAP reports operstate DOWN / `NO-CARRIER` even when
administratively up, so a pre-boot assertion that reads carrier is a guaranteed
false failure. Pre-boot checks must inspect the **administrative flag list**
(`UP` inside the `<...>` group of `ip -o link show dev <if>`). Post-boot,
carrier must be asserted via `LOWER_UP` matched exactly (`,LOWER_UP,`), not as a
substring and never via the `UP` token, which is present unconditionally.

*Encoded in:* `ports.Network.Attach` doc comment (pre-boot administrative
flags) and `ports.Network.Carrier` (post-boot `LOWER_UP`).

### 7. A drive the VMM opens read-write must be owned by the VMM's uid

`demo/jailer-net/run.sh` states it outright: "Firecracker opens vdb read-write
as `$RUN_UID` inside the jail, so the artifact must be owned by that uid --
root:root 0644 cannot be opened for writing." The VMM opens a non-read-only
drive READ+WRITE **while parsing its config**: Firecracker's block-device setup
configures the drive with `.write(!is_read_only)`. A `root:root 0644` staged `vdb`
is therefore `EACCES` for the VMM, which exits before it ever attaches the NIC.

That last clause is the load-bearing part, and the reason this is written down:
**the symptom is a TAP carrier timeout, not `EACCES`.** The carrier wait is the
first post-boot gate, and `LOWER_UP` is set only while a process holds the tun
fd, so a VMM that died on the drive reports as "the VMM did not attach to the
NIC". The permission error survives only in `fc-stderr.log`, and create's
compensation deletes the sandbox directory that holds it, which is what
`boot/diagnose.go` exists to explain. A staged `vdb` that is not chowned
therefore fails as a network timeout that points at the guest, not as a
permission error you can read.

*Encoded in:* `firecracker.stage` chowns the staged writable to
`Config.RunUID:Config.RunGID`, and only that file: the kernel and `vda` are 0444
and read-only for the VMM, so giving them away would only remove the staging
process's own readability. `Config.Chown` is the injection seam because the test
process has no `CAP_CHOWN` to another uid;
`TestStageChownsTheWritableToTheVMMUser` asserts the path, uid and gid, and
`TestStageDoesNotChownTheReadOnlyImages` asserts the other two are left alone.

## Density and capacity

How many sandboxes a host can hold is not one number. Four separate bounds can
run out, and the daemon enforces exactly one of them.

| bound | where it lives | enforced? | how to raise it |
|---|---|---|---|
| available RAM | `/proc/meminfo` `MemAvailable` / `-mem` | no, reported | more memory, or a smaller `-mem` |
| file descriptors | `RLIMIT_NOFILE` hard limit / descriptors per sandbox | **yes, at startup** | `LimitNOFILE=` in the systemd unit, or `ulimit -Hn` |
| neighbour table | `/proc/sys/net/ipv4/neigh/default/gc_thresh1..3` | no, reported only | `sysctl -w net.ipv4.neigh.default.gc_threshN=…` |
| `-max-sandboxes` | the flag or the config file | **yes, per create** | the flag |

`aiboxd status` prints the `sandboxes` and `capacity` rows for the configuration it
resolved, and adds the derived `nofile`, `memory` and `binding` rows only when a
capacity is configured or `-verbose` asks for the long form: an unconfigured
daemon states the absence once rather than printing three zeros. `binding` names
whichever of the first three allows the fewest sandboxes at the current values,
and says `unknown` when a factor could not be read. Nothing about this block moves
the exit code: a capacity the host cannot hold is a fact for the operator, not a
fault in the daemon, and the startup preflight is where a real refusal happens.

### `-max-sandboxes`

An admission number, never derived. `0` (the default) is uncapped, and it is
the default so the limit is inert until an operator states one; a daemon that
invented a cap from a snapshot it read once would refuse creates for a reason
nobody configured. The check runs at the top of `CreateSandbox`, before anything
is provisioned, and at the limit the HTTP API answers **503**
`{"error":{"code":"sandbox_capacity_exhausted",…}}`.

**The client sees up to three POSTs, not one.** `@vercel/sandbox` retries every
5xx through `with-retry.js` (defaults `retries: 2, factor: 2`), and a refused
create is a 5xx. A 4xx would not be retried, and a 503 is what the retry logic
treats as transient, so one refused `Sandbox.create` can arrive three times.
Nothing here is idempotent across those attempts: each is refused at admission,
so a retry cannot create a sandbox, but an operator watching request logs must
expect the repeat.

### `-vmm-no-file` and `-vmm-no-file-ceiling`

The jailer sets the VMM's own descriptor limit. `-vmm-no-file=0` (the default)
**derives** it as `min(the daemon's hard RLIMIT_NOFILE, -vmm-no-file-ceiling)`,
where the ceiling defaults to `1048576`. The derivation exists because the two
processes must not be sized independently: an fd budget the daemon cannot itself
sustain fails at the moment a guest needs it. Startup cross-checks the result and
refuses a jailer limit **above** the daemon's hard limit, naming both numbers and
both flags; equal is legal.

### The neighbour table is advisory, and its per-sandbox count is an estimate

The `gc_thresh*` values are read, never written. This daemon does not own the
host's kernel parameters, and silently raising a host-wide sysctl on behalf of
one process is not a thing it does. When the table looks too small the startup
preflight prints the exact `sysctl -w …` line and starts anyway.

The per-sandbox entry count behind that comparison is **3, and it is an estimate,
not a measurement**: a veth peer plus the default gateway a TAP-only guest
resolves through. What a guest actually talks to decides the real number. Every
message built from it says "estimate", and `binding` inherits that label.

## Testing

```
cd aiboxd
go test -count=1 ./...   # no root, no Firecracker, no network (unix sockets in t.TempDir())
go vet ./...
gofmt -l .               # must print nothing; `make fmt` fails otherwise
```

From the repo root, `aiboxd dev check` runs the fast gate (`fmt vet test
test-demo check-protos layout-guard cover`), where `make cover` measures
aggregate statement coverage over production packages with `-coverpkg` (generated
kata protocols excluded) and fails below the 82.0% floor. `make check-full` adds
`make race` (needs CGO/gcc) and `make test-userns` (needs `unshare` with
unprivileged user namespaces).

`go.mod` has **six** direct requirements:

| Module | Used for |
|---|---|
| `github.com/containerd/ttrpc` | message framing, stream ids, `Client.Call`: the kata-agent transport |
| `google.golang.org/protobuf` | the generated agent message types |
| `github.com/containerd/containerd/v2` | **`pkg/archive` only**: applying an OCI diff tar (whiteouts, hardlinks, xattrs, ownership). It also *can* create device nodes, which is why ingest has to refuse them; see "Ingest strips privileged metadata" |
| `github.com/google/go-containerregistry` | **OCI pull only**: registry token exchange, manifest-list selection, per-blob digest verification |
| `github.com/klauspost/compress` | **`zstd` only, and `internal/adapters/outbound/host/assets` ONLY**: decompressing the kata release archive (`kata-static-<v>-<arch>.tar.zst`, amd64 or arm64), which has no gzip fallback. No package in the daemon imports it; it was already an indirect dependency of `containerd/v2` before being promoted, so promoting it changes no build graph. The alternative is shelling out to a `zstd` binary, which makes asset provisioning depend on a tool the operator may not have and cannot pin |
| `github.com/moby/sys/userns` | the user-namespace predicate, used by the ingest artifact tests, whose arbitrary-uid `chown` needs that privilege. It is **not** a control on device nodes: ingest refuses those itself, on every host |

Three different counts get quoted for this module, and they measure three
different things. All three here are measured on this tree with `go 1.27.5`:

| Count | Value | How |
|---|---|---|
| Direct requires | **6** | `go.mod`'s first `require` block; the second block is marked `// indirect` throughout |
| Modules actually compiled into the binary | **18** | `go list -deps -f '{{if .Module}}{{.Module.Path}}{{end}}' ./...`, deduped; unchanged under `-test` |
| Modules in the build list | **232** | `go list -m all`; 232 unique paths, no duplicates |

**214 of the 232 are never imported.** They are not choices made here: they are
the requirement set of `containerd/v2` and `go-containerregistry`, which declare
`cgroups/v3`, `go-cni`, `cri-api`, `k8s.io/*`, `otel`, `opa`, `bbolt`, `runc` and
the rest whether or not a single package is used. No unimported module is a
separate direct choice, and the build list carries no `replace`, no retraction
and no duplicate version.

The count that matters (for what ships in the binary, for CVE triage of linked
code, and for what `go version -m` reports) is **18**, not 232. The build list
is already module-graph-pruned: the `go 1.27.5` directive is ≥ 1.17, so only the
transitive closure of the 6 direct requires is listed, and `go.sum` (185 lines)
holds only the modules that were needed.

Eighteen linked modules is the cost of not hand-writing a tar extractor and a
registry client: `containerd/v2` contributes `pkg/archive`'s dependency chain,
and `go-containerregistry` its auth, transport and OTel ones. Neither is
hand-written because both operate on untrusted input: a whiteout-aware
extractor and a digest-verifying registry client are exactly where a
reimplementation fails silently.

**containerd appears only as `pkg/archive`**: no `/v2/client`, no daemon, no
CRI, no containerd socket. The position is unchanged: containerd is an ingestion
**library** here and never a manager; the extraction is a function call, not an
RPC.

Most tests are table-driven with `t.Run` subtests. Some suites drive real
infrastructure instead. The transport and kata-adapter tests start a genuine
`ttrpc.Server` on a unix socket inside `t.TempDir()` (for the adapter, behind a
listener that speaks the real `CONNECT`/`OK` handshake), so framing, protobuf
encoding and status encoding are exercised rather than mocked. The HTTP tests
wire a real `app.CreateSandbox` against the fakes and compare the bodies with
the golden fixtures in `internal/adapters/inbound/daemon/testdata/`. Finally,
`internal/adapters/outbound/fake` records call labels into a shared `Recorder`,
so ordering assertions are made across adapters.

## Ingest strips privileged metadata, and refuses device nodes

Extraction is containerd's, but it is not trusted to leave the tree safe. Every
layer's diff tar is applied with `archive.Apply`, and ingest then **sanitises the
finished tree before it is packed**, so what enters the shared cache is already
stripped:

1. **`setuid`/`setgid` are cleared**, on files and directories, by
   `StripPrivilegedMetadata`. The sticky bit is preserved, so a `01777` `/tmp`
   does not become `00777`.
2. **`security.capability` is removed**. The scope of the removal is exactly
   that one attribute, **not** all of `security.*`: the host's renderer labels
   the tree with `security.selinux`, and removing that either fails with `EPERM`
   or destroys the label the host put there. `security.ima` and `security.evm`
   cannot be created through this pipeline in the first place. The syscall is a
   raw `lremovexattr` because nothing else in the store needs an xattr API.
3. **Character and block device entries are refused** with the typed
   `ErrDeviceNodeInImage`. The refusal is raised at the **layer header**, inside
   `applyLayers`' `archive.WithFilter` callback, before containerd can `mknod`
   anything, so it does not depend on whether this host permits `mknod`, nor on
   whether the host is in a user namespace (where containerd instead drops
   device entries silently and without error). The post-apply walk keeps an
   inode-level backstop that unlinks the node before returning the error, so no
   failure path can leave a device node on the host.

The order is fixed: strip runs on the finished tree and `pack` runs after it, so
the ext4 that is cached (and every reflink clone of it) never carried the
metadata. And the reason matters as much as the mechanism: **a hostile image
must not be able to place privilege-gaining metadata on a rootfs shared by many
sandboxes.** With no user namespace at the container level, inode uid 0 is the
guest kernel's real root, so a `setuid`-root binary in an image would be a
genuine escalation for the unprivileged user that image declares.

This closes the `setuid` vector only. **Two gaps are unchanged and are not
mitigated by any of the above:** the container spec uses **no user namespace**
(its namespaces are `mount`, `ipc` and `uts` only), and the **full capability
set, Ambient included, is still applied** to the container process and to every
exec. Nothing here should be read as "the sandbox is hardened".

*On testing:* `mknod` is `EPERM` on this host (SELinux Enforcing, no
`CAP_MKNOD`, inside `unshare -r` or not), so no test creates a real device node.
`TestIngestRefusesCharDevice` therefore exercises the production decision
function `sanitiseEntry` directly with the mode `Lstat` reports for a char and a
block device, and `TestIngestRefusesCharDeviceThroughTheBuild` injects the
refusal through the `store.strip` seam to pin build's failure path. Both the
unlink before the error and "a real node is refused in a real image" are
**code-path-verified only**: reported as a coverage gap rather than claimed as
tested.

The user-namespace requirement is real, and `go test ./...` alone does not
cover it: the artifact tests need to `chown` to arbitrary uids to preserve layer
ownership, so outside a user namespace they **skip** rather than fail (run
`unshare -r go test ./...`). A green `go test ./...` on a host without that
privilege is therefore a subset, not the whole suite. `make test` is plain
`go test -count=1 ./...`; `make test-userns` is the wrapper that runs it inside
`unshare -r`, and it fails rather than silently skipping when `unshare` is
missing. Inside `unshare -r` only uid 0 is mapped, so chown to the jailer's
1000:1000 returns EINVAL: the boot config tests probe that and fall back to the
`Config.Chown` seam, while ownership stays asserted by `stage_chown_test.go`.
The snapshot cleanup test injects its cleanup failure through
`snapshots.CreateWithCleanup` instead of relying on a chmod 0555 directory
(uid 0 has `CAP_DAC_OVERRIDE`).

The hand-rolled alternative was **considered and not taken**, and the reason is
a trade, not a proven outcome: no prototype exists and none was measured, so
nothing is claimed about how it would have performed. What is claimed is the
failure mode avoided: roughly 500 lines of framing and codec whose bug is a
wrong field number silently mis-encoding guest configuration.

The six-module set is stated in `go.mod` and nowhere else: no test reads it and
fails on a new direct require, so it can grow by an ordinary `go get`. Read the
first `require` block when the count matters rather than trusting it to a guard.
Indirect requires are not counted here, because they follow from the direct
graph.

## Running

```
aiboxd run -backend=fake
```

`-config` may be written before or after the command:
`aiboxd -config /etc/aiboxd/config.toml run` and
`aiboxd run -config /etc/aiboxd/config.toml` are equivalent. Precedence, highest
first: command-line flags, then the environment, then the `-config` file, then
the built-in defaults. `run` and `config` have no default config path, and
`AIBOXD_CONFIG` is never read; the daemon-client verbs and `status`
auto-discover `/etc/aiboxd/config.toml` when it exists and no explicit `-config`
is given (an explicit flag wins).

`aiboxd config -config PATH [-json]` validates a config file **offline** (no
daemon, no environment, no run flags and no host reads): it does not stat the
assets, open the log file or touch the token file. `-config` is required and has
no default path (`config` does not auto-discover `/etc/aiboxd/config.toml`),
and `AIBOXD_CONFIG` is never read. It parses the same strict TOML subset as
`run` and prints the values the file actually set, sorted, with `auth-token`
always `(redacted)`. `-json` emits `{"config":…,"values":{…},"log":{…}}` and
omits `log` when there is no `[log]` table. Exit 0 valid, 1 file/config error,
2 usage.

### Flags

Every flag that exists under either backend, the `-backend=real`-only flags,
`-dns` resolution and the `-vmm-uid`/`-vmm-gid` pairing are tabulated in
[docs/OPERATIONS.md](../docs/OPERATIONS.md#flags). The essentials:

- `-backend`: `fake` (default) or `real`; an unknown value fails startup.
- `-image` (`alpine:3.20`), `-mem` (`sandbox.MinMemoryMiB`, 256), `-vcpus` (1),
  `-exec` (`/bin/sh -c true`).
- `-http`: API listen address (e.g. `127.0.0.1:8081`); empty runs the in-process
  demo. `AIBOXD_HTTP` is consulted when unset. The daemon-client verbs read the
  same chain (with `/etc/aiboxd/config.toml` auto-discovered when present and no
  explicit `-config` is given) and dial `127.0.0.1:8081` when none supplies an
  address.
- `-auth-token`: the shared bearer token. `AIBOXD_AUTH_TOKEN` is consulted when
  unset; if none of flag, env or config supplies one, `run` generates 32 random
  bytes and persists them `0600` at the token file, printing only the path. A
  live `aiboxd install` pre-creates that file as `root:aiboxd` `0640`, so
  members of the `aiboxd` group can run client verbs without `sudo` or
  `AIBOXD_AUTH_TOKEN`. Group membership is privileged: `aiboxd` members can
  read the token and therefore hold the daemon's full bearer credential,
  root-equivalent API access, since the API creates and drives root-privileged
  sandboxes; treat it like the `docker` group and add only trusted users.
  An existing file is reused byte-for-byte. There is no
  unauthenticated mode and no default token; an explicitly empty value is an
  error. The value is never logged.
- `-token-file`: resolution order `-token-file`, `AIBOXD_TOKEN_FILE`, the config
  file's `token-file` key, then `/var/lib/aiboxd/token`. Moving it off
  `/var/lib/aiboxd` means its directory must exist and be root-owned.
- `-gid-policy` (`root` or `from-uid`), `-image-map`, `-dns` (repeatable,
  comma-separated, `127.0.0.0/8` skipped from `/etc/resolv.conf`; when that file
  yields only loopback nameservers the daemon falls back to
  `/run/systemd/resolve/resolv.conf`, and an absent, unreadable or loopback-only
  fallback keeps the existing startup error; explicit loopback from `-dns`,
  `AIBOXD_DNS` or the config is refused with `ErrSystemdResolvedStub`).
- `real` only, required with no default: `-chroot-base` and `-cache-dir`.
  Put `-cache-dir` on a reflink-capable filesystem (Btrfs, or XFS with
  `reflink=1`; ext4, overlayfs and tmpfs do not support reflink). The startup
  preflight probes the directory and warns when it cannot reflink; per-sandbox
  disks fall back to full copies, while a read-only or unwritable directory
  still fails startup. Also
  `-jailer`, `-firecracker`, `-kernel`, `-rootfs`, `-netns-dir`
  (`/var/run/netns`), `-assets-dir` (`/usr/share/aiboxd/assets`), `-vmm-uid`,
  `-vmm-gid`.

The daemon's own help is the manual page: `aiboxd help`, `aiboxd <command> -h`.
Each is rendered from the same flag registrations the binary parses, so an option
cannot be documented without existing. Bare `aiboxd` prints the full help on
stdout and exits 0; a bare group (`sandbox`, `sandbox-dev`, `fs`, `sdk`,
`assets`) prints its group page on stdout and exits 0; an unknown top-level
command prints a `Did you mean this?` suggestion block when one is close, then
the usage page, and exits 2; an unknown group verb (`sandbox foo`, `fs foo`,
`sandbox-dev foo`) or `help` argument prints the error and the group or usage
page without a suggestion block, and exits 2. Daemon-client command help pages
(and `status -h`, which adds `-quiet`) show only the connection flags (`-http`,
`-auth-token`, `-token-file`, `-config`) plus the command's own flags; `run -h`
shows the daemon's `RUN OPTIONS`, and the root page shows `GLOBAL OPTIONS` and
`RUN OPTIONS`. `(required)` markers appear only on the root page and `run -h`.

### Driving a running daemon

`aiboxd sandbox-dev …` is **in-process** and **fake-backend only**: the sandbox
it creates lives in that one invocation, so a later call starts with an empty
list, and `-backend=real` is refused with a clear error because a real VM must be
owned by the running daemon. The daemon clients are the opposite: they are
**clients** of a running daemon, over its HTTP API
(`internal/adapters/outbound/client`), so they see the sandboxes the daemon
holds. They are the top-level verbs (`create`, `list`, `get`, `exec`, `stop`,
`start`, `stdin`, `logs`), the `fs` group (`fs write`, `fs read`, `fs mkdir`)
and the `sandbox` group:
`aiboxd sandbox create|ls|inspect|exec|logs|start|stop|delete|stdin|help` (aliases
`list`/`ps` → `ls`, `get` → `inspect`; `delete` takes `-force` for a running
sandbox and `-orphan-snapshots` to remove its snapshots with it). The top-level verbs remain shortcuts to
the same daemon verbs; `ps` (→ `list`) and `inspect` (→ `get`) are hidden
top-level aliases. The address comes from `-http`, then `AIBOXD_HTTP`, then the
config file's `http`, then the default `127.0.0.1:8081` (the address the example
config and the unit use), so a plain `aiboxd list` reaches a daemon started
there. The config file is `/etc/aiboxd/config.toml` when it exists and no
explicit `-config` is given; an explicit `-config` (before or after the command)
wins, and `AIBOXD_CONFIG` is never read. The credential comes from `-auth-token`,
then `AIBOXD_AUTH_TOKEN`, then the config file, then the token file `run`
generates (path from `-token-file`, then `AIBOXD_TOKEN_FILE`, then the config
file's `token-file` key, default `/var/lib/aiboxd/token`). The token is sent to
whatever listens at the resolved address, the default included: on a shared host
treat `127.0.0.1:8081` as daemon-owned, since a local process that binds it while
the daemon is stopped receives the credential.

```
aiboxd create -image alpine:3.20                      # prints the id alone on stdout
aiboxd list                                           # NAME / STATUS / SESSION table
aiboxd get sb-1                                       # labelled detail, or -json
aiboxd exec sb-1 -- /bin/sh -c 'uname -a'             # streams output; exits with the command's status
aiboxd stop sb-1                                      # nothing on stdout; confirmation on stderr
aiboxd start sb-1                                     # resume a stopped sandbox; prints the new session id

# a daemon on another host or port: -http, or AIBOXD_HTTP, wins over the default
aiboxd list -http 192.0.2.10:8081

# detached command: the id alone on stdout, confirmation on stderr. -stdin
# attaches stdin metadata (data is written later with `aiboxd stdin`); -json
# prints the command object. Both require -detach.
cmd=$(aiboxd exec -detach -stdin sb-1 -- /bin/sh -c 'read line; echo "$line"')
printf 'hello\n' | aiboxd stdin sb-1 "$cmd"             # -no-close leaves stdin open; -json prints {command,bytesWritten}
aiboxd logs sb-1 "$cmd"                                 # stdout records to stdout, stderr to stderr; -json raw NDJSON

# fs: -source defaults to - (stdin); a relative PATH requires an absolute -cwd;
# -mode is octal (default 0644)
printf 'hello\n' | aiboxd fs write sb-1 /vercel/sandbox/hello.txt
aiboxd fs read sb-1 /vercel/sandbox/hello.txt           # raw bytes, no added newline
aiboxd fs mkdir sb-1 /vercel/sandbox/sub
```

`NAME` is the sandbox name; `CMDID` is the command id printed by `exec -detach`
(not the sandbox name). `aiboxd fs -h` shows the group page. `list -q` prints
one id per line and nothing else, `-json` prints the daemon's own response, and
a refusal prints the daemon's code (`sandbox_not_found: …`,
`sandbox_capacity_exhausted: …`) rather than an HTTP status. `stdin`, `logs`,
`fs write`, `fs read` and `fs mkdir` exit 0 on success, 1 on a daemon/IO failure
and 2 on a usage or config failure; `exec -detach` exits 0 started, 1 failure,
2 usage; a waiting `exec` keeps the guest exit-status pass-through. Under
`-backend=fake`, `stdin` and `fs write`/`read`/`mkdir` answer
`501 not_implemented` and exit 1: they need `-backend=real`. `create`, `list`,
`get`, `exec`, `stop`, `start`, `logs` and `exec -detach` work against `fake`.

`aiboxd completion bash|zsh|fish` prints a dynamic shell completion script for
bash, zsh or fish. Each script is a thin wrapper around the hidden `aiboxd
__complete` helper: commands, group verbs, aliases, flags and closed value lists
(`bash|zsh|fish`, `-backend=fake|real`) come from the same tables the binary
parses, and file/directory flags emit `:file`/`:dir` directives. Sandbox names
are queried lazily from the running daemon for the verbs that take one (`get`,
`exec`, `stop`, `start`, `stdin`, `logs`, `sandbox inspect`/`exec`/`stop`/
`start`/`stdin`/`logs`, and `fs write`/`read`/`mkdir`) using the normal
`-http`/token/config chain with a short timeout; an unreachable daemon or a
missing token yields no candidates and exit 0. `__complete` is hidden from help
and never renders a help page. Load a script in the current shell with:

```sh
source <(aiboxd completion bash)
source <(aiboxd completion zsh)     # or write it to $fpath as _aiboxd
aiboxd completion fish | source
```

A missing or invalid shell exits 2. `-config` is accepted and ignored, and
`aiboxd completion -h` shows the command's manual page. `aiboxd install` and
packaging do not install completion files.

**Why `-backend` defaults to `fake`.** The default is what
`aiboxd dev conformance` exercises: it starts the daemon with a `-config` file
and no `-backend`, so the default must be the one that needs no assets, no root
and no jailer. A default of `real` would make the conformance run a
host-dependent test: it would pass only where the assets happen to be installed,
and fail with a missing-asset message that says nothing about the wire layer
being tested.

**What `aiboxd dev conformance` proves.** It builds the binary, starts it on a
temporary config, and drives the Vercel Sandbox API end to end through 9 steps:
create, the declared-ports route check (`Sandbox.routes` + `domain(3000)`), get,
list, runCommand (stdout and a non-zero exit), stop, the stop/resume
round-trip (`410 sandbox_stopped` → SDK `withResume` → `GET ?resume=true` → retry
once, new session epoch), and the explicit-snapshot lifecycle (capture, get,
list, create-from, delete with `410 snapshot_not_found` and a scoped delete).
It proves the HTTP surface and the use cases behind it against the scripted
`fake` adapters. It does **not** prove a guest booted: that needs `-backend=real`,
a jailer, a kernel and a Kata rootfs, and is a separate, host-specific run.

### VM assets

Four of the six paths `RealAssetProblems` checks are downloadable files; the
paths above are the defaults the code expects, and `aiboxd assets fetch` fetches
them there. `assets/` **is gitignored**, so these are reproduced by the
provisioner, never committed.

The four paths derive from `-assets-dir` (default `/usr/share/aiboxd/assets`),
resolved once after the flag/env/config chain. They are **not** relative to the
working directory, so `systemctl start` and `sudo` work without chdir.

The pinned assets support **amd64 / x86_64 and arm64 / aarch64**: Firecracker
ships x86_64 or aarch64 binaries and the Kata archive is amd64 or arm64, each
with its own pinned hashes. `aiboxd assets` selects the release spelling and
hashes for the host architecture and refuses any other with an error naming the
observed and supported architectures. Packaging metadata, CI and real arm64
bring-up remain separate follow-ups.

| file | what it is for | source |
|---|---|---|
| `firecracker-v1.17.0-x86_64` or `firecracker-v1.17.0-aarch64` | the VMM the jailer execs (`-firecracker`); its basename names the jail and the pid file | Firecracker release v1.17.0 |
| `jailer-v1.17.0-x86_64` or `jailer-v1.17.0-aarch64` | the jailer that sets up the chroot and drops privileges (`-jailer`) | same release |
| `vmlinux.container` → `vmlinux-6.18.62-211` | the guest kernel (`-kernel`), booted as a raw bzImage on amd64 or a PE-format ARM64 Image on arm64 | kata-containers 4.4.0 static tarball |
| `p1.erofs` | the **shared read-only `vda`** (`-rootfs`): the kata guest rootfs, booted `root=/dev/vda ro rootfstype=erofs` | kata-containers 4.4.0 static tarball |

- Firecracker: <https://github.com/firecracker-microvm/firecracker/releases/tag/v1.17.0>
- Kata: <https://github.com/kata-containers/kata-containers/releases/tag/4.4.0>

`aiboxd assets` is a group of the one binary, not a second program and not a
shell recipe: `aiboxd assets fetch` (which `make assets` wraps), `aiboxd assets
status`, `aiboxd assets verify`, `aiboxd assets clean`. The erofs cannot be
fetched from a URL: it has to be **carved out of partition 1** of
`kata-containers.img`, which is what the provisioner does; the carve is verified
byte-identical to a known-good file.

Every installed asset is committed durably: temp file, `fsync`, rename, then
`fsync` of the destination directory, and the archive and symlink renames use
the same sequence (the directory `fsync` ignores `EINVAL`/`ENOTSUP`).

The `p1` in `p1.erofs` is the partition number. `kata-containers.img` is an MBR
disk image whose partition 1 (type `0x83`, first LBA 6144, 190464 sectors =
97,517,568 bytes) is an erofs filesystem. Attaching the image whole fails
(`docs/FEASIBILITY.md`, `cannot find valid erofs superblock`); the carved
partition boots. The provisioner (`internal/adapters/outbound/host/assets`)
parses the MBR, streams the partition out, and checks for the erofs magic
`0xE0F5E1E2` at offset 1024 **before** installing. The result is byte-identical
to a known-good `p1.erofs` (verified 2026-12-18).

The erofs itself is the kata guest OS (systemd + kata-agent + rustjail) and is
shared by every sandbox; it is copied into each jail, never cloned or written.
It cannot be built here: that needs kata's osbuilder toolchain.

The writable `vdb` is **not** an asset. It is generated at runtime from the OCI
image by `internal/adapters/outbound/artifacts/ingest/build.go` (layers →
`mkfs.ext4 -d`) and reflink-cloned per sandbox.

The two other paths `RealAssetProblems` checks are **not** fetched:
`-chroot-base` and `-cache-dir` are required directories with no default that
`aiboxd install` creates under `-state-dir` (put `-cache-dir` on a
reflink-capable filesystem for cheap clones, otherwise full copies are used).
`-netns-dir` is not an asset: it is created by `run` if absent and it can.

Nothing else from the kata tarball is installed: OVMF/edk2 `.fd`, `System.map-*`,
`vmlinuz-*`, the initrds and `kata-containers*.img` have no code reference.
Firecracker boots with `--no-api` and direct kernel boot, so there is no
firmware stage.

### Installing

`aiboxd assets fetch` populates `assets/` at the repo root, but the daemon's
compiled-in default is `/usr/share/aiboxd/assets` (pinned by
`TestDefaultAssetsDirIsTheInstalledTree`), and `contrib/aiboxd.service` passes it
absolutely on `ExecStart`. `aiboxd install` is the step that puts it there:

```
aiboxd install                                  # PREFIX=/usr/local, DESTDIR=
aiboxd install -destdir /tmp/stage               # same tree under /tmp/stage
aiboxd install -prefix /usr -assets-prefix /srv/aiboxd/assets
aiboxd install -backend real                     # write backend = "real" into config
```

It writes the binary (0755), the systemd unit generated from the embedded
`contrib/aiboxd.service` (`<BINARY>`, `<CONFIG_PATH>`, `<ASSETS_DIR>`
substituted), `config.toml.example`, `config.toml` on first install only, the
**five** assets (~138 MB, not the 1.3 GB of `assets/`) and the state
directory with `jail/` and `cache/` subdirectories (0755). `-state-dir`
(default `/var/lib/aiboxd`) and `-log-file` (default `/var/log/aiboxd.log`) set
the paths written into the generated config example and first-install
`config.toml`: `[log] file`, `token-file`, `chroot-base`, `cache-dir`,
`assets-dir` and `firewall-backend` are always active, and `backend` is `"fake"`
or `"real"` from `-backend` (default `fake`; any other value is refused).
`firewall-backend` is the detected host frontend: `"iptables"` when `iptables`
is installed, else `"nft"` when `nft` is, else `"auto"` with a warning on
stderr, and that case never fails the install. All layout paths
(`-prefix`, `-unitdir`, `-configdir`, `-assets-prefix`, `-state-dir`,
`-log-file`) must be absolute, clean, non-root paths without `..` segments or
quotes, backslashes and control characters, and must resolve inside `-destdir`
when set; invalid values are refused before any write. `install` creates the
state, jail and cache directories (0755) through its filesystem seam, refusing
a symlinked component under `-destdir`. An existing `config.toml` is edited in
place, not replaced: `install` updates `assets-dir` (when it still holds a value
an earlier install recorded) and `backend` (when you passed `-backend`), inserts
`firewall-backend` when the file has no such key (an operator's value is never
overwritten), and preserves every other line, comment and key byte for byte. It
is idempotent,
durable (temp file, `fsync`, rename, directory
`fsync`), and fails before writing anything if any of the five is absent, but
it only `Lstat`-checks presence and does not hash-verify: run
`aiboxd assets verify` first.

A live install (no `-destdir`) also creates the `aiboxd` group idempotently
(`groupadd --force`), pre-creates `<state-dir>/token` as `root:aiboxd` mode
`0640` (or fixes an existing token's owner and mode, preserving its contents),
prints a `sudo usermod -aG aiboxd <user>` instruction on every live install
(joining the group is the one-time step; then re-login or `newgrp aiboxd`), and
enables and restarts the service: `systemctl enable <unit
path>`, `systemctl daemon-reload`, then `systemctl restart aiboxd.service`. A
missing `groupadd` or `systemctl` warns and continues; any other failure fails
the install. **`aiboxd` group membership is privileged:** members can read
`/var/lib/aiboxd/token` and so hold the daemon's full bearer credential,
root-equivalent API access, since the API creates and drives root-privileged
sandboxes. Treat it like the `docker` group and add only trusted users.
`-destdir` skips all of these live steps (no systemd, group or token work, and
no root required), so packaging stages files only; a package
that wants group access must create the `aiboxd` group itself and set the token
`root:aiboxd` mode `0640`.

`make uninstall` on a live system stops and disables `aiboxd.service` before
removing the eight installed files and runs `systemctl daemon-reload` after; a
`-destdir` uninstall makes no systemctl calls. It keeps config, state and log,
and leaves the `aiboxd` group in place.
`aiboxd uninstall --purge` (or `make uninstall-purge`) also removes
`<configdir>/config.toml` (default `/etc/aiboxd/config.toml`), the state
directory recursively (token, jail, cache) and the log file; those default to
`/var/lib/aiboxd` and `/var/log/aiboxd.log`, and `uninstall -state-dir` /
`-log-file` override them (the `make` wrapper uses the defaults). Relative,
root, `..` and TOML-unsafe paths are refused before any removal, and every
installed path and purge target must resolve inside `-destdir` when it is set.
Symlinked components under `-destdir` are refused during purge. All removals honor
`-destdir`, the asset root and parent directories are kept, missing paths are
ignored, and symlinks are removed as links without traversal. `-config` is
accepted but ignored, so purge uses `-configdir`, `-state-dir`, `-log-file` and
the defaults and does not discover custom log or state paths from a config file.
The `aiboxd` group is left in place even with `--purge`.
`-assets-dir` is the daemon's root; `-assets-prefix` (default
`/usr/share/aiboxd/assets`) is where the five land.

Host runtime tools for `-backend=real` (`ip`, `iptables` (or `nft` when
`iptables` is absent), `sysctl`,
`cp --reflink=always` with `cp --reflink=never` fallback, `mkfs.ext4` from
e2fsprogs >= 1.43.3, `systemd`),
the full install table, what is deliberately not copied, and the checksum/TOFU
provenance (Kata publishes no checksum file; `p1.erofs` is carved from partition
1 of `kata-containers.img` and is not a tarball member) are in
[docs/OPERATIONS.md](../docs/OPERATIONS.md#installing). The `../packaging/`
Debian and Arch templates list those dependencies and stage assets at build time;
they are templates, not a tested package build.

### Proving a guest, against a daemon already running

The demo and `aiboxd dev conformance` both run on the doubles by default. To ask a
real guest what it is, start the daemon privileged with `-backend=real` (the
flags in [docs/OPERATIONS.md](../docs/OPERATIONS.md#flags), plus `-http` and
`-auth-token`), then point the guest
suite at it:

```
AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> make conformance-guest
```

Both halves are mandatory. The daemon will not start with `-http` and no token,
and `conformance/guest.mjs` refuses to run without `AIBOXD_AUTH_TOKEN`, naming
the variable: it sends the value as the SDK's `token` option, which reaches the
wire as `Authorization: Bearer <token>`; the daemon accepts no other header,
query parameter or scheme. The token is read verbatim, never trimmed, so the
daemon's value and this variable must match byte for byte; it is never printed.
It requires `AIBOXD_URL` and never starts or builds a server, so there is no
self-contained variant and no fake backend can satisfy it. It prints each
observed value, exits non-zero on any failed assertion, and stops every sandbox
it created on every exit path.

### The resume-spike

`aiboxd/cmd/resume-spike` is a standalone proof harness for the stop/resume path
on a real guest. It boots a sandbox, writes a marker in the container rootfs,
reads `boot_id` and `/etc/resolv.conf`, flushes the guest filesystem with a
bounded `/bin/sync`, stops the VM (`Runtime.Stop` + `Network.Detach`, keeping the
writable), boots a **second fresh VM** on the same preserved disk, re-runs the
Provision RPC sequence, and asserts the marker is byte-identical, `boot_id`
changed, `exec` works, the container rootfs is intact and the resolver is
present. The flush is mandatory: `Stop` SIGKILLs the VMM, so unflushed writes die
in page cache (the first real run lost its marker exactly this way).

Build it with `make resume-spike` from the repo root, or `go build
./cmd/resume-spike` in `aiboxd/`. The binary takes its flags directly (it
accepts no `-config`): `-backend=fake|real` (default `fake`), `-assets-dir`,
`-jailer`, `-firecracker`, `-kernel`, `-rootfs`, `-chroot-base`, `-cache-dir`,
`-netns-dir` (default `/var/run/netns`), `-dns` (repeatable or comma-separated),
`-gid-policy`, `-image` (default `alpine:3.20`), `-memory`, `-vcpus`,
`-test-id` (default `resume-spike`), `-vmm-uid` and `-vmm-gid` (default 1000).
`-backend=real` needs root, KVM, the VM assets, `-chroot-base` and `-cache-dir`.
The `fake` backend proves the flow and assertions on any host; only a real run
retires kata-agent's behaviour on an existing rootfs.

A real run observed a byte-identical marker, a changed `boot_id`, `sync=ok`,
`exec="ok"` with a non-empty container rootfs, and an unchanged
`/etc/resolv.conf`; it printed:

```
PASS marker-persisted boot-id-changed exec-ok
```

The full verbatim run is in
[`conformance/FINDINGS.md`](../conformance/FINDINGS.md) §8.4.

### Startup: the chroot-base lock and the orphan sweep

Shutdown does not stop sandboxes: `Boot` starts the jailer with
`SysProcAttr{Setsid: true}`, so the VM does not share the daemon's session.
On `-backend=real` sandbox and snapshot records are persisted and reloaded at
startup (see below), but a persisted record is bookkeeping, not a running
process; under `-backend=fake` `Repo` stays ephemeral. A restarted daemon
therefore starts on top of whatever the previous life left behind. `Pdeathsig`
was considered and **rejected as insufficient**: `PR_SET_PDEATHSIG` is cleared
across `execve` and the jailer `execv`s into the VMM. Instead, before
`net.Listen`, the real backend restores persisted state and runs the startup
artifact sweep with the restored live sets, then takes the lock and performs the
jail sweep and netns reconcile in order:

1. **The lock.** `-backend=real` takes `LOCK_EX|LOCK_NB` on
   `<ChrootBase>/.aiboxd.lock` and holds it for the process lifetime; a second
   daemon pointed at the same base fails to start: it does not warn and does
   not wait. When the holder is a systemd service the error is
   `aiboxd is already running as a systemd service (pid N); use systemctl status aiboxd or systemctl restart aiboxd (lock: <path>)`
   (or the equivalent naming another unit); otherwise it is
   `another aiboxd holds the chroot base lock: <path>` (`ErrLockHeld`).
   `-backend=fake` takes no lock and creates no lock file. `aiboxd status`
   probes the same lock read-only with a non-blocking shared lock; a root-owned
   0644 lock probed by a non-root uid reports held with an unknown holder
   rather than "not running".
2. **The sweep**, under that lock. `Runtime.SweepOrphans` reads one level,
   `<ChrootBase>/<exec-base>/`, and never walks deeper. Per jail there are three
   verdicts: remove without signalling (no pid file / not alive / zombie);
   `SIGKILL` then 2 s `awaitGone` then remove (ownership **proven**); or **keep,
   log one line, never signal** (ownership not proven).
3. **The netns reconcile**, still under the lock and after the jail sweep:
   `netns-*` handles whose nsfs inode no `/proc/<pid>/ns/net` holds are deleted;
   an unstat'able handle is kept, and an unreadable `/proc` aborts the reconcile.

A pid is signalled only if **all three** probes prove ownership:
`/proc/<pid>/root/fc.json` stats, `/proc/<pid>/exe` reads back as the jail's
copy of the configured binary, and `/proc/<pid>/root/serial.log` stats. Each
failure has its own named error; the proof reads `/proc` only. The signal is a
single pid, never a process group. A sweep error is logged and startup
continues; a lock error fails startup. On success the log is one summary line
per step (`startup sweep: %d jail(s) removed, %d orphan(s) killed, %d kept` and
`startup netns reconcile: %d netns handle(s) removed, %d kept`). Under
`-backend=fake` none of this runs.

Whether a `SIGKILL`ed daemon's `Setsid` VMM genuinely survives at the kernel
level is **not established here**; the sweep is correct either way. The full
detail (the verdict table, the probes, the netns inode-matching rule and the
`Attach` `EEXIST` rule) is in
[docs/OPERATIONS.md](../docs/OPERATIONS.md#startup-the-chroot-base-lock-and-the-orphan-sweep).

## What is still fake or unwired

"The adapter exists" and "a test on this host exercises it" are different
claims, and they are stated separately here. Detailed evidence and failure
histories are in [docs/VERIFICATION.md](../docs/VERIFICATION.md).

- **The default backend is the doubles.** Under `-backend=fake` every port is
  served by `internal/adapters/outbound/fake`: no Firecracker process is started,
  no jailer is invoked, no netns or TAP is created and no ext4 artifact is built.
  The fake artifact store invents its paths under `/fake/artifacts/` and models
  the split the real store has (`Materialize` reports no writable, `Writable`
  mints one per sandbox), so a per-ref call cannot be mistaken for a per-sandbox
  disk; the fake machine derives a vsock path that binds nothing. The command
  route is served here too, but from a two-step script rather than from a shell.
- **`-backend=real` is wired, and it has completed a create against a real
  microVM.** The selection itself is covered by tests:
  `TestStreamSelectionFollowsTheBackend`, `TestFileSystemIsWiredForTheRealBackend`,
  `TestVMIDsFeedBothAdapters`, `TestBackendRealRequiresAssets`, but those assert
  configuration and call order, not a boot. A privileged run of the conformance
  suite's steps all returned OK against `-backend=real`, with
  `Sandbox.create` at 4,661 ms against 24 ms on the doubles; the suite now has
  nine steps and `aiboxd dev conformance` passes 9/9. **What that does not
  prove is guest identity from the assertions**: the suite's two command
  assertions are `echo hello` and `sh -c "exit 7"`, which are exactly what the
  fake's script
  answers. Guest identity is proved by `conformance/guest.mjs` via
  `make conformance-guest`: it requires `AIBOXD_URL`, never starts or builds a
  server, needs no model or provider key, and can only be pointed at a
  `-backend=real` daemon. A run on 2026-12-17 returned 10/10 (the suite then);
  the suite has since grown to 32 steps including stop/resume and snapshot
  round-trips and passed 32/32. The original five assertions and both sandboxes'
  differing `boot_id`s (`b57c5975-…` against `6422f28f-…`) are in
  [docs/VERIFICATION.md](../docs/VERIFICATION.md#make-conformance-guest-3232).
  The persistence assertion is deliberately no stronger than cross-exec
  visibility: **do not assert an attribution we do not manage**: the step does
  not run `df -P /`, because what the guest mounts `vdb` as is Kata's storage
  layout, not an aiboxd property. Nothing here claims the writable disk, the
  device, the filesystem type, or that a write reached disk rather than a cache.
  `make agent-demo` is the model-chosen counterpart: on 2026-12-18 a model wrote
  a 441-byte file (`7 67 441`) into a real guest in 4 steps, and its `uname -a`
  run returned the guest identity `Linux sb-2 6.18.62 #1 SMP Tue Nov 17 12:01:13 UTC 2026 x86_64 Linux` with exit 0. That run predates the move to random
  sandbox ids, so it shows a sequential `sb-2`; a real-backend id today is
  `sb-` plus sixteen random characters. The demo fails the run if the model skips the tool or if a
  result matches the script for a command that could not produce it. The
  conformance suite still cannot tell the two backends apart. The adapters' own
  suites still run without root: the Firecracker tests write a stub jailer script
  into `t.TempDir()` and the network tests substitute `network.Config.Runner`.
- **`kata.Agent` has talked to a real kata-agent: for create, for commands and
  for the filesystem routes.** `WaitReady` and `Provision` reached a booted guest
  (create does not return without both). `Exec` is the part with re-runnable
  evidence: `make conformance-guest` issues `uname -sr`, `uname -a`,
  `echo <per-run token>` and `cat <boot_id>` through `runCommand`, plus a write
  and a separate read-back: the token written to `/aiboxd-writable-probe` came
  back byte-identical (`aiboxd-persist-1797538230551-2whp5ek2`, the 2026-12-17
  run), which is visibility across two execs in one sandbox and not a claim
  about where the bytes live. The doubles cannot mimic any of these: they ignore
  the command and answer `hello\n`/exit 0. Its own tests still use a stub
  `AgentService` behind a real `CONNECT`/`OK` handshake and real ttrpc, which
  exercises framing, protobuf encoding and status encoding, not a guest.
  `fs/write`, `fs/read` and `fs/mkdir` all reach the guest through this same
  `Exec` path and were exercised on a live guest by `make conformance-fs`
  (13/13). `stdin` is the fourth guest path, and it has a live-guest run of its
  own: a detached command received a 17-byte write from a separate client and its
  log carried the line back, so the agent's `WriteStdin`/`CloseStdin` is no
  longer a code-path-only claim. Frame and payload shapes are still pinned
  separately by the stub-agent tests, which stop at the agent boundary and cannot
  prove guest behaviour either way. Narrower gaps stay in
  [docs/VERIFICATION.md](../docs/VERIFICATION.md#stdin-verified-against-a-live-guest).
- **`fs/write` is guest-verified by `make conformance-fs` (13/13): the bytes
  land at the requested path inside the container.** `deliverFiles` runs every
  install through `command.ExecAgent.Exec`, the same mechanism `fs/mkdir` and
  `fs/read` use; `ports.FileWriter`, its `WriteFiles` builder and the kata
  `CopyFile` adapter method are gone. One exec message cannot carry 64 MiB, so
  `guestfs.FileWriteCommands` chunks each entry: each chunk is bounded by the
  kernel's per-argument limit `MAX_ARG_STRLEN` (131,072 bytes), the chunks are
  staged under `/tmp`, and the target is installed with one `mv -f`.
  `make conformance-fs` (2026-12-18, sandbox `fs-proof-1797633642742-m7ee`)
  drove the real SDK's `fs.writeFile`, `fs.readFile` and `fs.mkdir` against
  `-backend=real` and passed 13/13: the 1040-byte write matched the guest's
  `md5sum` and `wc -c`; the 200,000-byte write was larger than one chunk
  (`guestfs.PayloadMax` = 98,031 bytes), exercised the 3-chunk staging under
  `/tmp` + `mv -f` rename, and matched the guest's `md5sum`
  (`6b97b51c82a3b6527cf89ebb6f420651`) and `wc -c` (`200000`); `fs.readFile`
  returned the text and the Buffer byte-identically; `fs.mkdir` created a
  missing nested directory the guest saw. In that image
  (`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) the rootfs is one
  ext4 filesystem on `/dev/vdb`, shared by `/tmp`, `/vercel/sandbox` and every
  normal container path (`/home`, `/root`, `/var`, `/etc`, `/usr`, `/opt`,
  `/run`, ...), so the `/tmp` staging → `mv -f` rename is same-mount for those
  paths (measured 2026-12-19); the only separate mounts are the pseudo/tmpfs
  ones (`/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm`, `/dev/mqueue`), and a
  target on one of those (e.g. `/dev/shm`) would be cross-device from `/tmp` and
  is not covered. That is scoped to the measured image and layout, not every
  possible mount or path. The route was **100% dead** before the first fix (it
  composed `/run/kata-containers/rootfs/…`, then `kataSharedDir + path`, which
  reached the guest's shared dir but not the container, since
  `CreateContainerRequest.SharedMounts` is never assigned); that mechanism is
  deleted. `make agent-demo` (2026-12-18, 4 steps) is consistent: the model's
  first `write_file` landed at `/vercel/sandbox/notes/README.md`, created the
  missing parent itself, and the guest's `ls -l`/`cat`/`wc -l -w -c` reported
  441 bytes and `7 67 441`. Full history and transcripts:
  [docs/VERIFICATION.md](../docs/VERIFICATION.md#fswrite-history-and-scope).
- **`stdin`, `fs/read` and `fs/mkdir` are implemented but belong to the guest
  backend: every `501` they answer is a fake-backend symptom.** All three are
  registered AND bound, each with a handler: `stdin` over `ports.StdinWriter`,
  `fs/read` and `fs/mkdir` over `command.ExecAgent.Exec`. `serveHTTP` calls
  `SetStdinWriter` and `SetFileSystem` only when `stdinWriter`/`fileSystem`
  return non-nil, which is `-backend=real` only; under `fake` the unset branch
  answers `501 not_implemented`, and the CLI clients `aiboxd stdin` and
  `aiboxd fs write|read|mkdir` exit 1. `fs/read` and `fs/mkdir` are
  guest-verified by `make conformance-fs` (13/13): the guest saw the
  1040-character text and 200,000-byte Buffer read back, and the nested directory
  created by `fs.mkdir` (`test -d` exit 0). `stdin` has also run against a live
  guest on `-backend=real`: a detached `sh -c 'read line; echo GOT:$line'`
  received 17 bytes from a separate client process on a connection of its own —
  the command came from an earlier invocation — and its logs carried
  `GOT:hello-from-stdin` back, so a fresh connection is shown to reach a command
  it did not start; a detached `cat > FILE; echo …` completed when the close
  arrived, so the close reached the guest as EOF; and a second write to that
  now-closed command was refused route-side with `command_stdin_unavailable`,
  which is a statement about the closed command, not about the dial. The
  stub-agent tests still pin framing and payload fields — they stop at the agent
  boundary, not at a guest. What the live run does not observe is how kata-agent
  keys those processes in its own state; that stays a documented hypothesis.
- **Resume and snapshots are filesystem-only; records persist locally on the
  real backend.** A stopped sandbox resumes from its preserved writable rootfs,
  and an explicit snapshot captures that rootfs as an immutable copy other
  sandboxes can be created from. Neither restores memory: each resume and
  create-from-snapshot boots a fresh VM (the guest `boot_id` changes, the clock
  jumps to the new boot). On `-backend=real`, sandbox and snapshot records are
  persisted as two atomic versioned JSON manifests under `<cache-dir>/state/`
  (`sandboxes.json`, `snapshots.json`; temp file + `fsync` + `rename` +
  directory `fsync`) and loaded before the startup artifact sweep, which gets
  the restored live sets. On restart, non-settled sandboxes (`Pending`,
  `Booting`, `Ready`, `Stopping`, `Snapshotting`) are reconciled to `Failed`
  with `machineRef` 0 and live network handles cleared (address metadata kept);
  `Stopped`/`Failed` keep their state. A corrupt manifest fails startup before
  the sweep. `-backend=fake` remains ephemeral, and command logs/ledger stay
  ephemeral. The backing store is still a single-daemon cache, not shared
  storage. Sync on stop and on capture is best-effort, so a crash between the
  last guest write and the bounded `sync` can lose that write. Limits: a legacy
  stopped entry (stopped before resume existed, or without a preserved disk)
  answers `409 sandbox_not_resumable`; `persistent:true` is `400
  unsupported_parameter`; there is no CLI snapshot subcommand (snapshots are
  SDK/HTTP only); the internal `meta.json` beside a snapshot's disk carries
  `sizeBytes:0` (the API record carries the true size). A stopped-with-preserved sandbox's session routes
  answer `410 sandbox_stopped` and resume on `?resume=true` (`GET ?resume=true`
  never answers `410`: `200` with `resumed:true/false`,
  `409 sandbox_not_resumable`/`sandbox_not_ready`, `422` while stopping or
  snapshotting, `404` unknown); the four snapshot routes and create-from-snapshot
  serve `conformance/FINDINGS.md` §8.1.1. `fork` and `cmd/{id}/kill` are
  registered routes; `fork` is served on both backends, and `cmd/{id}/kill`
  answers `501 not_implemented` under `fake`, which leaves its use case unset.
  Both have run against a live guest: a fork of a running source with no
  preserved disk answered `200`, the new sandbox reported `running` with its own
  session, and a command in it ran on the guest — from the base image, since a
  running source has no preserved disk to copy, which is the documented rule and
  not a defect; a fork of a stopped source has no recorded run and is not
  covered. On the kill side, `{"signal":15}` and an empty body (the `SIGTERM`
  default) each answered `200` with the command object, and the target's log
  output never advanced past its first line. A signal other than `SIGTERM` is
  still unverified. Neither route has a conformance step;
  mounts, regions and network policy have no implementation (unknown create
  fields are `400` because unknown fields are rejected).
- **`-gid-policy` reaches the payload builders; no guest has consumed it.** It
  travels on `sandbox.CreateCommand.GIDPolicy` → `ports.GuestSpec.GIDPolicy` →
  `kata.CreateContainerFromImage`, and into `artifacts.Config.UserGroupPolicy`
  so the artifact's default working directory is owned by the same user. It
  decides **only the gid for an image whose `User` names a bare uid**: an
  explicit `uid:gid` is taken verbatim, and an image with no `USER` is `0:0`
  under either policy. It is not a security control and mitigates nothing, in
  particular not `setuid`. Under `-backend=fake` the spec reaches
  `fake.Agent.Provision`, which records it and does nothing with it. Details:
  [docs/VERIFICATION.md](../docs/VERIFICATION.md#gid-policy-image-map-region-and-cwd).
- **The image map's targets are placeholders.** The seven managed names
  (`universal`, `node:22`, `node:24`, `node:26`, `python:3.14`, `ubuntu`,
  `arch`) are Vercel's; the OCI references they point at are stand-ins
  (`alpine:3.20`, `ubuntu:24.04`, …) that contain none of the tooling Vercel's
  base images ship. `arch` maps to `REFUSE:arm64`, and any `REFUSE:<arch>`
  entry is refused on every host rather than booting a wrong-architecture
  image; the `400 unsupported_image_arch` error names the real host
  architecture (`runtime.GOARCH`).
- **The session `region` and `cwd` are defaults, not observations.**
  `shared.DefaultRegion = "iad1"` and `shared.DefaultCwd` (an alias of
  `kernel.DefaultWorkingDir`, `/vercel/sandbox`) are constants in the handlers.
  Neither is read from Vercel
  or from the guest. `region` is the SDK's own documented default
  (`const DEFAULT_SANDBOX_REGION = "iad1"`); `cwd` is this backend's choice, the
  SDK's documented *write* default and the value on its `cwd` accessor, but
  nothing observes it. The conformance capture cannot corroborate either: its
  responses were served from this project's own stub, not by Vercel.
- **The 500 ms exit drain can truncate a burst.** kata-containers 4.4.0 drains a
  process's pipes for at most 500 ms after exit and then reports EOF, so a
  process that writes more than the drain window can have its tail truncated.
  Unverified against a real guest.

## What is deliberately absent

- **No second VMM, no jailer package, no snapshot store service.**
  `internal/adapters/outbound/runtime/firecracker` execs the jailer binary the
  demo pinned; there is no `adapters/jailer` package, no alternative VMM and no
  Firecracker snapshot/fork (memory-image) implementation. `Runtime`, `Network`
  and `ArtifactStore` have exactly one real implementation each, and under the
  default backend all three are the fakes (see above). The **explicit-snapshot
  store** is a separate `ports.SnapshotStore` (reflink `Create`/`Restore`/`Delete`),
  implemented by the artifacts adapter under `snapshots/<id>/`. Its **records**
  live in the in-process `snapshot.SnapshotRegistry`; on `-backend=real` the
  registry and `sandbox.Repo` are persisted to `<cache-dir>/state/` and reloaded
  before the startup artifact sweep, while the on-disk trees remain a
  single-daemon local cache.
- **No persistence port in the domain.** `sandbox.Repo` and
  `snapshot.SnapshotRegistry` are in-process aggregates, not ports; durable
  persistence lives outside the domain in the outbound state adapter, which
  hooks their changes and saves the two atomic JSON manifests under
  `<cache-dir>/state/` on the real backend. Command logs/ledger stay ephemeral;
  `-backend=fake` remains ephemeral.
- **No scheduler and no per-tenant authorization.** Neither is needed to pin the
  domain rules, the compensation order or the wire contract. The transport IS
  authenticated: the daemon requires a shared bearer token and refuses to start
  without one (`-auth-token`, else `AIBOXD_AUTH_TOKEN`, with no default),
  resolved before anything is constructed and checked again in `serveHTTP` before
  `net.Listen`. There is no unauthenticated mode; an empty token fails closed
  rather than disabling the check. What is absent is *authorization*: every
  authenticated caller is equally trusted, and `teamId`/`projectId` are recorded
  and used as a list filter, never authorized on.
- **No clock port.** The three use cases (create, exec, stop) read no time, so
  there is no `ports.Clock`: a required dependency nothing calls would misstate
  the architecture. Timestamps are platform work, to be added with the first
  feature that actually needs them.

## Contributions

Issues and bug reports are welcome. Pull requests are not accepted.
