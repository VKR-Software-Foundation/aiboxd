# The HTTP API

`aiboxd` serves the wire contract `@vercel/sandbox` speaks. This is the route
table reproduced from the daemon, with the quirks that matter to a client. The
compatibility claim is bounded to that client: the wider Vercel REST API is a
larger surface, and `aiboxd` does not claim it.

Every declared port produces one entry in a sandbox's `routes` array, and
`sandbox.domain(3000)` returns the URL for one of them. That URL is an address
`aiboxd` computes from its own host and the declared port: where the port
*would* be reachable. **No traffic is proxied, forwarded or tunnelled to the
guest port.** Nothing listens behind that URL, so `curl` against it fails rather
than reaching a process inside the sandbox. Serving those ports is outside what
`aiboxd` does: a deliberate boundary, not a gap waiting to be filled.

## Routes

| method | path | purpose |
|---|---|---|
| `POST` | `/v3/sandboxes` | create a sandbox |
| `GET` | `/v2/sandboxes` | list; query key **`project`** |
| `GET` | `/v2/sandboxes/{name}` | get; query key **`projectId`**; `?resume=true` resumes a stopped sandbox (never `410`; `200` with `resumed:true/false`, `409`/`422` refusals, `404` unknown) |
| `PATCH` | `/v2/sandboxes/{name}` | update; no field changes a running sandbox: unsupported fields are refused by name, an empty body returns the current sandbox |
| `DELETE` | `/v2/sandboxes/{name}` | delete; optional `?deleteOrphanSnapshots=true` |
| `POST` | `/v2/sandboxes/{name}/fork` | fork; the source is the path segment, **`projectId` is a required query key** (`teamId` optional), and the body is the create body without source/architecture/credentials; a `projectId` in the body is an unknown field and is refused; served on both backends |
| `GET` | `/v2/sandboxes/sessions` | session history list |
| `POST` | `/v2/sandboxes/sessions/{sessionID}/cmd` | run a command; waiting form streams NDJSON, detached returns JSON |
| `POST` | `…/sessions/{sessionID}/cmd/{cmdID}/stdin` | stdin: offset probe / data write / close |
| `POST` | `…/sessions/{sessionID}/cmd/{cmdID}/kill` | explicit signal, body `{signal?}`, default `SIGTERM` |
| `GET` | `…/sessions/{sessionID}/cmd/{cmdID}` | command finish marker; `?wait=true` on a running command is `409` |
| `GET` | `…/sessions/{sessionID}/cmd/{cmdID}/logs` | NDJSON replay of `{stream,data}` after a truncated stream |
| `POST` | `…/sessions/{sessionID}/fs/write` | gzip'd tar + `x-cwd` header |
| `POST` | `…/sessions/{sessionID}/fs/read` | read a file; raw bytes as `application/octet-stream`, `404` if missing |
| `POST` | `…/sessions/{sessionID}/fs/mkdir` | `mkdir -p`; success body `{}` |
| `POST` | `…/sessions/{sessionID}/stop` | stop the session; `200`, idempotent, **bodyless**; a `Failed` sandbox is a cleanup retry: `200` once the idempotent teardown finishes, `409 sandbox_not_ready` while a step still fails, and the sandbox stays `Failed` |
| `POST` | `…/sessions/{sessionID}/snapshot` | capture the session's disk as a snapshot and stop it; `{snapshot, session}` with `stopReason:"snapshot"` |
| `POST` | `…/sessions/{sessionID}/extend-timeout` | **refused**: `400 unsupported_parameter`; there is no session timeout to extend |
| `POST` | `…/sessions/{sessionID}/network-policy` | **refused**: `400 unsupported_parameter`, since there is no per-session network policy |
| `POST` | `…/sessions/{sessionID}/interactive` | `{url, token}` naming a real, dialable WebSocket |
| `GET` | `…/sessions/{sessionID}/interactive/ws` | the WebSocket itself: a real upgrade, then a truthful not-implemented close (no PTY yet) |
| `GET` | `/v2/sandboxes/snapshots` | list created snapshots; `{snapshots, pagination}` |
| `GET` | `/v2/sandboxes/snapshots/{id}` | one snapshot; `410 snapshot_not_found` if deleted or unknown |
| `DELETE` | `/v2/sandboxes/snapshots/{id}` | delete it; `200` with `status:"deleted"`; second delete `410` |

## Create from a snapshot

The same `POST /v3/sandboxes`, with `source:{type:"snapshot",snapshotId}` and
**no** `image`. A source that is deleted or unknown is `410 snapshot_not_found`.

## Stop, resume and failure semantics

A session route on a **stopped-with-preserved** sandbox answers
`410 sandbox_stopped` (the SDK's resume signal), and `withResume` calls
`GET /v2/sandboxes/{name}?resume=true` and retries once. A stopped-without-
preserved or failed sandbox answers `409 sandbox_not_resumable`; stopping and
snapshotting answer `422`; a stopped sandbox is still readable as `stopped` by a
plain `GET`. `GET ?resume=true` never answers `410`, because the request *is* the
resume.

A `Failed` sandbox is terminal for resume (`409 sandbox_not_resumable`) but not
for cleanup: `POST …/stop` on it retries the idempotent teardown steps (stop a
surviving machine, detach the remaining attachment, preserve the disk) and never
discards the disk.

## fork and kill

`fork` and `cmd/{id}/kill` are registered and served. `kill` takes an optional
`{signal}` body and defaults to `SIGTERM`; an unknown command is
`404 command_not_found`, and a command whose guest process is not bound yet
refuses rather than signalling an empty exec id.

Both have run against a live guest on `-backend=real`. A fork of a running
sandbox answered `200` with the new sandbox reporting `running`, and a command
exec'd in the fork returned the guest's `uname -r` and `id -u` `0`. A kill
naming signal 15, and a kill with an empty body (the `SIGTERM` default), each
answered `200`; the killed command's log output stopped at its first line and the
marker a later command would have written was absent. What those runs do and do
not establish is in [docs/VERIFICATION.md](VERIFICATION.md#fork-and-cmdidkill).

The full snapshot status/code matrix (including which routes are resume-wrapped,
so that `410` means `sandbox_stopped` there rather than `snapshot_not_found`) is
in [conformance/FINDINGS.md](../conformance/FINDINGS.md) §8.1.1.

## Quirks of the surface, reproduced on purpose

- **The surface mixes `/v3` and `/v2`.** Only *create* is `/v3`; every other
  call is `/v2`. This mirrors the vendor's own API, confirmed against the
  recorded traffic, and is reproduced rather than tidied.
- **List uses the query key `project`; get uses `projectId`.** Also a vendor
  inconsistency, reproduced on purpose.
- **The waiting command form must stream NDJSON.** Content-type must be exactly
  `application/x-ndjson`, and the line order is structurally enforced by the
  SDK: a metadata line first (`{"command":{"id","name",…,"exitCode":null,…}}`),
  then zero or more `{"stream":"stdout"|"stderr","data":"…"}` lines, then a final
  line whose `exitCode` is a **JSON number** (not a string, not `null`). Put the
  finished line first, or a log line first, and the SDK rejects the stream.
- **Detached command form returns plain JSON**, not NDJSON.
- **`stop` is a bodyless `POST`.** The daemon must accept a zero-length body.
- If a command stream ends before the final line, the SDK does not fail; it
  recovers via `GET …/cmd/{id}/logs` and `GET …/cmd/{id}`. A self-hosted backend
  must implement both or the SDK retries and stalls.

## What answers 501, and why

Under `-backend=fake` five routes answer `501` because each needs a real guest:
`fs/write`, `fs/read`, `fs/mkdir`, `stdin` and `cmd/{cmdID}/kill`. Against
`-backend=real` all five are served, and `stdin` and `cmd/{cmdID}/kill` have
each been driven against a live guest through that backend. That is a statement
about which backend wires the route, not a claim that every case under
`-backend=real` is covered.

Every route is bound to a handler; the `501` comes from that handler finding its
guest dependency unwired, so it means "this route needs a guest and this backend
has none", never "there is no handler" and never a `404`. The snapshot routes
are **not** in this set: the snapshot store is wired under `fake`, so a snapshot
request is served.

## Scope: what a route deliberately does not do

Route by route, the places where the surface stops. Each entry names what is
served and what is not, so a reader does not mistake a `200` for a guarantee.

- **`GET /v2/sandboxes/{name}?resume=true` and
  `POST /v2/sandboxes/sessions/{sessionID}/snapshot`**. Resume and explicit
  snapshots are
  **filesystem-only**. A stopped sandbox resumes from its preserved writable
  rootfs, and an explicit snapshot captures that rootfs as an immutable copy
  other sandboxes can be created from. **Neither restores the previous VM's
  memory:** each resume and each create-from-snapshot boots a fresh VM (the
  guest `boot_id` changes) and the guest clock jumps to the new boot.
- **`POST …/sessions/{sessionID}/snapshot`**: the internal `meta.json` beside a
  snapshot's disk carries `sizeBytes:0` while the API record carries the true
  size. The snapshot store is a single-daemon local cache, not shared storage.
  On `-backend=real`, sandbox and snapshot records are two atomic versioned JSON
  manifests under `<cache-dir>/state/`, loaded before the startup artifact
  sweep, with non-settled sandboxes reconciled to `Failed` on restart; a corrupt
  manifest fails startup. `-backend=fake` stays ephemeral, command logs and the
  ledger stay ephemeral, and sync on stop and capture is best-effort; a crash
  between the last guest write and the bounded `sync` can lose that write.
  Because the store lives under `-cache-dir`, reflink support is whatever that
  filesystem has: Btrfs, or XFS with `reflink=1`, gives cheap clones, and the
  startup preflight warns and falls back to full copies otherwise. There is no
  CLI snapshot subcommand: the SDK and HTTP only. A legacy stopped entry (one
  without a preserved disk, or from before resume existed) answers
  `409 sandbox_not_resumable`.
- **Create body**: `persistent:true` is `400 unsupported_parameter`. Mounts,
  regions and network policy have no implementation; a create body carrying a
  field the schema does not model is `400` because unknown fields are rejected.
- **`POST …/sessions/{sessionID}/stdin`**: implemented and wired for
  `-backend=real`, and **served on a live guest**: a detached `read line; echo
  GOT:$line` received a 17-byte write from a separate client process on its own
  connection — the command belonged to an earlier invocation — and the command's
  logs carried the line back, which is how the per-call dial is shown to reach a
  command it did not start. Closing stdin delivered a real EOF to a detached
  `cat > FILE; echo …`, and a second write to that now-closed command was
  refused route-side as `command_stdin_unavailable`, a refusal about the closed
  command rather than about the connection. The per-call dial is thus confirmed
  only for commands started through this same daemon: the agent-side
  process-keying rule is still the documented hypothesis, not something the run
  measured.
- **`POST …/cmd/{cmdID}/kill`**: implemented and **served on a live guest**: an
  explicit `{"signal":15}` and an empty body (the `SIGTERM` default) each
  answered `200` with the command object, the target's log output never advanced
  past its first line, and a marker a later command would have written was
  absent. What remains unverified is a signal other than `SIGTERM`: no run has
  named one.
- **`POST /v2/sandboxes/{name}/fork`**: implemented and **served on a live
  guest** for a fork of a *running* source with no preserved disk: `200`, the
  new sandbox `running` with its own session, and a command in it executing on
  the guest. Expect the fork to boot from the base image in that case, not to
  inherit the source's filesystem: the copy comes from the source's preserved
  disk, and a running source has none. A fork of a stopped source (with and
  without a preserved disk) has no recorded run and is **not covered**. No
  conformance step covers the route.
- **`POST …/sessions/{sessionID}/fs/write`**: guest-verified by
  `make conformance-fs` (13/13), scoped to a measured image. Delivery runs the
  install as in-guest commands, chunked under the kernel argument limit,
  finished with `mv -f`. The `/tmp` staging → `mv -f` rename is same-mount only
  because that image (`vercel/sandbox/universal:latest`, guest Alpine 3.20.10)
  keeps its rootfs on one ext4 filesystem on `/dev/vdb`; a target on a separate
  mount such as `/dev/shm` would be cross-device and is **not covered**.
  Entries over the 64 MiB `guestfs.MaxEntry` cap are refused `400`, the 256 MiB
  total bound still applies while decompressing, and nothing on the route bounds
  an entry path.
- **Every non-`/fs/` route**: JSON request bodies are capped at 1 MiB.
  `http.MaxBytesReader` wraps every non-`/fs/` request body after authorization
  and route resolution; an over-cap body is `400 bad_request`
  (`request body exceeds 1048576 bytes`) and is refused while read, not buffered
  first. The three `/fs/` routes are exempt: `fs/read` and `fs/mkdir` cap their
  small JSON bodies at 64 KiB; `fs/write` caps its compressed gzip body at
  256 MiB (`guestfs.MaxBody`) and bounds decompressed content at 256 MiB total /
  64 MiB per entry (`guestfs.MaxTotal` / `guestfs.MaxEntry`).

Deeper caveats (the image map's placeholder targets, the region/cwd defaults,
the 500 ms exit drain, and the security gaps in ingest) are in
[docs/VERIFICATION.md](VERIFICATION.md) and
[aiboxd/README.md](../aiboxd/README.md).
