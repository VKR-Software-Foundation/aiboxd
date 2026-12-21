# aiboxd

A production-shaped, **agnostic** hexagonal (ports & adapters) service extracted
from the proven Firecracker/Kata demo in `../demo`. The domain, the ports and the
use cases are real; a flag selects which adapters they run on.

- **`-backend=fake` is the default, deliberately.** It wires the in-memory
  doubles, so the binary runs on any host with no root, no Firecracker and no
  network — which is what makes the conformance run reproducible.
  `make conformance` starts the binary with no `-backend` flag (`Makefile:77-123`),
  and what that gate proves is the **wire layer**: the real `@vercel/sandbox`
  SDK's validators against responses the scripted doubles produce
  (`internal/adapters/inbound/cli/options/model/options.go:12-13`).
- **`-backend=real`** wires Firecracker + jailer, per-sandbox netns/TAP plus veth
  egress (NAT), the OCI artifact
  store and the kata agent. It needs root, the demo's assets, and two paths that
  have no default (`-chroot-base`, `-cache-dir`); every required path is checked
  before anything is constructed, and a missing one fails startup rather than
  falling back to the doubles (`internal/adapters/inbound/cli/options/assets/assets.go:35-58`). **It has
  completed a create.** A run on 2026-12-17 of the conformance suite's
  seven steps against `aiboxd -backend=real` as root (`-jailer`,
  `-firecracker`, `-kernel`, `-rootfs`, `-chroot-base=/var/lib/aiboxd-jail`,
  `-cache-dir=/var/lib/aiboxd-cache`); all seven returned OK — create, get, list,
  both command forms, stop — with create at 4,661 ms against 24 ms for the same
  suite on the doubles (measured). The suite now has eight steps (the explicit
  snapshot step); `make conformance` passes 8/8. The real-guest suite
  (`make conformance-guest`) passed 32/32 including the stop/resume and snapshot
  round-trips, and `aiboxd/cmd/resume-spike` printed its PASS line. The run before it failed
  inside a booted guest (`vsock handshake failed … guest port 1024`), so the real
  path was live. Create also got past the carrier wait, which is
  where a `vdb` the VMM could not open would have surfaced — so constraint 7's
  chown is no longer untested, though the failure mode it prevents stays derived
  rather than observed: a VMM that cannot open `vdb` is expected to die before it
  attaches the NIC, and the symptom is a carrier timeout, not a permission error
  (`internal/adapters/outbound/runtime/firecracker/boot/diagnose.go:12-15`). **That suite cannot prove a
  guest on its own**, because its two command assertions are the fake's own
  script. Guest identity is proved by a second suite instead —
  `make conformance-guest` (`Makefile:142-151`), which requires `AIBOXD_URL` and
  never starts a server. "What is still fake or unwired" says what each proves,
  and what remains unproven.

Five adapters are real code rather than fakes:

- `internal/adapters/outbound/runtime/kata` implements `sandbox.GuestAgent` (`WaitReady`, `Provision`,
  `Resume`, `Sync`) and `command.ExecAgent` (`Exec`) over ttrpc, speaking the kata-agent protocol,
  and `payload` builds the OCI spec and the
  `UpdateInterface`/`UpdateRoutes` messages. Beneath it, `kata/transport` is the
  ttrpc client — including `NewVsock`, which performs Firecracker's
  `CONNECT <port>` / `OK <hostport>` handshake before wrapping the connection —
  and `kata/protocols` holds the generated bindings (kata-containers 4.4.0;
  provenance in `protocols/doc.go`).
- `internal/adapters/outbound/runtime/firecracker` implements `ports.Runtime`: it stages the jail
  (chowning the writable drive to the VMM's uid, which is constraint 7), writes
  `fc.json`, execs the jailer in the argument order `demo/jailer-net/run.sh`
  proved, takes the VMM's pid from the jailer's pid file rather than from the
  process table, and removes the jail tree on `Stop` — but only after confirming
  the pid is gone, because the tree is the evidence (`boot/launch/watch.go:133-191`,
  `process/stop.go:41-91`). It also owns both console log paths
  (`config/config.go:191-260`) and the bounded log tails a failed boot quotes back
  (`boot/diagnose.go:55-84`).
- `internal/adapters/outbound/network` implements `ports.Network`: a per-sandbox network
  namespace, a TAP owned by the uid the VMM runs as, a `LOWER_UP` wait after
  boot (`network/carrier.go:27-50`), and per-sandbox egress. Egress wires a veth pair
  into the namespace, gives it its own `/30`, sets `proxy_arp` on the namespace
  end, enables forwarding both inside the namespace and on the host, adds the
  host route back to the guest `/30`, and installs `FORWARD` ACCEPTs plus a
  `MASQUERADE` rule for that `/30` (`egress/egress.go:148-190`). The two `/30`s are
  distinct on purpose: the guest/TAP segment (`GuestIP & /30`) is what is
  forwarded and NATed, while the veth segment (`HostVethIP & /30`) is only the
  point-to-point link back to the host (`egress/forwarding.go:12-36`). Re-egress is
  idempotent: both rules are `-C`-probed before insertion so a duplicate cannot
  stack (`firewall/iptables.go:79-88,162-172`, `firewall/nft.go:49-70,127-152`), a pre-existing host route on this same
  veth is tolerated while one on another device is a typed `ErrSubnetCollision`
  (`egress/egress_steps.go:142-191`), and teardown **converges** — it deletes until `-C` reports the
  rule gone, bounded by `masqueradeDeleteCap`, so a host carrying historical
  duplicates loses all of them (`egress/teardown.go:25-72`, `firewall/iptables.go:106-132,196-218`).
- `internal/adapters/outbound/artifacts` implements `ports.ArtifactStore`
  (`internal/domain/sandbox/ports/artifact.go:40-135`). `Materialize` pulls the OCI image,
  applies its layers into a rootfs, packs a raw ext4 and caches it by ref; it
  never reports a writable, because its result is shared
  (`artifacts/store.go:206-280`, `:317-323`). `Writable` reflink-clones that ext4 per
  sandbox to `<cache-dir>/sandboxes/<sandboxID>/artifact.ext4`, failing rather
  than falling back to a full copy (`artifacts/store.go:247-250`, `disk/sandbox_disk.go:78-91`). `Preserve` renames it to
  `snapshot.ext4` on stop, `Reopen` reflinks a fresh writable from that
  preserved disk on resume, `DiscardWritable` removes only the writable, and
  `SweepTransient` collects sandbox/snapshot trees no record references
  (`internal/domain/sandbox/ports/artifact.go:40-135`). `Discard` removes the whole sandbox directory
  (`artifacts/store.go:247-280`). `Release` is a documented no-op: the cache outlives
  the VM (`artifacts/store.go:317-323`).
- `internal/adapters/inbound/daemon` speaks the `@vercel/sandbox` wire contract, with
  the SDK's error envelope, status mapping and image map. **Every route in the
  table is bound to a handler**, so no route answers `501` from a nil handler:
  create, get, list, command, the two command recovery endpoints, `stdin`,
  `fs/write`, `fs/read`, `fs/mkdir` and `stop` are each served by an
  implementation (`internal/adapters/inbound/daemon/router_routes.go:53-127`). What the two
  backends disagree about is the **wiring**, not the table: the four guest-touching
  routes — `stdin`, `fs/write`, `fs/read`, `fs/mkdir` — are wired only under
  `-backend=real`, and under the default backend each answers a typed
  `501 not_implemented` from its handler's unset dependency
  (`internal/adapters/inbound/cli/daemonrun/serve.go:98-108`, `internal/adapters/inbound/daemon/handlers/fs.go:60-62`,
  `internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:78-80,114-116`, `internal/adapters/inbound/daemon/handlers/stdin.go:57-60`). So a `501` from
  this daemon means "that route needs a guest and this backend has none", never
  "the daemon has no handler for it". "Implemented" means the route's own work —
  decoding, path resolution, bounds, payload — is built; `fs/write`, `fs/read`
  and `fs/mkdir` are guest-verified by `make conformance-fs` (13/13), and for
  `stdin` it does not mean a live guest has accepted a write (see "What is still
  fake or unwired"). The route-by-route table is in "Backends and route status".

See "What is still fake or unwired" for which of these a test actually exercises
on this host — the two are different claims.

The point of this module is to fix the *shape* of the service and to encode the
seven constraints the demo paid for — in the port contracts that carry them, and
in tests that pin the call order rather than only the outcome.

```
aiboxd/
  go.mod
  README.md
  internal/domain/          entities + value objects; imports only errors, fmt, strconv, strings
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

## Contributions

Issues and bug reports are welcome. Pull requests are not accepted.

## Backends and route status

`-backend` selects the adapters; it does not change the route table.

| `-backend` | `Runtime` | `Network` | `ArtifactStore` | `Agent` / `ExecStreamer` | `FileSystem` |
|---|---|---|---|---|---|
| `fake` (default) | `fake.NewRuntime` | `fake.NewNetwork` | `fake.NewArtifactStore` | `fake.NewAgent` / a scripted `fake.Streamer` | unset |
| `real` | `firecracker.New` | `network.New` | `artifacts.New` | `kata.NewAgent`, one object serving both ports | the kata agent |

Sources: `internal/composition/wiring/open.go:20-38` for the switch, `internal/composition/wiring/wiring.go:99-115` for `Deps`
construction, `internal/composition/wiring/wiring.go:158-163` for `fileSystem` (fs/write,
fs/read and fs/mkdir all go through the agent's `Exec`) and `internal/composition/wiring/wiring.go:202-210` for the
`ExecStreamer` selections. The fake's streamer is a two-step **script** —
`hello\n`/exit 0, then exit 7 — that never reads the command
(`internal/composition/wiring/wiring.go:223-230`), so under `fake` a command reports the script
rather than a shell's output.

Route status, from the table in `internal/adapters/inbound/daemon/router_routes.go:53-127` and
each handler's unset guard:

| route | status | what it does |
|---|---|---|
| `POST /v3/sandboxes` | implemented | create (`router_routes.go:56`) |
| `GET /v2/sandboxes` | implemented | list; query key `project` (`router_routes.go:59`) |
| `POST /v2/sandboxes/sessions/{sessionID}/snapshot` | implemented | capture the session's disk as a snapshot and stop it; `{snapshot, session}` with `stopReason:"snapshot"` (`router_routes.go:77`) |
| `GET /v2/sandboxes/snapshots` | implemented | list created snapshots; `{snapshots, pagination}` (`router_routes.go:80`) |
| `GET /v2/sandboxes/snapshots/{snapshotID}` | implemented | one snapshot; `410 snapshot_not_found` if deleted or unknown (`router_routes.go:85`) |
| `DELETE /v2/sandboxes/snapshots/{snapshotID}` | implemented | delete it; `200` with `status:"deleted"`; second delete `410 snapshot_not_found` (`router_routes.go:86`) |
| `GET /v2/sandboxes/{name}` | implemented | get; query key `projectId` (`router_routes.go:89`); plain GET reports `stopped`; `?resume=true` never answers `410` — `200` with `resumed:true/false`, `409 sandbox_not_resumable`/`sandbox_not_ready`, `422` stopping/snapshotting, `404` unknown |
| `POST /v2/sandboxes/sessions/{sessionID}/cmd` | implemented | run a command: waiting form streams NDJSON, detached form returns JSON (`router_routes.go:93`) |
| `POST .../cmd/{cmdID}/stdin` | implemented; **501 under `fake`**; **guest acceptance unverified** | offset probe / data write / close, over kata-agent `WriteStdin`/`CloseStdin` (`router_routes.go:97`, `internal/adapters/inbound/daemon/handlers/stdin.go:56-154`); needs a live guest (see "What is still fake or unwired") |
| `GET .../cmd/{cmdID}` | implemented | finish marker; `?wait=true` on a running command is `409` (`router_routes.go:103`, `internal/adapters/inbound/daemon/handlers/command_get.go:18-44`) |
| `GET .../cmd/{cmdID}/logs` | implemented | NDJSON replay of `{stream,data}` after a truncated stream (`router_routes.go:107`, `internal/adapters/inbound/daemon/handlers/command_get.go:53-75`) |
| `POST .../fs/write` | implemented; **501 under `fake`**; **guest-verified by `make conformance-fs` (13/13)** | gzip'd tar + `x-cwd` → `mkdir -p` + chunked staging under `/tmp` + `mv -f` over `command.ExecAgent.Exec` (`router_routes.go:111`, `internal/adapters/inbound/daemon/handlers/fs.go:135-163`) |
| `POST .../fs/read` | implemented; **501 under `fake`** | `test -f` then `cat --` over `command.ExecAgent.Exec`, raw bytes as `application/octet-stream`, `404` for a missing file (`router_routes.go:116`, `internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:113-155`) |
| `POST .../fs/mkdir` | implemented; **501 under `fake`** | `mkdir -p <resolved>` over `command.ExecAgent.Exec`, success body `{}` (`router_routes.go:120`, `internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:77-105`) |
| `POST .../stop` | implemented | stop the session; `200`, idempotent; stale epoch `410 sandbox_stopped`; stopping/snapshotting `422`; a `Failed` sandbox is a cleanup retry — `200` when the idempotent teardown finishes, `409 sandbox_not_ready` while a step still fails, and the sandbox stays `Failed` (`router_routes.go:125`, `internal/adapters/inbound/daemon/handlers/sandbox.go:188-219`, `internal/adapters/inbound/daemon/handlers/session.go:184-189`) |
| `fork`, `cmd/{id}/kill` | not registered | `404` |

The snapshot routes are registered **before** `GET /v2/sandboxes/{name}` because
lookup takes the first match; a sandbox named `snapshots` is therefore
unreachable by GET. A stopped-with-preserved sandbox's session routes answer
`410 sandbox_stopped` (the SDK's resume signal, which `withResume` answers with
`GET ?resume=true` and retries once); stopped-without-preserved or failed answer
`409 sandbox_not_resumable`. `POST .../stop` is the exception for a `Failed`
sandbox: it re-runs the idempotent cleanup (stop a resident VM, detach a
remaining netns/TAP, preserve — never discard — the writable), answers `200`
once the teardown finishes and `409 sandbox_not_ready` while a step still
fails; the sandbox stays `Failed` and resume stays a terminal `409`
(`internal/domain/sandbox/usecase/stop_phases.go:154-197`, `internal/domain/sandbox/usecase/stop_teardown.go:37-136`, `internal/adapters/inbound/daemon/handlers/session.go:184-189`). The full matrix is
`conformance/FINDINGS.md` §8.1.1.

Every JSON request body is bounded at 1 MiB by `http.MaxBytesReader` in
`ServeHTTP` (`requestBodyMaxBytes`, `router.go:61-76`, `router.go:136-140`), applied after
authorization and route resolution so an unauthenticated or unroutable request
keeps its `401`/`404`; an over-cap body is refused `400 bad_request` (`request
body exceeds 1048576 bytes`) as it is read, not buffered first
(`router.go:74-76`). The three `/fs/` routes are exempt from the JSON cap
(`route.isFsRoute()`, `router_routes.go:29-31`) and enforce their own: `fs/write` caps
its compressed gzip body at `guestfs.MaxBody` 256 MiB (`internal/domain/guestfs/limits.go:31`) and
its decompressed stream at `guestfs.MaxTotal` 256 MiB and `guestfs.MaxEntry`
64 MiB (`internal/domain/guestfs/limits.go:35,42`); `fs/read` and `fs/mkdir` cap their small JSON
bodies at 64 KiB (`fsRequestMaxBytes`, `internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:69`).

`501` has exactly two causes: a nil handler in the table (`router_routes.go:13-18`, `router.go:54-60`),
or a nil dependency at the handler (`internal/adapters/inbound/daemon/handlers/fs.go:60-62`,
`internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:78-80`, `internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:114-116`, `internal/adapters/inbound/daemon/handlers/stdin.go:57-60`). **No route is in
the first state today** — every row binds a handler (`router_routes.go:53-127`), so
every `501` this binary emits comes from the second cause, i.e. an unwired
guest-facing dependency under `-backend=fake`. It is never a `404`, so "we know
this route and refuse it" cannot be read as "this URL is wrong".

**The surface mixes `/v3` and `/v2`** because the vendor's does: only create is
`/v3`, every other call is `/v2` (`router_routes.go:53-127`, `capture.jsonl:1`). The
list and get routes also disagree on their query key — `project` versus
`projectId` (`router_routes.go:58-59,88-89`) — and that inconsistency is reproduced rather
than tidied.

## Layers and the dependency rule

```
internal/adapters/inbound/cli ──▶ internal/domain/sandbox/usecase ──▶ internal/domain/*/ports ──▶ internal/domain
      │               │
      │               └──▶ internal/domain
      └──▶ internal/adapters/{outbound, inbound}

internal/adapters/outbound/fake ──▶ internal/domain/*/ports, internal/domain

internal/adapters/inbound/daemon ──▶ internal/domain/sandbox/usecase, internal/domain
                              (and no other adapter: TestHTTPAPIImportsNoAdapter)
internal/adapters/outbound/runtime/kata ──▶ internal/domain/*/ports, internal/domain,
                           kata/transport, kata/protocols
internal/adapters/outbound/runtime/firecracker ──▶ internal/domain/*/ports, internal/domain
internal/adapters/outbound/network ──▶ internal/domain/*/ports, internal/domain
internal/adapters/outbound/artifacts ──▶ internal/domain/*/ports, internal/domain,
                                containerd/v2 pkg/archive, go-containerregistry, moby/sys/userns
internal/adapters/outbound/runtime/kata/transport ──▶ ttrpc (imports no aiboxd package)
internal/adapters/outbound/runtime/kata/protocols ──▶ generated bindings: protobuf, ttrpc, no ports, no domain
```

The arrows between `aiboxd` packages only point *inwards*. `internal/domain` imports nothing but
`errors`, `fmt`, `strconv` and `strings` for its package code, and
`internal/domain/sandbox/tests/imports_test.go::TestDomainImportsOnlyStdlibAndAllowed`
enforces that by parsing the import list of every `.go` file in the package:
it fails on `context`, `os/exec`, `net`, or any import of `internal/ports`,
`internal/domain/sandbox/usecase` or `internal/adapters`, and on anything outside the test's
allowed set.

`ports.Machine` is one interface with four methods: `Ref`, `ConsoleLogs`,
`VsockPath` and `GuestNetwork`. The vsock channel once lived on a separate
`ChannelMachine` that embedded `Machine`; that was deleted, because `Agent.Exec`
receives a `Machine` and the channel is exactly what it cannot do without
(`internal/domain/sandbox/ports/runtime.go:39-77`). `sandbox.GuestAgent` has four methods —
`WaitReady`, `Provision`, `Resume`, `Sync` — with `Provision` kept
separate from `WaitReady` because it is not idempotent; `command.ExecAgent`
adds `Exec` (`internal/domain/sandbox/ports/guest.go:78-146`, `internal/domain/command/ports/agent.go:49-53`).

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

`Stopped → Booting` is the **resume** move (`internal/domain/sandbox/model/sandbox.go:50-75`): a stopped
sandbox is no longer terminal, so a session route on a stopped session answers
`410 sandbox_stopped` and the SDK's `withResume` resumes (`GET ?resume=true`) and
retries once. Each resume advances the session epoch, so the wire session id
describes one boot rather than one name. `Snapshotting → Stopped` is the
explicit-capture path (`POST …/sessions/{id}/snapshot`): the capture stops the
session with `stopReason:"snapshot"` and keeps its writable rootfs. `Failed` is
the only terminal state.

An illegal move returns a `*sandbox.TransitionError` carrying both ends (and
unwrapping to `sandbox.ErrInvalidTransition`) and **leaves the aggregate
untouched**. There is no setter for `State`.

Value objects:

- `MemoryMiB` — `sandbox.MinMemoryMiB = 256`. Measured, not estimated, and the
  measurement is the citation: `demo/jailer-net/run.sh --mem 256` was run
  twice on this host; both runs' guest consoles contained
  `Reached target kata-containers.target`, and the second reported
  `PASS: guest reached kata-containers.target after 3s`. 2 GiB was the prior
  working value, and 512 MiB failed once in an earlier session. Rejection names
  the minimum. This is a floor on ONE guest, not a density ceiling: density is
  decided by whichever of four host bounds runs out first, and `-max-sandboxes`
  is the only bound the daemon enforces — see "Density and capacity". An
  unconfigured daemon holds no sandboxes at all, so this floor cannot be what
  caps it; it may only move on a new measurement.
- `VCPUs` — `>= 1`.
- `ImageRef` — parsed by `ParseImageRef` from the right: the digest, then the
  last `:` after the last `/` as the tag, then a first component that looks like
  a host as the registry. A tag and a digest together are refused with
  `ErrImageRefTagAndDigest`, and a bare `host:port` is a port rather than a tag.
  A URL scheme (`http://…`, `https://…`, `oci://…`) is rejected with an error
  that names the scheme, because that is the mistake callers actually make.
- `UserGroupPolicy` — `GIDRoot` (the default) or `GIDFromUID`, deciding the gid
  for an image whose `User` names only a uid. Selected by `-gid-policy` or
  `AIBOXD_GID_POLICY`, validated at startup, and carried through to the
  container spec and to the artifact's working-directory owner — see "What is
  still fake or unwired" for how far that reaches.

## The three drives

A boot has three file-backed devices and they are not interchangeable. Two come
from flags; the third is minted per sandbox from the OCI image. This is the thing
a reader gets wrong first, because "rootfs" names two different files here.

| device | `ports.Artifact` field | supplied by | what it is |
|---|---|---|---|
| kernel | `KernelPath` | `-kernel` | the guest kernel, written to `boot-source.kernel_image_path` (`internal/adapters/outbound/runtime/firecracker/boot/boot.go:101`). An OCI image carries no kernel blob, so it cannot be derived from the ref (`internal/domain/sandbox/ports/artifact.go:13-16`) |
| `vda` | `RootFSPath` | `-rootfs` | the **kata guest rootfs** (the erofs image), booted read-only as the root device — the boot args are `root=/dev/vda ro rootfstype=erofs` (`internal/adapters/outbound/runtime/firecracker/boot/config/config.go:65-66,88-97`) |
| `vdb` | `WritablePath` | no flag — minted per sandbox | the ext4 **packed from the OCI image**, reflink-cloned per sandbox by `ArtifactStore.Writable`; opened read-write (`internal/adapters/outbound/runtime/firecracker/boot/config/config.go:65-97`, `internal/adapters/outbound/artifacts/disk/sandbox_disk.go:78-91`) |

`ImagePath` is the ext4 `Materialize` packed from the OCI image. It is the clone
**source**, never a boot device: it is shared by every sandbox from that ref, so
booting it read-write would let one sandbox write into another's filesystem
(`internal/domain/sandbox/ports/artifact.go:21-24`; `internal/adapters/outbound/runtime/firecracker/boot/config/config.go:81-97` rejects a writable equal
to the rootfs for that reason). `-rootfs` is therefore not "the image" — it is
the guest OS, and the image is what lands on `vdb`.

The wiring is `-kernel`/`-rootfs` → `artifacts.Config.KernelPath` /
`GuestRootFSPath` (`internal/adapters/inbound/cli/backend/facade.go:24-41`) → `Materialize`'s
`Artifact` → `BootSpec` (`internal/domain/sandbox/usecase/provision.go:96-111`). `WritablePath` is set
only by `Writable`, and `Materialize` returns it empty on purpose: the port says
a path minted there would be one disk shared by every sandbox from the image
(`internal/domain/sandbox/ports/artifact.go:25-29`, `:48-60`).

The assertions are deliberately two-sided:
`TestBootSpecCarriesTheKernelAndTheGuestRootFS` and
`TestBootSpecDoesNotUseTheImageAsTheRootFS` pin the app's hop
(`internal/domain/sandbox/tests/create_bootspec_test.go:105`, `:142`), while
`TestArtifactSeparatesTheGuestRootFSFromTheImage` and `TestWritableIsPerSandbox`
pin the store's (`internal/adapters/outbound/artifacts/tests/writable_test.go:67`, `:113`). The
second app test states the reason: "the image is not the rootfs" alone would also
pass with an empty `WritablePath`, which is exactly the state that hid the bug.

## Use cases

`CreateSandbox` runs the proven order and compensates in reverse:

```
Materialize → Writable → Attach → Boot → Carrier → WaitReady → Provision → Ready
```

`Writable` sits between `Materialize` and `Attach`: the per-sandbox clone is
minted once, before the VM exists, so a failure there unwinds the completed
`Materialize` (`Release`) and nothing is booted (`internal/domain/sandbox/usecase/create_compensate.go:44`,
`internal/domain/sandbox/usecase/create_compensate.go:44-88`; `TestCreateFailsWhenWritableFails`).

`Carrier` sits after `Boot` because a TAP has no carrier until a process holds
its tun fd, and that process is the VMM (`internal/domain/sandbox/ports/network.go:28-38`,
`internal/domain/sandbox/usecase/provision.go:129`). `WaitReady` is a liveness gate and `Provision`
creates the guest sandbox and its containers exactly once, in that order:
provisioning an agent that has not answered health would send creation RPCs into
a guest that may not be serving, and a repeat would re-send what the guest
rejects for duplicate ids (`internal/domain/sandbox/usecase/provision.go:150-161`).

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

`Discard` is last in the unwind (`internal/domain/sandbox/usecase/create_compensate.go:44-88`), and it runs
even when `Stop` failed: the clone is per sandbox, so `Release` — which is per
ref — cannot remove it, and a `Failed` sandbox is terminal, so no later stop will
come for it.

`internal/domain/sandbox/tests/create_test.go::TestCreateSandboxCompensation` asserts the exact
call sequence for every row except a failure of `Writable` itself, through a
shared recorder, not just the outcome (`internal/domain/sandbox/tests/create_test.go:261-555`); that row is
pinned by `TestCreateFailsWhenWritableFails`, which asserts the sandbox is
`Failed` and nothing booted (`internal/domain/sandbox/tests/create_bootspec_test.go:177-196`). A compensation
error does not abort the remaining compensations (a failed `Stop` must not leak
the netns); every compensation error is joined into the returned error.

A sandbox that ends `Failed` releases its machine handle:
`TestCreateSandboxFailureReleasesTheMachineHandle` asserts the ref is no longer
resolvable through `Deps.Machines`, so failed creates do not accumulate
resident handles. `StopSandbox` does the same on the success path
(`TestStopSandboxDropsTheMachineHandle`).

`ExecProcess` requires `Ready` — anything else is `domain.ErrNotReady` and the
agent is never called. A non-zero guest exit is a *result*, not an error.

**A command runs as the image's `User`, not as root.** The identity is resolved
once, during provisioning, by the same `image.ImageConfig.UserIDs` call that
builds the container's init process (`internal/domain/sandbox/usecase/provision.go:173`), and is
carried on `ports.Command.UID`/`.GID` (`internal/domain/command/ports/agent.go:32-33`); every
later exec is stamped with it by `Machines.withUser`
(`internal/domain/command/usecase/exec.go:97-99`, called from `internal/domain/command/usecase/run_command.go:50-52`).
Both exec paths build their request through the shared `ExecProcess`, which sets
`Process.User` from them (`internal/adapters/outbound/runtime/kata/payload/payload_process.go:58`, `internal/adapters/outbound/runtime/kata/payload/payload_spec.go:25`) — the unary
call site (`internal/adapters/outbound/runtime/kata/guest/agent_exec.go:26,40`) and the streaming one (`internal/adapters/outbound/runtime/kata/guest/agent_stream.go:35,42`).
Historically `ExecProcess`
hardcoded `User{UID: 0, GID: 0}`, so the container honoured `USER` while every
command ran as root — an unprivileged image could have its files rewritten and
its commands escalated through `fs/*` and `cmd/*`. The zero value is still `0:0`,
which is what an image declaring no `USER` actually asks for.
`internal/domain/command/tests/exec_user_test.go` and
`internal/adapters/outbound/runtime/kata/tests/exec_user_test.go` pin the resolution and the copy into
the request.

That identity is the *user*, and only the user: see "Ingest strips privileged
metadata" for what it does **not** fix (no user namespace; the full capability set
including Ambient).

`StopSandbox` moves `Ready|Booting → Stopping → Stopped`, and is **idempotent**:
stopping a `Stopped` sandbox returns nil and touches nothing
(`TestStopSandboxIsIdempotent` asserts the absence of side effects on the second
and third call). From `Ready` it syncs the guest, calls `Runtime.Stop`, drops
the handle, then `Network.Detach`, then **`Artifacts.Preserve`** — the writable
is renamed to the resumable snapshot, not discarded — and settles the aggregate
with `SettleStop` (`internal/domain/sandbox/usecase/stop.go:36-139`, `internal/domain/sandbox/usecase/stop_phases.go:36-154`,
`TestStopPreservesWritableAndDoesNotDiscard` pins the order). From `Booting`
there is no consistent filesystem to keep, so the writable is **`Discard`ed**
and the sandbox settles `Stopped` with `WritablePreserved` false
(`internal/domain/sandbox/usecase/stop_phases.go:82-130`, `TestStopFromBootingDiscardsWhatItBuilt`). A runtime-stop
failure leaves the disk untouched and the handle resident, and marks the sandbox
`Failed`; `Failed` is terminal for resume but **not** for cleanup, so a later
`StopSandbox` on it retries the idempotent steps (stop a surviving machine,
detach the remaining attachment, preserve the disk if not already preserved) and
never discards it (`internal/domain/sandbox/usecase/stop_phases.go:154-197`,
`internal/domain/sandbox/tests/stop_failed_cleanup_test.go`). A sandbox that never got a machine
ref is detached without a `Stop`, because there is nothing to stop.

## Density and capacity

How many sandboxes a host can hold is not one number. Four separate bounds can
run out, and the daemon enforces exactly one of them.

| bound | where it lives | enforced? | how to raise it |
|---|---|---|---|
| available RAM | `/proc/meminfo` `MemAvailable` / `-mem` | no — reported | more memory, or a smaller `-mem` |
| file descriptors | `RLIMIT_NOFILE` hard limit / descriptors per sandbox | **yes, at startup** | `LimitNOFILE=` in the systemd unit, or `ulimit -Hn` |
| neighbour table | `/proc/sys/net/ipv4/neigh/default/gc_thresh1..3` | no — reported only | `sysctl -w net.ipv4.neigh.default.gc_threshN=…` |
| `-max-sandboxes` | the flag or the config file | **yes, per create** | the flag |

`aiboxd status` prints all five rows (`sandboxes`, `capacity`, `nofile`,
`memory`, `binding`) for the configuration it resolved. `binding` names whichever
of the first three allows the fewest sandboxes at the current values, and says
`unknown` when a factor could not be read. Nothing about this block moves the
exit code: a capacity the host cannot hold is a fact for the operator, not a
fault in the daemon, and the startup preflight is where a real refusal happens.

### `-max-sandboxes`

An admission number, never derived. `0` — the default — is uncapped, and it is
the default so the limit is inert until an operator states one; a daemon that
invented a cap from a snapshot it read once would refuse creates for a reason
nobody configured. The check runs at the top of `CreateSandbox`, before anything
is provisioned, and at the limit the HTTP API answers **503**
`{"error":{"code":"sandbox_capacity_exhausted",…}}`.

**The client sees up to three POSTs, not one.** `@vercel/sandbox` retries every
5xx through `with-retry.js` (defaults `retries: 2, factor: 2`), and a refused
create is a 5xx. A 4xx would not be retried, and a 503 is what the retry logic
treats as transient — so one refused `Sandbox.create` can arrive three times.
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
not a measurement** — a veth peer plus the default gateway a TAP-only guest
resolves through. What a guest actually talks to decides the real number. Every
message built from it says "estimate", and `binding` inherits that label.


These shape the port contracts; each is referenced from the port or interface
whose contract it encodes. Constraints 1, 2, 3 and 7 are implemented by
`internal/adapters/outbound/runtime/firecracker` and `internal/adapters/outbound/network`; 6 is split between
`Network.Attach` (administrative flags) and `Network.Carrier` (post-boot
`LOWER_UP`), which `CreateSandbox` calls after `Runtime.Boot`
(`internal/domain/sandbox/usecase/provision.go:129`). Two caveats: constraint 2's implementation,
`firecracker.Runtime.CheckConfinement`, is not called from `Boot` or `Stop` and
has no test (`internal/adapters/outbound/runtime/firecracker/jail/check.go:40-42`), and it
deliberately omits the uid and mount-namespace-inode checks this text names
(`:27-33`). 4 and 5 are carried by the `Agent`/`BootSpec` contract, but the kata
adapter gates readiness on a `grpc.Health` check after the vsock handshake rather
than on the console, so console scanning and ANSI stripping are exercised by no
code here (`internal/adapters/outbound/runtime/kata/guest/agent_provision.go:20-49`, `internal/adapters/outbound/runtime/kata/guest/agent_wait_ready.go:58`).

### 1. A jailed process's pid comes from the jailer's pid file

The jailer writes the jailed child's pid to
`<chroot-root>/<exec-file-basename>.pid`. The jailer **parent's** own argv
contains every post-`--` argument, so `pgrep -f -- "--config-file /fc.json"`
matches the parent too, and can return multiple pids — a single-value
assignment captures a list. Pid discovery must prefer the pid file (validated
with `kill -0`); any pattern-matching fallback may only accept a candidate for
which `/proc/<pid>/root/fc.json` exists.

*Encoded in:* `ports.Machine.Ref` — the domain stores an opaque `MachineRef`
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
`firecracker.Runtime.CheckConfinement`, which measures reachability and identity
rather than a path string (`internal/adapters/outbound/runtime/firecracker/jail/check.go:14-42`).
The startup sweep's ownership proof is the second enforcement of this
constraint: `internal/adapters/outbound/runtime/firecracker/sweep/ownership.go:21-24` states the
rejection and builds the proof from `/proc/<pid>/root` reachability and
`/proc/<pid>/exe` identity instead (`:81-130`). See "Startup: the chroot-base
lock and the orphan sweep".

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
names only** — `fc-stderr.log` and `serial.log` (`internal/domain/sandbox/usecase/provision.go:111`)
— and the adapter is what maps each name to a base. The two do not share one:
`serial.log` is `serial_out_path` and lives inside the jail root, while
`fc-stderr.log` is the jailer's own stderr and lives beside `root/` in the sandbox
directory (`internal/adapters/outbound/runtime/firecracker/config/config.go:191-260`). The name is
validated as a bare file name, so an absolute path or anything with a separator is
rejected before the VMM starts and a caller cannot point the scanner at a file the
VMM never writes (`:351-361`; `TestConsoleLogPathsRejectHostPaths` at
`internal/adapters/outbound/runtime/firecracker/boot/tests/console_log_paths_test.go:97`, `TestConsoleLogPathsNameTheFilesTheVMMWrites` at
`:32`). `ports.Machine.ConsoleLogs` returns what the adapter resolved, in the
order given to `Boot`, and
`TestCreateSandboxBootSpecCarriesArtifactsAndAttachment` fails if fewer than two
names reach `Boot` (`internal/domain/sandbox/tests/create_test.go:409-411`).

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

`demo/jailer-net/run.sh:406-408` states it outright: "Firecracker opens vdb
read-write as `$RUN_UID` inside the jail, so the artifact must be owned by that
uid -- root:root 0644 cannot be opened for writing." The VMM opens a non-read-only
drive READ+WRITE **while parsing its config**: Firecracker's
`vmm/src/devices/virtio/block/virtio/device.rs:70-76` sets
`.write(!is_read_only)`, reached from `main.rs:597-599` → `drive.rs:159-161`. A
`root:root 0644` staged `vdb` is therefore `EACCES` for the VMM, which exits
before it ever attaches the NIC.

That last clause is the load-bearing part, and the reason this is written down:
**the symptom is a TAP carrier timeout, not `EACCES`.** The carrier wait is the
first post-boot gate, and `LOWER_UP` is set only while a process holds the tun
fd, so a VMM that died on the drive reports as "the VMM did not attach to the
NIC" (`internal/adapters/outbound/network/carrier.go:48-49`). The permission error survives
only in `fc-stderr.log`, and create's compensation deletes the sandbox directory
that holds it — which is what `internal/adapters/outbound/runtime/firecracker/boot/diagnose.go:12-26`
exists to explain. A staged `vdb` that is not chowned therefore fails as a
network timeout that points at the guest, not as a permission error you can read.

*Encoded in:* `firecracker.stage` chowns the staged writable to
`Config.RunUID:Config.RunGID`, and only that file: the kernel and `vda` are 0444
and read-only for the VMM, so giving them away would only remove the staging
process's own readability (`internal/adapters/outbound/runtime/firecracker/boot/stage/stage.go:78-80`,
`internal/adapters/outbound/runtime/firecracker/boot/stage/stage.go:33-39`). `Config.Chown` is the injection seam because the test process has no
`CAP_CHOWN` to another uid (`internal/adapters/outbound/runtime/firecracker/config/config.go:69-79`);
`TestStageChownsTheWritableToTheVMMUser` asserts the path, uid and gid, and
`TestStageDoesNotChownTheReadOnlyImages` asserts the other two are left alone
(`internal/adapters/outbound/runtime/firecracker/boot/tests/stage_chown_test.go:55`, `:93`).

## Testing

```
cd aiboxd
go test ./...     # no root, no Firecracker, no network (unix sockets in t.TempDir())
go vet ./...
gofmt -l .        # must print nothing; `make fmt` fails otherwise
```

`go.mod` has **six** direct requirements (`go.mod:5-12`):

| Module | Used for |
|---|---|
| `github.com/containerd/ttrpc` | message framing, stream ids, `Client.Call` — the kata-agent transport |
| `google.golang.org/protobuf` | the generated agent message types |
| `github.com/containerd/containerd/v2` | **`pkg/archive` only** — applying an OCI diff tar (whiteouts, hardlinks, xattrs, ownership). It also *can* create device nodes, which is why ingest has to refuse them; see "Ingest strips privileged metadata" |
| `github.com/google/go-containerregistry` | **OCI pull only** — registry token exchange, manifest-list selection, per-blob digest verification |
| `github.com/klauspost/compress` | **`zstd` only, and `internal/adapters/outbound/host/assets` ONLY** — decompressing the kata release archive (`kata-static-<v>-amd64.tar.zst`), which has no gzip fallback. No package in the daemon imports it; it was already an indirect dependency of `containerd/v2` before being promoted, so promoting it changes no build graph. The alternative is shelling out to a `zstd` binary, which makes asset provisioning depend on a tool the operator may not have and cannot pin |
| `github.com/moby/sys/userns` | the user-namespace predicate — used by the ingest artifact tests, whose arbitrary-uid `chown` needs that privilege. It is **not** a control on device nodes: ingest refuses those itself, on every host |

Three different counts get quoted for this module, and they measure three
different things. All three here are measured on this tree with `go 1.27.5`:

| Count | Value | How |
|---|---|---|
| Direct requires | **6** | `go.mod:5-12`, enforced by `internal/domain/sandbox/tests/deps_test.go:74` |
| Modules actually compiled into the binary | **18** | `go list -deps -f '{{if .Module}}{{.Module.Path}}{{end}}' ./...`, deduped; unchanged under `-test` |
| Modules in the build list | **232** | `go list -m all`; 232 unique paths, no duplicates |

**215 of the 232 are never imported.** They are not choices made here — they are
the requirement set of `containerd/v2` and `go-containerregistry`, which declare
`cgroups/v3`, `go-cni`, `cri-api`, `k8s.io/*`, `otel`, `opa`, `bbolt`, `runc` and
the rest whether or not a single package is used. No unimported module is a
separate direct choice, and the build list carries no `replace`, no retraction
and no duplicate version.

The count that matters — for what ships in the binary, for CVE triage of linked
code, and for what `go version -m` reports — is **18**, not 232. The build list
is already module-graph-pruned: the `go 1.27.5` directive is ≥ 1.17, so only the
transitive closure of the 6 direct requires is listed, and `go.sum` (185 lines)
holds only the modules that were needed.

Eighteen linked modules is the cost of not hand-writing a tar extractor and a
registry client: `containerd/v2` contributes `pkg/archive`'s dependency chain,
and `go-containerregistry` its auth, transport and OTel ones. Neither is
hand-written because both operate on untrusted input — a whiteout-aware
extractor and a digest-verifying registry client are exactly where a
reimplementation fails silently.

**containerd appears only as `pkg/archive`** — `aiboxd/internal/adapters/outbound/artifacts/ingest/build.go:19`
is the sole import. No `/v2/client`, no daemon, no CRI, no containerd socket.
The position is unchanged: containerd is an ingestion **library** here and never
a manager; the extraction is a function call, not an RPC.

## Ingest strips privileged metadata, and refuses device nodes

Extraction is containerd's, but it is not trusted to leave the tree safe. Every
layer's diff tar is applied with `archive.Apply`, and ingest then **sanitises the
finished tree before it is packed**, so what enters the shared cache is already
stripped:

1. **`setuid`/`setgid` are cleared**, on files and directories, by
   `StripPrivilegedMetadata` (`internal/adapters/outbound/artifacts/ingest/sanitise.go:76-100`).
   The sticky bit is preserved, so a `01777` `/tmp` does not become `00777`
   (`internal/adapters/outbound/artifacts/ingest/sanitise.go:129-155`).
2. **`security.capability` is removed** (`internal/adapters/outbound/artifacts/ingest/sanitise.go:215-223`). The scope of the
   removal is exactly that one attribute, **not** all of `security.*`: the host's
   renderer labels the tree with `security.selinux`, and removing that either
   fails with `EPERM` or destroys the label the host put there. `security.ima`
   and `security.evm` cannot be created through this pipeline in the first place.
   The syscall is a raw `lremovexattr` (`internal/adapters/outbound/artifacts/ingest/xattr_linux.go:26-41`, syscall number at
   `internal/adapters/outbound/artifacts/ingest/xattr_linux.go:20`) because nothing else in the store needs an xattr API.
3. **Character and block device entries are refused** with the typed
   `ErrDeviceNodeInImage` (`internal/adapters/outbound/artifacts/ingest/sanitise.go:36`). The refusal is raised at the **layer
   header**, inside `applyLayers`' `archive.WithFilter` callback
   (`internal/adapters/outbound/artifacts/ingest/build.go:161-169`), before containerd can `mknod` anything — so it does
   not depend on whether this host permits `mknod`, nor on whether the host is in
   a user namespace (where containerd instead drops device entries silently and
   without error). The post-apply walk keeps an inode-level backstop that unlinks
   the node before returning the error (`internal/adapters/outbound/artifacts/ingest/sanitise.go:90-97`), so no failure path
   can leave a device node on the host.

The order is fixed: strip runs on the finished tree (`internal/adapters/outbound/artifacts/ingest/build.go:66`) and
`pack` runs after it (`internal/adapters/outbound/artifacts/ingest/build.go:130`), so the ext4 that is cached — and every reflink
clone of it — never carried the metadata. And the reason matters as much as the
mechanism: **a hostile image must not be able to place privilege-gaining metadata
on a rootfs shared by many sandboxes.** With no user namespace at the container
level, inode uid 0 is the guest kernel's real root, so a `setuid`-root binary in
an image would be a genuine escalation for the unprivileged user that image
declares.

This closes the `setuid` vector only. **Two gaps are unchanged and are not
mitigated by any of the above:** the container spec uses **no user namespace** —
its namespaces are `mount`, `ipc` and `uts` only (`internal/adapters/outbound/runtime/kata/payload/payload_spec.go:105`) —
and the **full capability set, Ambient included, is still applied** to the
container process and to every exec (`internal/adapters/outbound/runtime/kata/payload/payload_process.go:37`). Nothing
here should be read as "the sandbox is hardened".

*On testing:* `mknod` is `EPERM` on this host (SELinux Enforcing, no `CAP_MKNOD`,
inside `unshare -r` or not), so no test creates a real device node.
`TestIngestRefusesCharDevice` therefore exercises the production decision
function `sanitiseEntry` directly with the mode `Lstat` reports for a char and a
block device, and `TestIngestRefusesCharDeviceThroughTheBuild` injects the
refusal through the `store.strip` seam to pin build's failure path
(`internal/adapters/outbound/artifacts/tests/ingest_privileged_metadata_test.go:334-413`). Both the
unlink before the error and "a real node is refused in a real image" are
**code-path-verified only** — reported as a coverage gap rather than claimed as
tested (`:353-355`).

The user-namespace requirement is real, and `go test ./...` alone does not
cover it: the artifact tests need to `chown` to arbitrary uids to preserve layer
ownership, so outside a user namespace they **skip** rather than fail
(`internal/adapters/outbound/artifacts/tests/support_test.go:109-123`, which tells you to run
`unshare -r go test ./...`). A green `go test ./...` on a host without that
privilege is therefore a subset, not the whole suite. `make test` (`Makefile:210-211`)
is plain `go test ./...`; `make test-userns` (`Makefile:251-256`) is the wrapper
that runs it inside `unshare -r`, and it fails rather than silently skipping when
`unshare` is missing.

The hand-rolled alternative was **considered and not taken**, and the reason is
a trade, not a proven outcome: no prototype exists and none was measured, so
nothing is claimed about how it would have performed. What is claimed is the
failure mode avoided — roughly 500 lines of framing and codec whose bug is a
wrong field number silently mis-encoding guest configuration. That decision is
recorded in `internal/domain/sandbox/tests/deps_test.go`.

`internal/domain/sandbox/tests/deps_test.go::TestDirectDependenciesAreOnTheApprovedList` reads
`go.mod` and fails on any direct require outside that six-module list, each
entry carrying its own reason, so the set can only grow by an explicit edit.
Indirect requires are deliberately not asserted on, because they follow from the
direct graph.

Most tests are table-driven with `t.Run` subtests. Some suites drive real
infrastructure instead. The transport and kata-adapter tests start a genuine
`ttrpc.Server` on a unix socket inside `t.TempDir()` — for the adapter, behind a
listener that speaks the real `CONNECT`/`OK` handshake — so framing, protobuf
encoding and status encoding are exercised rather than mocked
(`internal/adapters/outbound/runtime/kata/tests/facade_test.go:26-32`). The HTTP tests wire a real
`app.CreateSandbox` against the fakes and compare the bodies with the golden
fixtures in `internal/adapters/inbound/daemon/testdata/`. Finally,
`internal/adapters/outbound/fake` records call labels into a shared `Recorder`, so
ordering assertions are made across adapters.

## Running

```
aiboxd run -backend=fake
```

`-config` is the **root** flag and precedes the command:
`aiboxd -config /etc/aiboxd/config.toml run`. Precedence, highest first:
command-line flags, then the environment, then the `-config` file, then the
built-in defaults.

`aiboxd config -config PATH [-json]` validates a config file **offline** — no
daemon, no environment, no run flags and no host reads: it does not stat the
assets, open the log file or touch the token file. `-config` is required and has
no default; `AIBOXD_CONFIG` is not read. It parses the same strict TOML subset
as `run` and prints the values the file actually set, sorted, with `auth-token`
always `(redacted)`. `-json` emits `{"config":…,"values":{…},"log":{…}}` and
omits `log` when there is no `[log]` table. Exit 0 valid, 1 file/config error,
2 usage.

Flags that exist under either backend:

| flag | meaning |
|------|---------|
| `-backend` | `fake` (default) or `real`; selects every adapter the binary wires (`internal/adapters/inbound/cli/backend/facade.go`). An unknown value fails startup |
| `-image` | image reference to launch (default `alpine:3.20`) |
| `-mem` | guest memory in MiB (default `sandbox.MinMemoryMiB`, 256) |
| `-vcpus` | guest vCPU count (default 1) |
| `-exec` | command the demo runs in the guest (default `/bin/sh -c true`) |
| `-gid-policy` | `root` or `from-uid`, for an image whose `User` names only a uid; `AIBOXD_GID_POLICY` is consulted when the flag was not set explicitly; validated at startup and carried into the container spec and the artifact store |
| `-http` | listen address for the Vercel-compatible API (e.g. `127.0.0.1:8081`); empty runs the demo instead. The server serves only the API — the demo's sandbox is not created, so a list does not depend on whether the demo ran. `AIBOXD_HTTP` is consulted when the flag was not set explicitly. The daemon-client verbs (`create`, `list`, `get`, `exec`, `stop`, `start`, `stdin`, `logs`, `fs`) read the same chain — `-http`, then `AIBOXD_HTTP`, then the config file's `http` — and dial `127.0.0.1:8081` when none of them supplies an address, so `aiboxd list` works against the installed service with no environment |
| `-image-map` | path to an `imagemap.json` replacing the compiled-in table; the map is loaded before anything else so a bad table fails startup with the entry named |
| `-auth-token` | the shared bearer token every request must present as `Authorization: Bearer <token>`. `AIBOXD_AUTH_TOKEN` is consulted when the flag was not set explicitly; the flag wins if both are. **If none of flag, env or config supplies one, `run` generates 32 random bytes and persists them `0600` at the token file** (default `/var/lib/aiboxd/token`, see `-token-file`), printing only the path — so there is nothing to invent or paste. An existing file is reused byte-for-byte across restarts. A supplied token wins over the file. There is no unauthenticated mode and no default token; an explicitly empty value is an error, not "generate instead". The value is never logged |
| `-token-file` | path of the token file `run` generates or reads and the daemon clients read. Resolution order: `-token-file`, then `AIBOXD_TOKEN_FILE`, then the config file's `token-file` key, then `/var/lib/aiboxd/token`. Moving it off `/var/lib/aiboxd` means its directory must exist and be root-owned (the unit's `StateDirectory=aiboxd` only creates `/var/lib/aiboxd`) |
| `-dns` | the guest's resolver list. Repeatable and comma-separated (`-dns A,B -dns C` accumulates **in order**, because resolv.conf is tried front to back — a plain `StringVar` would keep only the last). Resolution order: `-dns` when set, else `AIBOXD_DNS`, else derived from `/etc/resolv.conf`, **skipping every `127.0.0.0/8` entry** as unreachable from a sandbox netns. A list that leaves nothing usable is a startup error naming the flag and the variable, not an empty resolver. Loopback is refused from all three sources with the same named sentinel error (`errSystemdResolvedStub`) (`internal/adapters/inbound/cli/options/dns/dns.go`) |

These exist under `-backend=real` only. The two binaries and the guest images
default to the demo's, and every required path is checked before anything is
constructed:

| flag | meaning |
|------|---------|
| `-jailer`, `-firecracker` | the two binaries the runtime adapter execs; the firecracker basename names the jail and the pid file |
| `-kernel`, `-rootfs` | the guest kernel and the **kata guest rootfs** (`vda`), both booted read-only. Neither is the OCI image: the image is packed into the per-sandbox `vdb` — see "The three drives" |
| `-chroot-base` | **required, no default**: the jailer's `--chroot-base-dir`. `-backend=real` claims this directory **exclusively** for the process lifetime — see "Startup: the chroot-base lock and the orphan sweep" |
| `-cache-dir` | **required, no default**: the OCI artifact cache, on a reflink-capable filesystem |
| `-netns-dir` | where `ip netns` keeps namespace handles (default `/var/run/netns`); created by `run` if absent and it can |
| `-assets-dir` | the root the four asset paths derive from (default `/usr/share/aiboxd/assets`). Absolute; a relative value is made absolute once against the CWD. A supplied `-jailer`/`-kernel`/etc. wins over the derived path |
| `-vmm-uid`, `-vmm-gid` | one pair, passed to the jailer **and** to the TAP owner, so they cannot drift |

### Design notes

The daemon's own help is the manual page: `aiboxd help`, `aiboxd <command> -h`.
Each is rendered from the same flag registrations the binary parses, so an option
cannot be documented without existing.

### Driving a running daemon

`aiboxd sandbox …` is **in-process** and **fake-backend only**: the sandbox it
creates lives in that one invocation, so a later call starts with an empty list,
and `-backend=real` is refused with a clear error because a real VM must be owned
by the running daemon. The top-level daemon
clients below — `create`, `list`, `get`, `exec`, `stop`, `start`, `stdin`, `logs`
and the `fs` group (`fs write`, `fs read`, `fs mkdir`) — are the opposite: they are
**clients** of a running daemon, over its HTTP API (`internal/adapters/outbound/client`), so
they see the sandboxes the daemon holds. The address comes from `-http`, then
`AIBOXD_HTTP`, then the config file's `http`, then the default
`127.0.0.1:8081` — the address the example config and the unit use — so a plain
`aiboxd list` reaches a daemon started there; the credential from `-auth-token`,
then `AIBOXD_AUTH_TOKEN`, then the config file, then the token file `run`
generates (path from `-token-file`, then `AIBOXD_TOKEN_FILE`, then the config
file's `token-file` key, default `/var/lib/aiboxd/token`). The token is sent to whatever listens at the resolved address, the
default included: on a shared host treat `127.0.0.1:8081` as daemon-owned, since a
local process that binds it while the daemon is stopped receives the credential.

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
a refusal prints the daemon's code — `sandbox_not_found: …`,
`sandbox_capacity_exhausted: …` — rather than an HTTP status. `stdin`, `logs`,
`fs write`, `fs read` and `fs mkdir` exit 0 on success, 1 on a daemon/IO failure
and 2 on a usage or config failure; `exec -detach` exits 0 started, 1 failure,
2 usage; a waiting `exec` keeps the guest exit-status pass-through. Under
`-backend=fake`, `stdin` and `fs write`/`read`/`mkdir` answer
`501 not_implemented` and exit 1 — they need `-backend=real`; `create`, `list`,
`get`, `exec`, `stop`, `start`, `logs` and `exec -detach` work against `fake`.

Shell completion is not implemented.

**Why `-backend` defaults to `fake`.** The default is what `make conformance`
exercises: the target starts the daemon with a `-config` file and no `-backend`,
so the default must be the one that needs no assets, no root and no jailer. A
default of `real` would make the conformance run a host-dependent test — it would
pass only where the assets happen to be installed, and fail with a missing-asset
message that says nothing about the wire layer being tested.

**What `make conformance` proves.** It builds the binary, starts it on a temporary
config, and drives the Vercel Sandbox API end to end through 8 steps: create,
get, list, runCommand (stdout and a non-zero exit), stop, the stop/resume
round-trip (`410 sandbox_stopped` → SDK `withResume` → `GET ?resume=true` → retry
once, new session epoch), and the explicit-snapshot lifecycle (capture, get,
list, create-from, delete with `410 snapshot_not_found` and a scoped delete).
It proves the HTTP surface and the use cases behind it against the scripted
`fake` adapters. It does **not** prove a guest booted: that needs `-backend=real`,
a jailer, a kernel and a Kata rootfs, and is a separate, host-specific run.

### VM assets

Four of the seven entries `realAssets()` checks are downloadable files; the
paths above are the defaults the code expects, and `aiboxd assets fetch` fetches
them there. `assets/` **is gitignored** (`.gitignore:11`), so these are reproduced
by the provisioner, never committed.

The four paths derive from `-assets-dir` (default `/usr/share/aiboxd/assets`),
resolved once after the flag/env/config chain. They are **not** relative to the
working directory, so `systemctl start` and `sudo` work without chdir.

The pinned assets support **amd64 / x86_64 only**: Firecracker ships x86_64
binaries and the Kata archive is amd64. `aiboxd assets` refuses any other host
architecture with an error naming the observed and supported architectures
(`internal/adapters/outbound/host/assets/fetch/model.go:29-46`).

| file | what it is for | source |
|---|---|---|
| `firecracker-v1.17.0-x86_64` | the VMM the jailer execs (`-firecracker`); its basename names the jail and the pid file | Firecracker release v1.17.0 |
| `jailer-v1.17.0-x86_64` | the jailer that sets up the chroot and drops privileges (`-jailer`) | same release |
| `vmlinux.container` → `vmlinux-6.18.62-211` | the guest kernel (`-kernel`), booted as a raw bzImage | kata-containers 4.4.0 static tarball |
| `p1.erofs` | the **shared read-only `vda`** (`-rootfs`): the kata guest rootfs, booted `root=/dev/vda ro rootfstype=erofs` | kata-containers 4.4.0 static tarball |

- Firecracker: <https://github.com/firecracker-microvm/firecracker/releases/tag/v1.17.0>
- Kata: <https://github.com/kata-containers/kata-containers/releases/tag/4.4.0>

`aiboxd assets` is a group of the one binary, not a second program and not a shell
recipe: `aiboxd assets fetch` (which `make assets` wraps), `aiboxd assets status`,
`aiboxd assets verify`, `aiboxd assets clean`. The erofs cannot be fetched from a
URL — it has to be **carved out of partition 1** of `kata-containers.img`, which
is what the provisioner does; the carve is verified byte-identical to a
known-good file.

Every installed asset is committed durably: temp file, `fsync`, rename, then
`fsync` of the destination directory, and the archive and symlink renames use
the same sequence (`internal/adapters/outbound/host/assets/fetch/durability.go:89-115,120-143`; the directory `fsync`
ignores `EINVAL`/`ENOTSUP` at `internal/adapters/outbound/host/assets/fetch/durability.go:39-50`).

The `p1` in `p1.erofs` is the partition number. `kata-containers.img` is an MBR
disk image whose partition 1 (type `0x83`, first LBA 6144, 190464 sectors =
97,517,568 bytes) is an erofs filesystem. Attaching the image whole fails
(`docs/FEASIBILITY.md:1075`, `cannot find valid erofs superblock`); the carved
partition boots. The provisioner (`internal/adapters/outbound/host/assets`) parses the MBR, streams
the partition out, and checks for the erofs magic `0xE0F5E1E2` at offset 1024
**before** installing.
The result is byte-identical to a known-good `p1.erofs` (verified 2026-12-18).

The erofs itself is the kata guest OS (systemd + kata-agent + rustjail) and is
shared by every sandbox — it is copied into each jail, never cloned or written.
It cannot be built here: that needs kata's osbuilder toolchain.

The writable `vdb` is **not** an asset. It is generated at runtime from the OCI
image by `internal/adapters/outbound/artifacts/ingest/build.go:66-214` (layers → `mkfs.ext4
-d`) and reflink-cloned per sandbox at `internal/adapters/outbound/artifacts/store.go:247-250`, `internal/adapters/outbound/artifacts/disk/sandbox_disk.go:91`.

The three other entries `realAssets()` checks are **not** fetched, because they
are operator-created directories: `-chroot-base` and `-cache-dir` (both required,
no default, and both on a reflink-capable filesystem) and `-netns-dir`.

Nothing else from the kata tarball is installed: OVMF/edk2 `.fd`, `System.map-*`,
`vmlinuz-*`, the initrds and `kata-containers*.img` have no code reference.
Firecracker boots with `--no-api` and direct kernel boot (`internal/adapters/outbound/runtime/firecracker/boot/config/config.go:65-66`), so
there is no firmware stage.

### Installing

`aiboxd assets fetch` populates `assets/` at the repo root. The daemon does not
read that: its compiled-in default is `/usr/share/aiboxd/assets`
(`internal/adapters/inbound/cli/options/assets/assetroot.go:44`, pinned by
`TestDefaultAssetsDirIsTheInstalledTree`), and `contrib/aiboxd.service` passes
it absolutely on `ExecStart`. `aiboxd install` is the step that puts it there.

```
aiboxd install                                  # PREFIX=/usr/local, DESTDIR=
aiboxd install -destdir /tmp/stage               # same tree under /tmp/stage
aiboxd install -prefix /usr -assets-prefix /srv/aiboxd/assets
```

With no `-binary`, `aiboxd install` installs the executable that is running the
command; `-unitdir` defaults to `<prefix>/lib/systemd/system`, so a `-prefix`
install puts the unit under the same prefix as the binary. The systemd unit
template is embedded in the binary (`contrib/embed.go`), so an installed binary
needs no checkout beside it. `make install` is a wrapper around this, so the
Makefile variables `PREFIX`, `DESTDIR` and `ASSETS_PREFIX` still work.

| what | where | how |
|---|---|---|
| the binary | `$(DESTDIR)$(PREFIX)/bin/aiboxd` | built with `go build`, then copied with mode 0755 |
| the unit | `$(DESTDIR)$(PREFIX)/lib/systemd/system/aiboxd.service` | generated from the embedded `contrib/aiboxd.service` with `<BINARY>`, `<CONFIG_PATH>` and `<ASSETS_DIR>` replaced by the install options, so a relocated install cannot produce a unit pointing elsewhere |
| a config example | `$(DESTDIR)/etc/aiboxd/config.toml.example` | mode 0644, always written |
| the config | `$(DESTDIR)/etc/aiboxd/config.toml` | mode 0644, written on first install only when absent and never overwritten; the installed unit reads this path |
| the assets | `$(DESTDIR)$(ASSETS_PREFIX)/` | **five files only**, ~138 MB |

`ASSETS_PREFIX` defaults to `/usr/share/aiboxd/assets` — the binary's own
default, hard-coded in the Makefile rather than derived from `PREFIX`. Deriving
it would put the assets at `/usr/local/share/aiboxd/assets` while the binary and
the unit still looked in `/usr/share`, which is exactly the defect this target
exists to prevent. Change it only together with `assets-dir` in the config.

**Host runtime dependencies and packaging.** At runtime `-backend=real` invokes
these host tools: `ip` (`iproute2`) for netns, veth, TAP and route lookup;
`iptables` and/or `nft` (`iptables`, `nftables`) for egress NAT, preferring
iptables and falling back to nft; `sysctl` (`procps-ng` on Arch, `procps` on
Debian) for forwarding and proxy-ARP; `cp --reflink=always` (`coreutils`) for
per-sandbox disk reflinks; `mkfs.ext4` (`e2fsprogs >= 1.43.3`) for packing OCI
layers into ext4 artifacts; and `systemd` for the unit. The Debian and Arch
templates in `../packaging/` (see [`../packaging/README.md`](../packaging/README.md))
list those dependencies, pin the asset hashes and stage assets at build time
with `aiboxd assets fetch` — no post-install network hook. They are templates,
not a tested package build.

**The five files, and what is deliberately not copied.** `INSTALL_ASSETS` is the
list `aiboxd install` copies (the authoritative copy is `Assets`/`planAssets` in
`internal/adapters/outbound/host/install/install.go:44-58`), and it is the five outputs of `fetch.Plan`
(`internal/adapters/outbound/host/assets/fetch/model.go:172`) — which are also the daemon's four
defaults plus the kernel symlink. Everything else in `assets/` is an **input** to
the provisioner, not something the daemon reads:

| in `assets/` | size | copied? |
|---|---|---|
| `kata/kata-static-4.4.0-amd64.tar.zst` | 999 MB | **no** — an input (`InputArchives`, `internal/adapters/outbound/host/assets/fetch/files.go:54-60`); re-fetched, not installed |
| `kata/rootfs-extracted/` | 156 MB | **no** — scratch from an extraction |
| `boot/`, `firecracker/`, `rpm/` | small | **no** — scratch/local notes and scratch |
| the five `INSTALL_ASSETS` files | 138 MB | **yes** |

The whole of `assets/` is 1.3 GB; the installed tree is 138 MB.

`install` is idempotent (atomic temp-file writes replace an existing file) and
**fails loudly before writing anything** if any of the five is absent, because a
unit installed beside no assets is a `Restart=on-failure` loop. It only
`Lstat`-checks presence and does not hash-verify: run `aiboxd assets verify` /
`make assets-verify` first. Each file is written to a temp file in the
destination directory, `fsync`'d, renamed into place, and the destination
directory is `fsync`'d; a symlink is replaced atomically the same way, so an
interrupted install cannot leave a half-written binary, unit or link
(`internal/adapters/outbound/host/install/install.go:255-340`; the directory
`fsync` ignores `EINVAL`/`ENOTSUP` at
`internal/adapters/outbound/host/install/fs.go:65-85`). The config file is the
one write guarded by an existence check: an existing `config.toml` is never
overwritten (`internal/adapters/outbound/host/install/install.go:230-242`).

`make uninstall` removes the eight installed files it wrote (binary, unit,
config example and five assets) and leaves empty directories in place. It never
`rm -rf`s the asset root: that path may hold an operator's own files, and
deleting the wrong tree is worse than having no uninstall. `/etc/aiboxd/config.toml`,
`/var/lib/aiboxd` (the generated token, the jail) and `/var/log/aiboxd.log` are
kept for the same reason — they are state or operator settings, not
installation.

**Checksums.** `aiboxd assets fetch` verifies every asset against a hash pinned in
`internal/adapters/outbound/host/assets/fetch/model.go:27-30,52-56,111-121` — never against a Makefile variable, so the checksum
and the code enforcing it cannot drift apart. Firecracker's two binaries use
the hashes from the release's own `SHA256SUMS`. **Kata publishes no checksum
file**, so the kata artifacts (tarball, vmlinux, p1.erofs) are **TOFU
(trust-on-first-use)**: the observed sha256 was pinned on 2026-12-18 with the
date recorded. A pinned TOFU hash still catches a corrupted download, which is
the point — but it does not prove the upstream artifact untampered.

**`p1.erofs` is not a member of the kata tarball.** Listing
`kata-static-4.4.0-amd64.tar.zst` with `tar --zstd -tf` shows no `.erofs`
member; it carries `kata-containers*.img` instead. That is not a gap in
`aiboxd assets fetch` — it is why the carve exists. The tarball supplies the kernel
and the disk image; the provisioner derives the rootfs from the image's partition 1.
`verified` 2026-12-18.

Without `-http` it runs the demo. Output re-measured on this host on 2026-12-17
with the default backend (`aiboxd run`, exit 0):

```
created sb-1 from alpine:3.20 (256MiB, 1vcpu): state=ready machine=4000 net=netns-sb-1 tap=tap-sb-1 guest=10.0.0.2/30
boot order: artifact.Materialize -> artifact.Writable -> network.Attach -> runtime.Boot -> network.Carrier -> agent.WaitReady -> agent.Provision
exec "/bin/sh -c true": exit=0 stdout="ok"
stopped sb-1: state=stopped
second stop: nil (idempotent)
exec after stop: refused (sandbox is not ready: sandbox "sb-1" is stopped)
```

The `boot order` line is the recorder's call list printed after the create
returns (`internal/adapters/inbound/cli/daemonrun/lifecycle.go:160-164`), so it is the order that executed, not a
comment — which is why it gained `artifact.Writable` when the clone became its
own step.

### Proving a guest, against a daemon already running

The demo above and `make conformance` both run on the doubles by default. To ask
a real guest what it is, start the daemon privileged with `-backend=real` (the
flags in the table above, plus `-http` and `-auth-token`), then point the guest
suite at it:

```
AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> make conformance-guest
```

Both halves are mandatory. The daemon will not start with `-http` and no token,
and `conformance/guest.mjs` refuses to run without `AIBOXD_AUTH_TOKEN`,
naming the variable (`conformance/guest.mjs:32-45`): it sends the value as the
SDK's `token` option, which reaches the wire as `Authorization: Bearer <token>`
— the daemon accepts no other header, query parameter or scheme. The token is
read verbatim, never trimmed, so the daemon's value and this variable must match
byte for byte; it is never printed.

It requires `AIBOXD_URL` and never starts or builds a server
(`Makefile:142-151`), so there is no self-contained variant and no fake backend can
satisfy it. It prints each observed value, exits non-zero on any failed
assertion, and stops every sandbox it created on every exit path
(`conformance/guest.mjs:14-21,314-332`).

### The resume-spike

`aiboxd/cmd/resume-spike` is a standalone proof harness for the stop/resume
path on a real guest. It boots a sandbox, writes a marker in the container
rootfs, reads `boot_id` and `/etc/resolv.conf`, flushes the guest filesystem
with a bounded `/bin/sync`, stops the VM (`Runtime.Stop` + `Network.Detach`,
keeping the writable), boots a **second fresh VM** on the same preserved disk,
re-runs the Provision RPC sequence, and asserts the marker is byte-identical,
`boot_id` changed, `exec` works, the container rootfs is intact and the resolver
is present. The flush is mandatory: `Stop` SIGKILLs the VMM, so unflushed writes
die in page cache (the first real run lost its marker exactly this way).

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

Shutdown does not stop sandboxes. `serveHTTP` cancels the `HTTP` server on
`ctx.Done()` and returns; nothing walks `Repo` and nothing signals a VMM
(`internal/adapters/inbound/cli/daemonrun/serve.go:165-177`). That is not an oversight in the request path —
it is a consequence of the spawn: `Boot` starts the jailer with
`SysProcAttr{Setsid: true}` (`internal/adapters/outbound/runtime/firecracker/boot/launch/launch.go:80`),
deliberately, so the VM does not share the daemon's session. `Repo` is also
in-memory (`internal/domain/sandbox/store/repo.go:50,70`), so a restarted daemon has no record of
what the previous one left running. Before this change the daemon therefore
started on top of whatever a previous life had left behind: live VMMs, and jail
directories that no code would ever remove.

`Pdeathsig` was considered for this and **rejected as insufficient**.
`PR_SET_PDEATHSIG` is cleared across `execve`, and the jailer `execv`s into the
VMM, so a death signal set on the jailer cannot reach the process that actually
orphans. It is not a fix and not a planned one. What replaces it is a startup
sweep, which is the only point where the host's own state can be reconciled —
the daemon is about to own the base again, and its in-memory repo is empty.

Two things happen before `net.Listen` (`internal/adapters/inbound/cli/daemonrun/serve.go:127-139`), in this
order, and the order is the contract (`internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:68-76`):

1. **The lock.** `-backend=real` takes `LOCK_EX|LOCK_NB` on
   `<ChrootBase>/.aiboxd.lock` and holds the descriptor for the process
   lifetime (`internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:97-101,112-120`; never closed while serving,
   `internal/adapters/inbound/cli/daemonrun/serve.go:127-132`). **A second daemon pointed at the same base fails to
   start**, with `another aiboxd holds the chroot base lock: <path>`
   (`ErrLockHeld`, `internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:27`; wrapped with the path at `internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:199`). It
   fails, it does not warn and it does not wait: `LOCK_NB` is deliberate, because
   a daemon blocking on a held lock under a service manager looks like a slow
   start with no error (`internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:188-190`). `-backend=fake` takes no lock and creates no
   lock file at all (`internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:90-92`).
2. **The sweep**, under that lock. `Runtime.SweepOrphans` reads one level,
   `<ChrootBase>/<exec-base>/`, and never walks deeper — deeper would find a
   jail's own `root/` and treat a jail's contents as a jail
   (`internal/adapters/outbound/runtime/firecracker/sweep/sweep.go:49-53`). A missing jail level is
   "swept nothing", not an error (`:55-60`); a stray non-directory at that level
   is left alone (`:66-70`).
3. **The netns reconcile**, still under the same lock and AFTER the jail sweep
   (`startup_sweep.go`, `internal/adapters/outbound/network/reconcile/reconcile.go`). Sandbox ids
   restart at `sb-1` on every daemon process and `netnsName` is a pure function
   of the id, while `<NetNSDir>` (`/var/run/netns`) is outside `-chroot-base`
   and survives a restart; without this the first post-restart create collides
   `EEXIST` with the previous daemon's handle. A handle is deleted **only** when
   no process holds its nsfs inode: each `netns-*` handle's `(st_dev, st_ino)` is
   matched against every `/proc/<pid>/ns/net`. Inode matching is the only
   available proof of liveness — the handle is reachable only through the bind
   mount held by processes started with `--netns <NetNSDir>/<NetworkID>`
   (`internal/adapters/outbound/runtime/firecracker/boot/launch/launch.go:70`), and `kill -0` cannot attribute a pid to a namespace. A
   handle that cannot be stat'd is **kept**, and an unreadable `/proc` aborts the
   reconcile rather than deleting everything. Delete-then-add and per-boot-unique
   names are both rejected: the first steals a live namespace, the second
   contradicts the id-derived name and hides surviving orphan VMMs from
   `ip netns list`. `Attach` applies the same rule at the point of use — it
   deletes a namespace only when its own `ip netns add` succeeded, so an `EEXIST`
   never runs `ip netns del` on somebody else's (possibly live) namespace.

Per jail directory there are exactly three verdicts
(`internal/adapters/outbound/runtime/firecracker/sweep/sweep_plan.go:11-27`, decided in this order at
`internal/adapters/outbound/runtime/firecracker/sweep/sweep_plan.go:105-128`):

| state | verdict |
|---|---|
| no pid file, unparsable, or non-positive pid | remove the jail, no signal — the proof is not even consulted |
| pid not alive | remove, no signal |
| pid alive but a zombie | remove, no signal (only reaping is outstanding, and reaping belongs to whoever spawned it) |
| pid alive, ownership **proven** | `SIGKILL`, then the existing 2 s `awaitGone`, then remove |
| pid alive, ownership **not** proven | **keep the directory, log one line, never signal** |

**A pid is signalled only if ownership is proven by all three probes.** Anything
less is kept and logged. That rule is the reason this is safe to run as root: the
default outcome for a process whose ownership cannot be shown is no action at all
(`internal/adapters/outbound/runtime/firecracker/sweep/sweep_plan.go:122-125`, `internal/adapters/outbound/runtime/firecracker/sweep/sweep.go:110-132`). The proof is in
`internal/adapters/outbound/runtime/firecracker/sweep/ownership.go`:

1. `/proc/<pid>/root/fc.json` stats — the process is chrooted into a jail of this
   layout (`internal/adapters/outbound/runtime/firecracker/sweep/ownership.go:88-91`, `errProbeJailConfig`).
2. `/proc/<pid>/exe` reads back as `/<exec-base>` — the process runs the jail's
   own copy of this adapter's configured binary (`internal/adapters/outbound/runtime/firecracker/sweep/ownership.go:93-100`, `checkJailExec`,
   `errProbeExecFile`).
3. `/proc/<pid>/root/serial.log` stats — this adapter's `launch()` created it, so
   this adapter booted this jail (`internal/adapters/outbound/runtime/firecracker/sweep/ownership.go:102-104`, `errProbeConsole`).

Each failure has its own named error, so the kept-jail line says *which* probe
failed. The proof reads `/proc` only; it never signals and never mutates
(`internal/adapters/outbound/runtime/firecracker/sweep/ownership.go:75-76`). A kill that cannot be confirmed gone keeps the tree for the same
reason `Stop` does — the tree is the evidence, and unlinking it under a live VMM
is worse than leaving it (`internal/adapters/outbound/runtime/firecracker/sweep/sweep.go:71-84,100-108`). The signal is a single pid, never a
process group (`internal/adapters/outbound/runtime/firecracker/sweep/sweep.go:110-139`).

The safety rule in this table is why constraint 2 below is load-bearing here
too: the proof is reachability and identity through the process's own root and
its own executable, **not** a string compare of `readlink /proc/<pid>/root`
against the jail path. `internal/adapters/outbound/runtime/firecracker/sweep/ownership.go:21-24` states that rejection and cites
`internal/domain/sandbox/ports/runtime.go:99-102` and the demo's confinement section
(`demo/jailer-net/run.sh:718-737`), which prints that readlink string for the record only and asserts reachability instead (see constraint 2).

Failure rules differ, and deliberately so (`internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:61-63`):

- **A sweep error is logged and startup continues**
  (`"startup sweep failed (continuing): %v"`, `internal/adapters/inbound/cli/backend/sweep/startup_sweep.go:116-118`). An untidied base
  is recoverable; a control plane that refuses to serve is not.
- **A lock error fails startup** (`internal/adapters/inbound/cli/daemonrun/serve.go:127-132`). Two owners of one chroot
  base would sweep each other's live jails.

On success the log is one summary line per step
(`startup_sweep.go`, format exactly
`startup sweep: %d jail(s) removed, %d orphan(s) killed, %d kept` for the jails
and `startup netns reconcile: %d netns handle(s) removed, %d kept` for the
namespaces). Under `-backend=fake` none of this runs and there is no summary
line.

The VMM's behaviour on daemon death at the kernel level — whether a `SIGKILL`ed
daemon's `Setsid` VMM genuinely survives — is **not established here**. It is
unverified pending a probe. The sweep does not depend on the answer: it also
clears the dead-directory case, and it is correct whether or not the VMM
survived.

## What is still fake or unwired

"The adapter exists" and "a test on this host exercises it" are different
claims, and they are stated separately here.

- **The default backend is the doubles.** Under `-backend=fake` every port is
  served by `internal/adapters/outbound/fake` (`internal/composition/wiring/open.go:21-31`): no
  Firecracker process is started, no jailer is invoked, no netns or TAP is
  created and no ext4 artifact is built. The fake artifact store invents its paths
  under `/fake/artifacts/` and models the split the real store has — `Materialize`
  reports no writable, `Writable` mints one per sandbox — so a per-ref call cannot
  be mistaken for a per-sandbox disk (`internal/adapters/outbound/fake/artifact.go:12-19`,
  `:48-75`); the fake machine derives a vsock path that binds nothing
  (`internal/adapters/outbound/fake/runtime.go:31-36`). The command route is served here
  too, but from a two-step script rather than from a shell (`internal/composition/wiring/wiring.go:223-230`).
- **`-backend=real` is wired, and it has completed a create against a real
  microVM.** All four driven-port adapters — runtime, network, artifacts, agent —
  are constructed (`internal/composition/wiring/open.go:20-38`, `internal/composition/wiring/real.go:68-121`), and the selection itself is covered by tests
  — `TestStreamSelectionFollowsTheBackend`,
  `TestFileSystemIsWiredForTheRealBackend`, `TestVMIDsFeedBothAdapters`,
  `TestBackendRealRequiresAssets` — but those assert configuration and call order,
  not a boot. A privileged run of the conformance suite's seven steps all
  returned OK against `-backend=real`, with `Sandbox.create` at 4,661 ms against
  24 ms on the doubles; the suite now has eight steps (the explicit-snapshot
  step) and `make conformance` passes 8/8. **What that does not prove is guest
  identity from the assertions.** The suite's two command assertions are
  `echo hello` → `hello\n` (`conformance/live.mjs:123-135`) and
  `sh -c "exit 7"` → `exitCode 7` (`:138-149`), which are exactly what the fake's
  script answers (`internal/composition/wiring/wiring.go:223-230`,
  `internal/adapters/outbound/fake/stream.go`), because one suite had to pass against both;
  `make conformance` on the default backend prints the same OK lines here,
  `got … want …` text included. What separates the two runs is that the backend
  cannot fall back (`internal/adapters/inbound/cli/options/assets/assets.go:35-58`), that under `real` the
  streaming port is the guest agent and not the script (`internal/composition/wiring/real.go:68-121`,
  `selectStream` at `internal/composition/wiring/wiring.go:202-210`), and the 4.7 s boot against 24 ms.
  **Guest identity is proved by a separate suite, and it is the primary
  evidence.** `conformance/guest.mjs` runs via `make conformance-guest`
  (`Makefile:142-151`): it requires `AIBOXD_URL`, never starts or builds a
  server, and so can only be pointed at a `-backend=real` daemon. It needs no
  model and no provider key, which makes it deterministic and re-runnable — a
  gate, not an anecdote. A run against a privileged daemon on 2026-12-17
  returned OK at every step — 10/10, for the suite at that time; the suite has
  since grown to 32 steps, including the stop/resume and snapshot round-trips,
  and passed 32/32 against `-backend=real` (`conformance/FINDINGS.md` §8.3). Its
  original five assertions, each through `Sandbox.runCommand`: `uname -sr` returns exactly
  `Linux 6.18.62`, two fields parsed apart, resting on the `-kernel` image
  (`vmlinux-6.18.62-211`; `internal/adapters/outbound/runtime/firecracker/boot/config/config.go:65-66` renders no release arg) and on a double's
  `hello\n` parsing to one field (`guest.mjs:48-53,161-181`); `uname -a` is
  non-empty and carries no `microsoft`/`wsl` marker, the weakest of the five
  because it excludes one failure mode rather than proving a guest
  (`:58,184-196`); `echo <per-run token>` returns the token, which exists only in
  that command's argv and is never shell-expanded (`:64,199-208`); a token
  written to `/aiboxd-writable-probe` in one exec is read back in a second,
  separate exec (`:230-268`); and two sandboxes report different `boot_id`s,
  each a UUID (`:283-312`), which is per-kernel-boot and so cannot repeat if one
  boot served both. **Both sandboxes were created in one daemon run and their
  `boot_id`s differ** (`b57c5975-…` against `6422f28f-…`), so the daemon mints a
  separate microVM per sandbox rather than reusing one. The persistence assertion
  is deliberately no stronger than cross-exec visibility: **do not assert an
  attribution we do not manage.** The step does not run `df -P /`, which would
  require `/` to be a `/dev/` block device: what the guest mounts `vdb` as is
  Kata's storage layout, not a aiboxd property, and a gate on it would fire for a
  reason that is not a aiboxd defect (`:219-226`). Nothing here claims the
  writable disk, the device, the filesystem type, or that a write reached disk
  rather than a cache — a reader who expects a disk-attribution check will not
  find one, and its absence is the decision. **The agent-loop's `uname` run is
  the model-chosen counterpart to this suite, and its `lorem` run is the stronger
  one**: `make agent-demo` drove a model through an OpenAI-compatible
  endpoint with `generateText`, the model chose
  `uname -a`, and the sandbox returned
  `Linux sb-2 6.18.62 #1 SMP Tue Nov 17 12:01:13 UTC 2026 x86_64 Linux` with exit 0
  against the same privileged daemon. (The `lorem` run on 2026-12-18 was 4
  steps, `finishReason: stop`, sandbox `sb-6`: the model's first `write_file`
  landed at `/vercel/sandbox/notes/README.md`, created the missing parent
  itself, and the guest's `ls -l` / `cat` / `wc -l -w -c` reported 441 bytes
  and `7 67 441`; recorded under `fs/write` below and in `docs/FEASIBILITY.md`
  §2.) The doubles answer `hello\n`/exit 0 for any
  command and never read it (`internal/composition/wiring/wiring.go:223-230`,
  `internal/adapters/outbound/fake/stream.go:154-159`), so that line cannot be theirs;
  `6.18.62` is the `-kernel` image and `sb-2` is the sandbox id sent as the
  guest's hostname (`internal/adapters/outbound/runtime/kata/payload/payload_sandbox.go:39`,
  `internal/domain/sandbox/usecase/provision.go:59`). The demo fails the run if the model skips the
  tool or if a result matches the script for a command that could not produce it
  (`demo/agent-loop/main.mjs:202-204`, re-checked at `:641-644`), and it exited
  0. The model only reported what the tool returned; the guest identity rests on
  the same kernel and hostname facts the suite asserts, not on the model
  verifying anything. The conformance suite still cannot tell the two backends
  apart. The adapters' own suites still run without
  root: the Firecracker tests write a stub jailer script into `t.TempDir()`
  (`internal/adapters/outbound/runtime/firecracker/tests/facade_test.go:55`) and the network
  tests substitute `network.Config.Runner`
  (`internal/adapters/outbound/network/tests/constructor_test.go:113`).
- **`kata.Agent` has talked to a real kata-agent — for create, for commands and
  for the filesystem routes.** The adapter
  is wired under `-backend=real`
  (`internal/composition/wiring/real.go:68-121`), and `WaitReady` and `Provision` reached a booted guest
  (create does not return without both, `internal/domain/sandbox/usecase/provision.go:150-161`).
  `Exec` is the part with re-runnable evidence: `make conformance-guest` issues
  `uname -sr`, `uname -a`, `echo <per-run token>` and `cat <boot_id>` through
  `runCommand`, and each returned what only a process exec'd with that argv could
  return (quoted above), plus a write and a separate read-back: the token written
  to `/aiboxd-writable-probe` came back byte-identical
  (`aiboxd-persist-1797538230551-2whp5ek2`, the 2026-12-17 run), which is
  visibility across two execs in one sandbox and not a claim about where the
  bytes live. The agent-loop's
  `uname -a` is a further `Exec`, and the only one a model chose. The doubles
  cannot mimic any of these: they ignore the command and answer `hello\n`/exit 0.
  Its own tests still
  use a stub `AgentService` behind a real `CONNECT`/`OK` handshake
  and real ttrpc (`internal/adapters/outbound/runtime/kata/tests/facade_test.go:26-32`), which exercises
  framing, protobuf encoding and status encoding — not a guest. `fs/write`,
  `fs/read` and `fs/mkdir` all reach the guest through this same `Exec` path and
  were exercised on a live guest by `make conformance-fs` (13/13, next bullet);
  `stdin` is implemented and wired for `-backend=real`, but has not been
  exercised against a live guest — its tests stop at a stub agent.
- **`fs/write` is guest-verified by `make conformance-fs` (13/13) — the bytes
  land at the requested path inside the container.**
  The handler is implemented and its payload is pinned end to end — a real HTTP
  request through the real `kata.Agent` over real ttrpc to a
  stub agent — by `internal/adapters/inbound/daemon/tests/fswrite_payload_test.go:31-39` and
  `:73`, and `serveHTTP` calls `SetFileSystem` only when `fileSystem` returns
  non-nil, which is `-backend=real` only (`internal/adapters/inbound/cli/daemonrun/serve.go:98-108`,
  `internal/composition/wiring/wiring.go:158-163`): the fake has no guest, so the route answers a typed
  `501` rather than report a write that went nowhere
  (`internal/adapters/inbound/daemon/tests/fs_write_unwired_test.go:27-55`). The route was **100% dead** before the
  first fix: it composed `/run/kata-containers/rootfs/…`, while the agent strips
  only `KATA_GUEST_SHARE_DIR` (`/run/kata-containers/shared/containers/`, kata
  `rpc.rs:136`, strip at `:2334-2345`) and failed every write with "prefix not
  found". The path was then `kataSharedDir + path` (`kataSharedDir` is defined
  in `internal/adapters/outbound/runtime/kata/payload/payload_guest_paths.go:1-74`, whose comment documents why CopyFile is rooted at the
  GUEST's shared dir and cannot reach the container), which reached the guest's
  shared dir but not the
  container: the container mounts only `/proc`, `/sys`, `/dev`, `/dev/pts`,
  `/dev/shm` and `/dev/mqueue` (`internal/adapters/outbound/runtime/kata/payload/payload_spec.go:94`), and
  `CreateContainerRequest.SharedMounts` — the field that would carry the shared
  dir in — is never assigned (it appears only in the generated bindings,
  `internal/adapters/outbound/runtime/kata/protocols/grpc/agent.pb.go:51`). So that mechanism could only ever return
  success while putting the file where the sandbox could not read it.
  **That mechanism is now deleted: `fs/write` delivers by `Exec` inside the
  container.** `deliverFiles` runs every install through `command.ExecAgent.Exec`, the
  same mechanism `fs/mkdir` and `fs/read` use (`internal/adapters/inbound/daemon/handlers/fs.go:135-163`,
  `internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:213-231`); `ports.FileWriter`, its `WriteFiles`
  builder and the kata `CopyFile` adapter method are gone, and the route is wired
  through `SetFileSystem` (`internal/adapters/inbound/daemon/server_options.go:74-83`). One exec message cannot
  carry 64 MiB, so `guestfs.FileWriteCommands` chunks each entry: each chunk is bounded by
  the kernel's per-argument limit `MAX_ARG_STRLEN` (131,072 bytes), the chunks are
  staged under `/tmp`, and the target is installed with one `mv -f`
  (`internal/domain/guestfs/write_argv.go:226-280`).
  **Guest-verified.** `make conformance-fs` (2026-12-18, sandbox
  `fs-proof-1797633642742-m7ee`) drove the real SDK's `fs.writeFile`,
  `fs.readFile` and `fs.mkdir` against `-backend=real` and passed 13/13: the
  1040-byte write matched the guest's `md5sum` and `wc -c`; the 200,000-byte
  write was larger than one chunk (`guestfs.PayloadMax` = 85,992 bytes,
  `internal/domain/guestfs/write_argv.go:135`), exercised the 3-chunk staging under `/tmp` + `mv -f`
  rename, and matched the guest's `md5sum` (`6b97b51c82a3b6527cf89ebb6f420651`)
  and `wc -c` (`200000`); `fs.readFile` returned the text and the Buffer
  byte-identically; `fs.mkdir` created a missing nested directory the guest saw.
  In that image (`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) the
  rootfs is one ext4 filesystem on `/dev/vdb`, shared by `/tmp`,
  `/vercel/sandbox` and every normal container path (`/home`, `/root`, `/var`,
  `/etc`, `/usr`, `/opt`, `/run`, ...), so the `/tmp` staging → `mv -f` rename
  is same-mount for those paths (measured 2026-12-19); the only separate mounts
  are the pseudo/tmpfs ones (`/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm`,
  `/dev/mqueue`), and a target on one of those (e.g. `/dev/shm`) would be
  cross-device from `/tmp` and is not covered. That is scoped to the measured
  image and layout, not every possible mount or path. `make agent-demo`
  (2026-12-18, 4 steps) is consistent:
  the model's first `write_file` landed at `/vercel/sandbox/notes/README.md` and
  created the missing parent itself (`guestfs.FileWriteCommands` runs `mkdir -p`,
  `internal/domain/guestfs/write_argv.go:226,261-263`), and the guest's `ls -l`/`cat`/`wc -l -w -c`
  reported 441 bytes and `7 67 441`.
- **`stdin`, `fs/read` and `fs/mkdir` are implemented but belong to the guest
  backend — every `501` they answer is a fake-backend symptom.** All three are
  registered AND bound (`internal/adapters/inbound/daemon/router_routes.go:97,103,107,111,116,120`), and each has a
  handler: `stdin` over `ports.StdinWriter` (`internal/adapters/inbound/daemon/handlers/stdin.go:56-154`),
  `fs/read` and `fs/mkdir` over `command.ExecAgent.Exec`
  (`internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:77-105,113-155`). What separates the backends is wiring:
  `serveHTTP` calls `SetStdinWriter` and `SetFileSystem` only when
  `stdinWriter`/`fileSystem` return non-nil, which is `-backend=real` only
  (`internal/adapters/inbound/cli/daemonrun/serve.go:98-108`, `internal/composition/wiring/wiring.go:167-176,158-163`). Under
  `-backend=fake` each handler's unset branch answers a typed `501 not_implemented`
  — the same rule as `fs/write` — so a `501` here means "no guest on this
  backend", not "no handler". The CLI daemon clients `aiboxd stdin` and
  `aiboxd fs write|read|mkdir` surface that `501` and exit 1 under `fake`; they
  need `-backend=real`.

  `fs/read` and `fs/mkdir` are guest-verified by `make conformance-fs` (13/13,
  above): the guest saw the 1040-character text and 200,000-byte Buffer read
  back, and the nested directory created by `fs.mkdir` (`test -d` exit 0).
  **`stdin` has not run against a live guest, and should not be read as
  proven.** Its tests stop at a stub agent behind real ttrpc, which pins
  framing and payload fields, not guest behaviour. For `stdin` two guest-side
  facts remain unverified: (1) whether kata-agent accepts a `WriteStdin` for an
  exec started on an earlier, now-closed connection — the adapter dials fresh per
  call, and the assumption that the agent keys processes by
  `(container, exec id)` in its own state is documented as a hypothesis
  (`internal/adapters/outbound/runtime/kata/guest/stdin.go:16-29`); (2) that the guest is not idempotent on close, so the
  "already closed" behaviour lives in the route rather than in the adapter
  (`internal/adapters/outbound/runtime/kata/guest/stdin.go:89-98`). `fork` and
  `cmd/{id}/kill` are not routes at all, so they are `404`. Mounts, regions, and
  network policy have no implementation (`persistent:true` is
  `400 unsupported_parameter`, `internal/adapters/inbound/daemon/handlers/sandbox_create.go:22-32`; a create body
  carrying a field the schema does not model is `400` because unknown fields are
  rejected, `internal/adapters/inbound/daemon/httpx/httpx.go:138-160`). Stop/resume and
  explicit snapshots **are** implemented: a stopped-with-preserved sandbox's
  session routes answer `410 sandbox_stopped` and resume on `?resume=true`
  (`GET ?resume=true` never answers `410`: `200` with `resumed:true/false`,
  `409 sandbox_not_resumable`/`sandbox_not_ready`, `422` while stopping or
  snapshotting, `404` unknown); the four snapshot routes
  (`POST …/sessions/{id}/snapshot`, `GET /v2/sandboxes/snapshots`,
  `GET|DELETE /v2/sandboxes/snapshots/{id}`) and create-from-snapshot serve the
  contract in `conformance/FINDINGS.md` §8.1.1. Both are **filesystem-only and
  in-process**: a resume or a create-from-snapshot boots a fresh VM (no memory is
  restored, `boot_id` changes, the guest clock jumps to the new boot), and a
  daemon restart loses every sandbox and snapshot record (the on-disk trees are
  collected by the startup sweep — a single-daemon cache, not shared storage).
  Sync on stop and on capture is best-effort, so a crash between the last guest
  write and the bounded `sync` can lose that write. A legacy stopped entry
  (stopped without a preserved disk, or before resume existed) answers
  `409 sandbox_not_resumable`; `persistent:true` is `400
  unsupported_parameter`; there is no CLI snapshot subcommand (snapshots are
  SDK/HTTP only); and the internal `meta.json` beside a snapshot's disk carries
  `sizeBytes:0` (the API record carries the true size).
- **`-gid-policy` reaches the payload builders; no guest has consumed it.** The
  value is parsed before startup (`internal/adapters/inbound/cli/options/auth/auth.go:13-16`, called from
  `internal/adapters/inbound/cli/daemonrun/cli_daemon.go:91`) and travels on `sandbox.CreateCommand.GIDPolicy` →
  `ports.GuestSpec.GIDPolicy` (`internal/domain/sandbox/usecase/provision.go:71`) →
  `kata.CreateContainerFromImage` (`internal/adapters/outbound/runtime/kata/guest/agent_provision.go:20`,
  `internal/adapters/outbound/runtime/kata/payload/payload_container.go:113`), and separately into
  `artifacts.Config.UserGroupPolicy` so the artifact's default working directory
  is owned by the same user (`internal/composition/wiring/real.go:69-75`,
  `internal/adapters/outbound/artifacts/ingest/build.go:86`, `internal/adapters/outbound/artifacts/ingest/build.go:194-214`). It decides **only the gid for an image whose `User` names a
  bare uid**: an explicit `uid:gid` is taken verbatim, and an image with no `USER`
  is `0:0` under either policy (`internal/shared/image/tests/user_ids_test.go:54-99`). It is not
  a security control and mitigates nothing — in particular not `setuid`. The hop is pinned by
  `internal/domain/sandbox/tests/create_image_config_policy_test.go` and
  `internal/adapters/outbound/runtime/kata/tests/spec_user_gid_test.go`; under `-backend=fake` the
  spec reaches `fake.Agent.Provision`, which records it and does nothing with it
  (`internal/adapters/outbound/fake/agent.go:60-67`).
- **The image map's targets are placeholders.** The seven managed names
  (`universal`, `node:22`, `node:24`, `node:26`, `python:3.14`, `ubuntu`,
  `arch`) are Vercel's; the OCI references they point at are stand-ins
  (`alpine:3.20`, `ubuntu:24.04`, …) that contain none of the tooling Vercel's
  base images ship. `arch` maps to `REFUSE:arm64` because this host is x86_64,
  so it is a `400 unsupported_image_arch` rather than a wrong-architecture
  boot. The table says this about itself
  (`internal/adapters/inbound/daemon/views/imagemap.json`).
- **The session `region` and `cwd` are defaults, not observations.**
  `defaultRegion = "iad1"` and `defaultCwd = kernel.DefaultWorkingDir`
  (`/vercel/sandbox`) are constants in
  `internal/adapters/inbound/daemon/handlers/sandbox.go:30-31`, applied at `internal/adapters/inbound/daemon/handlers/sandbox_create.go:86,88,97,162,164,176`
  `internal/adapters/inbound/daemon/handlers/sandbox_get.go:89`, `internal/adapters/inbound/daemon/handlers/snapshot.go:81,106`. Neither is read from Vercel or from the guest,
  and they rest on different grounds. `region` is the SDK's own documented
  default — `const DEFAULT_SANDBOX_REGION = "iad1"`
  (`conformance/node_modules/@vercel/sandbox/dist/constants.js:5`), described on
  the create parameter as "The region to create the sandbox in. Defaults to
  `iad1`" (`conformance/node_modules/@vercel/sandbox/dist/sandbox.d.ts:97`) —
  chosen because a client that omits `region` expects `iad1` and this backend
  answers it. `cwd` is this backend's choice: `/vercel/sandbox` is the SDK's
  documented *write* default
  (`sandbox.d.ts:963`, "Defaults to writing to /vercel/sandbox unless an
  absolute path is specified") and the value on the `cwd` accessor
  (`:487`), which makes it a defensible value for a session field, but nothing
  observes it. The conformance capture cannot corroborate either: its responses
  were served from this project's own stub, not by Vercel
  (`conformance/FINDINGS.md:9`, answered on `127.0.0.1:3999` per `:28`), so it
  pins the SDK's request and parse shapes and never Vercel's response values.
  FINDINGS.md records that provenance but does not draw this line itself.
- **The 500 ms exit drain can truncate a burst.** kata-containers 4.4.0 drains a
  process's pipes for at most 500 ms after exit and then reports EOF
  (`src/agent/src/rpc.rs:817-895`, recorded at
  `internal/adapters/outbound/runtime/kata/guest/readstream/readstream.go:15-27`). A process that writes more than
  the drain window can therefore have its tail truncated. Unverified against a
  real guest.

## What is deliberately absent

- **No second VMM, no jailer package, no snapshot store service.** `internal/adapters/outbound/runtime/firecracker`
  execs the jailer binary the demo pinned; there is no `adapters/jailer` package,
  no alternative VMM and no Firecracker snapshot/fork (memory-image) implementation.
  `Runtime`, `Network` and `ArtifactStore` have exactly one real implementation
  each, and under the default backend all three are the fakes (see above). The
  **explicit-snapshot store** is a separate `ports.SnapshotStore` (reflink
  `Create`/`Restore`/`Delete`), implemented by the artifacts adapter under
  `snapshots/<id>/`. Its **records** live in the in-process `sandbox.Repo`, not on
  disk: the daemon restart loses them and the startup sweep collects the trees.
- **No persistence port.** `sandbox.Repo` is an in-process map, explicitly not a
  port, because storage is out of scope.
- **No scheduler and no per-tenant authorization.** Neither is needed to pin the
  domain rules, the compensation order or the wire contract. The transport IS
  authenticated: the daemon requires a shared bearer token and refuses to start
  without one — `-auth-token`, else `AIBOXD_AUTH_TOKEN`, with no default
  (`internal/adapters/inbound/cli/options/auth/auth.go:27-36,40-46,48-70`, `internal/adapters/inbound/cli/daemonrun/serve.go:56-60`),
  resolved before anything is constructed (`internal/adapters/inbound/cli/daemonrun/cli_daemon.go:103-111`) and
  checked again in `serveHTTP` before `net.Listen` (`internal/adapters/inbound/cli/daemonrun/serve.go:56-60` vs `internal/adapters/inbound/cli/daemonrun/serve.go:139`).
  There is no unauthenticated mode; an empty token fails closed rather than
  disabling the check (`internal/adapters/inbound/daemon/httpx/auth.go:63-75`). What is absent is
  *authorization*: every authenticated caller is equally trusted, and
  `teamId`/`projectId` are recorded and used as a list filter, never authorized
  on (`internal/adapters/inbound/daemon/views/views.go:32-37`).
- **No clock port.** The three use cases (create, exec, stop) read no time, so
  there is no `ports.Clock`: a required dependency nothing calls would
  misstate the architecture. Timestamps are platform work, to be added with the
  first feature that actually needs them.
