# conformance/

Contract recorder for `@vercel/sandbox@5.4.1`: runs the real TypeScript SDK
against a local stub server and captures exactly what it sends and requires
back. Produces golden fixtures for a self-hosted Go backend.

The recorder, driver and fixture proofs are Node-only: no Go, no VM, no
netns/TAP, no sudo. `aiboxd dev conformance` additionally needs Go because it
builds the `aiboxd` binary itself (still no VM, root or netns/TAP). The two
real-guest gates (`guest.mjs`, `fs-write.mjs`) are also Node-only but need a live
`aiboxd -backend=real` daemon and its token — they do not start or build a
server.

## Requirements

- Node `>=22.19.0` — the `engines.node` floor of `@vercel/sandbox@5.4.1`
  (verified on v26.5.0). The conformance Make targets check this and fail with
  a clear message below the minimum.
- npm (verified: 11.17.0) with public-registry access — needed **only** when
  `conformance/node_modules` is missing (first run) or `@vercel/sandbox` does
  not resolve. With `node_modules` installed, the conformance targets run
  offline and npm is never invoked.
- Go toolchain (verified: go1.27.5) for `aiboxd dev conformance` only; it builds
  `aiboxd` from source (`aiboxd/go.mod` declares `go 1.27.5`).
- Bash plus coreutils `mktemp` and `sleep` for the Make targets
  (`SHELL := /usr/bin/bash`); `curl` is not required.

## Install

`aiboxd dev conformance`, `make conformance-guest` and `make conformance-fs`
share a `conformance-deps` preflight. It checks Node `>=22.19.0`, checks that
`@vercel/sandbox` resolves from `conformance/`, and if not runs
`npm ci --no-audit --no-fund` there automatically (after checking that `npm`
exists). A missing `npm` or a failed `npm ci` exits with a clear message; if
the registry is unreachable, run the manual command below once network is
available. When dependencies are already installed the preflight is silent and
makes no network call. `conformance-guest` and `conformance-fs` run it only
after their `AIBOXD_URL`/`AIBOXD_AUTH_TOKEN` presence checks pass, so a missing
env fails immediately with no Node/npm work.

To install manually (or to prepare an offline tree):

```sh
cd conformance && npm ci --no-audit --no-fund
```

It uses the committed `package-lock.json`, which pins `5.4.1`.

`@vercel/sandbox` is pinned to exactly `5.4.1`. API drift is a named risk;
do not bump without re-recording `capture.jsonl`.

The recorder opens its log with flags `"a"`, so a re-record APPENDS to the
existing file instead of replacing it. Delete the artefacts first, or the
committed evidence silently grows a second run:

```sh
rm -f capture.jsonl negatives.jsonl steps.jsonl zod-demands.jsonl
```

## Run

```sh
node driver.mjs        # 11 SDK operations against the recorder -> capture.jsonl, steps.jsonl
node negatives.mjs     # deliberate violations                     -> negatives.jsonl
node zod-demands.mjs   # staged minimal bodies, proves required fields -> zod-demands.jsonl
```

All three exit 0 on the committed fixtures. `driver.mjs` uses port 3999
(override with `RECORDER_PORT`); `negatives.mjs` and `zod-demands.mjs` use
ephemeral in-process servers.

`aiboxd dev conformance` (from the repo root) is the one-command end-to-end gate.
It preflights Node, auto-installs `conformance/node_modules` via `npm ci` only if
dependencies are missing, builds the real `aiboxd` binary (needs Go), starts it
on a fresh ephemeral `127.0.0.1` port with the fake backend and a throwaway
auth token, waits for `GET /v2/sandboxes`, then runs the unit suite
(`node --test *.test.mjs`, i.e. `npm test`) and `live.mjs` against it. It needs
no VM, root, netns/TAP or pre-running daemon; once `node_modules` is installed
it runs offline. It proves the real SDK and the HTTP surface agree,
**including the stop/resume round-trip** — after `stop` a plain `Sandbox.get`
reports `stopped`, `runCommand` on the same handle resumes via the SDK's
`withResume` (410 `sandbox_stopped` → `GET ?resume=true` → retry once), the
`onResume` spy fires exactly once, the session id changes from `sess_<id>` to
`sess_<id>_2`, and `Sandbox.get({ resume: true })` returns a running session.

It also proves the **explicit-snapshot lifecycle** (`live.mjs` step 8):
`sandbox.snapshot()` on a running sandbox returns a snapshot whose required
fields the SDK's own zod schema accepted and stops the source session with
`stopReason:"snapshot"`; `Snapshot.get` resolves and `Snapshot.list` includes the
id; `Sandbox.create({source:{type:"snapshot",snapshotId}})` boots a sandbox with
that `currentSnapshotId`; `snapshot.delete()` answers `status:"deleted"`, after
which `Snapshot.get` and a create-from-it both throw `410 snapshot_not_found` and
the id is gone from the list. **The delete is scoped**: the captured sandbox
still resumes from its own preserved disk, and the sandbox already created from
the snapshot still runs with its `currentSnapshotId` cleared. The full
status/code matrix is in `FINDINGS.md` §8.1.1.

The two real-guest gates are run from the repo root and need a live
`aiboxd -backend=real` daemon (neither target starts or builds one) plus:

- `AIBOXD_URL` — base URL of the running daemon, e.g. `http://127.0.0.1:<port>`
- `AIBOXD_AUTH_TOKEN` — the token that daemon was started with; forwarded
  verbatim, never defaulted
- optional `AIBOXD_COMMAND_TIMEOUT_MS` — per-command wait budget (default
  `60000` in `guest.mjs` and `fs-write.mjs`)

After the `AIBOXD_URL` and `AIBOXD_AUTH_TOKEN` checks pass, both targets run
the shared `conformance-deps` preflight (Node version check; `npm ci` only if
deps are missing), so missing env fails before any network install:

```sh
make conformance-guest   # guest identity + stop/resume round-trip (see below)
make conformance-fs      # fs/write, fs/read, fs/mkdir: 13/13 with guest checks
```

`make conformance-guest` proves, on a REAL guest: the kernel, argv, a cross-exec
write, distinct `boot_id`s across two sandboxes, a **stop/resume round-trip**, and
a **snapshot round-trip**. The stop/resume round-trip writes a marker to
`/aiboxd-writable-probe` on the container rootfs, `stop`s the sandbox, and shows
the marker survives the auto-resume, `boot_id` changes, and `/etc/resolv.conf` is
still present. The snapshot round-trip writes the same marker on a fresh sandbox,
captures it with `sandbox.snapshot()`, boots a NEW sandbox from that snapshot with
`Sandbox.create({source:{type:"snapshot",snapshotId}})`, and shows the marker
reads back byte-identical with a DIFFERENT `boot_id` (a restored disk, a fresh VM);
then `snapshot.delete()` and both the captured sandbox (from its own preserved
disk) and the copy still run. Run it with:

```sh
AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> node conformance/guest.mjs
# or, from the repo root: make conformance-guest  (with both variables exported)
```

These gates do not start or build a server, and they require a booted microVM; a
fake backend cannot satisfy either (`fs/write`, `fs/read` and `fs/mkdir` answer
`501` there, and a fake cannot prove a VM reboot). The recorder/driver proofs
above do not need a VM.

## Files

| file | role |
|---|---|
| `recorder.mjs` | plain Node `http` server; JSONL-logs every request+response; routes on `stubs/responses.json` (`METHOD /path`, `*` wildcards, `byBody` for wait-vs-detached) |
| `driver.mjs` | attempts each SDK operation independently; one failure never aborts the rest |
| `negatives.mjs` | proves requirements by violating them (content type, NDJSON order, detached media type, baseUrl seam) |
| `zod-demands.mjs` | serves progressively richer bodies so each zod error names the field it forces |
| `guest.mjs` | real-guest identity gate (`make conformance-guest`): `Sandbox.create` plus `Sandbox.runCommand` assertions (kernel, argv, cross-exec write, distinct `boot_id`s, stop/resume marker + `boot_id` change + DNS, snapshot round-trip: marker on the restored disk, changed `boot_id`, scoped delete); requires `AIBOXD_URL` + `AIBOXD_AUTH_TOKEN` against `-backend=real` |
| `fs-write.mjs` | real-guest filesystem gate (`make conformance-fs`): real SDK `Sandbox.fs.writeFile` / `readFile` / `mkdir` checked by guest `runCommand` (`md5sum`, `wc -c`, `cat`, `test -d`), including a 200,000-byte 3-chunk write; requires `AIBOXD_URL` + `AIBOXD_AUTH_TOKEN` against `-backend=real` |
| `stubs/responses.json` | response shapes; every leaf traceable to a zod error |
| `capture.jsonl` | full successful run, 26 lines = 13 request/response pairs |
| `negatives.jsonl` | 13 cases: 5 accepted, 8 rejected with verbatim errors |
| `zod-demands.jsonl` | 8 staged probes |
| `steps.jsonl` | per-step outcome of the driver run |
| `run.log` | generated local driver log (gitignored via `*.log`) |
| `FINDINGS.md` | the observed contract and the fixtures that prove it |

## Known fixture instability

The `fs/write` body is a real `tar.gz` whose tar `mtime` field is the **live
clock**, so `capture.jsonl` is not byte-identical across runs for that line
(gzip bytes and `body_bytes` may differ by 1; only the tar mtime and header
checksum differ after gunzip). Golden comparisons must normalize tar
`mtime`/`checksum` or compare with those fields zeroed. See `FINDINGS.md` §5.

## Headline results

- The `baseUrl` seam **works**: the first captured request goes to the local listener (`127.0.0.1:3999`).
- `token` **+ `teamId` + `projectId`** are all mandatory with a custom baseUrl.
- Only *create* is `/v3`; every other call is `/v2`.
- Waiting `runCommand` requires `application/x-ndjson` with a structurally
  enforced line order; detached returns plain JSON.
- `fs/write` is a real gzip+tar; stdin is `{data:<base64>, offset}` preceded by
  an empty offset probe.
- Undocumented fallback found: the SDK recovers a truncated command stream via
  `GET …/cmd/{id}/logs` and `GET …/cmd/{id}`.
- Stop/resume: a stopped sandbox's session routes answer `410 sandbox_stopped`
  and the SDK resumes `GET ?resume=true` → new session id. See §8 for the full
  status/code matrix and the evidence.
- Snapshots: four routes (capture on a session, list, get, delete) plus
  create-from-snapshot, and a `410 snapshot_not_found` that is scoped to those
  routes and the create form — never to a resume-wrapped sandbox route. See §8.1.1.
