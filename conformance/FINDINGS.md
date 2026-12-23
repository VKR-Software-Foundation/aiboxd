# Observed wire contract — `@vercel/sandbox@5.4.0`

Derived **only** from running the real SDK against the local recorder in this
directory. Every claim is backed by a fixture in this directory or by a quoted
error.

| artefact | what it is |
|---|---|
| `recorder.mjs` | plain Node `http` server; logs every request+response to JSONL, replies from `stubs/responses.json` |
| `driver.mjs` | exercises 11 SDK steps against the recorder; each step isolated |
| `stubs/responses.json` | shaped responses; every leaf traceable to a zod error |
| `capture.jsonl` | full successful run — 13 request / 13 response pairs |
| `negatives.mjs` / `negatives.jsonl` | deliberate violations; proves which orderings/content-types are required |
| `zod-demands.mjs` / `zod-demands.jsonl` | staged minimal bodies; proves which response fields are genuinely required |
| `steps.jsonl` / `run.log` | per-step outcome of the driver run (`run.log` is a generated local log, gitignored via `*.log`) |

Reproduce: `node driver.mjs` then `node negatives.mjs` then `node zod-demands.mjs`.
Pinned to `@vercel/sandbox@5.4.0` (`package.json`, `package-lock.json`).

---

## 1. Does the `baseUrl` seam work? — YES (verified)

The first request the SDK ever made in the run:

```
method=POST  path=/v3/sandboxes  query=?teamId=team_dummy
headers.host=127.0.0.1:3999
headers.authorization=Bearer dummy-token-not-a-jwt
headers.user-agent=vercel/sandbox/5.4.0 agent/opencode (Node.js/v26.5.0; linux/x64)
body={"projectId":"prj_dummy","ports":[3000],"timeout":60000,
      "image":"vercel/sandbox/universal:latest","env":{"FOO":"bar"}}
```

`Sandbox.create({ baseUrl, token, teamId, projectId, ... })` sent traffic to
`127.0.0.1:3999`. **The seam is real.**

Two corrections to the initial reading:

1. **`teamId` and `projectId` are mandatory even with a custom `baseUrl`.**
   `{ baseUrl, token }` alone fails before any request:
   `Error: Missing credentials parameters to access the Vercel API: teamId, projectId`.
   Source of the demand: `get-credentials.js`.
2. **The env-var seam also works**, independently of the param:
   `negatives.jsonl` case `env-var-baseurl-seam` → `ACCEPTED` with
   `VERCEL_SANDBOX_API_URL` set and no `baseUrl` passed.
   Conversely, **without either**, the SDK really hits Vercel:
   `negatives.jsonl` case `no-baseurl-uses-env-default` →
   `REJECTED: Status code 403 is not ok: Not authorized`.

A dummy non-JWT token is inert — `api-client.js` returns from
`ensureValidToken()` before consulting `@vercel/oidc` when `isJwtToken` is false.
No token file is read.

---

## 2. Observed request table

From `capture.jsonl` (one request/response pair per step).

| # | method | path | notable body / headers |
|---|--------|------|------------------------|
| 1 | POST | `/v3/sandboxes` | `projectId,ports,timeout,image,env`; q=`teamId` |
| 2 | POST | `/v2/sandboxes/sessions/{sid}/cmd` | `{command,args,env:{},sudo:false,wait:true,logs:true}` (waiting form) |
| 3 | POST | `/v2/sandboxes/sessions/{sid}/cmd` | `{command,args,env:{},sudo:false}` (detached form — **no** `wait`/`logs`) |
| 4 | POST | `/v2/sandboxes/sessions/{sid}/fs/write` | `content-type: application/gzip`, gzip(tar) body, 114–115 B |
| 5 | POST | `/v2/sandboxes/sessions/{sid}/fs/read` | `{path}` |
| 6 | POST | `/v2/sandboxes/sessions/{sid}/fs/mkdir` | `{path}` |
| 7 | POST | `/v2/sandboxes/sessions/{sid}/cmd` | `{command:"cat",args:[],env:{},sudo:false,attachStdin:true}` |
| 8 | POST | `/v2/sandboxes/sessions/{sid}/cmd/{cmdid}/stdin` | `{}` — offset probe |
| 9 | POST | `…/cmd/{cmdid}/stdin` | `{"data":"cGluZy1mcm9tLWNvbmZvcm1hbmNlCg==","offset":0}` |
| 10 | POST | `…/cmd/{cmdid}/stdin` | `{"offset":0,"close":true}` |
| 11 | POST | `/v2/sandboxes/sessions/{sid}/stop` | **empty body, 0 bytes** |
| 12 | GET | `/v2/sandboxes/{name}` | q=`teamId&projectId` |
| 13 | GET | `/v2/sandboxes` | q=`teamId&project` ← note: **`project`**, not `projectId` |

The reported `/v3` vs `/v2` split is **confirmed, with a sharper boundary**:
only *create* is `/v3`; every session/fs/stop/list call is `/v2`.

All requests carry `authorization: Bearer <token>`. All carry
`content-type` — including bodyless `GET`s and the empty-body `stop`.

---

## 3. Response fields demanded by `zod`

Staged proof in `zod-demands.jsonl`. Each row is the error that *forced* the
field; `OK` means the body was accepted as sufficient.

### `Sandbox.create` / `Sandbox.get` → `{sandbox, session, routes}`

Stage `create/empty-body` (served `{}`):

- `path=[sandbox] Invalid input: expected object, received undefined`
- `path=[session] Invalid input: expected object, received undefined`
- `path=[routes] Invalid input: expected array, received undefined`

Stage `create/top-level-only` (served `{sandbox:{},session:{},routes:[]}`) — **`sandbox`**:

| path | message |
|---|---|
| `sandbox.name` | expected string, received undefined |
| `sandbox.persistent` | expected boolean, received undefined |
| `sandbox.createdAt` | expected number, received undefined |
| `sandbox.updatedAt` | expected number, received undefined |
| `sandbox.currentSessionId` | expected string, received undefined |
| `sandbox.status` | Invalid option: expected one of `"pending"\|"running"\|"stopping"\|"stopped"\|"failed"\|"aborted"\|"snapshotting"` |

**`session`** (same stage, `create/sandbox-filled` isolates it):

| path | message |
|---|---|
| `session.id` | expected string |
| `session.memory` | expected number |
| `session.vcpus` | expected number |
| `session.region` | expected string |
| `session.timeout` | expected number |
| `session.status` | same 7-value enum |
| `session.requestedAt` | expected number |
| `session.createdAt` | expected number |
| `session.cwd` | expected string |
| `session.updatedAt` | expected number |

`create/full` → **OK**. So the set above is both *necessary* and *sufficient*.
`startedAt`, `sourceSnapshotId` etc. are **optional** (never demanded).

### `routes` and `Sandbox.domain(port)` — `{url, subdomain, port}`, NOT `{port, domain}`

The wire shape is pinned by `validators.js:113-117`:

```js
SandboxRoute = z.object({ url: z.string(), subdomain: z.string(), port: z.number() })
```

`Sandbox.routes` is `currentSession().routes` (`sandbox.js:80-81`).
`Sandbox.domain(p)` delegates to the session (`sandbox.js:764-765`), and
`session.domain(p)` (`session.js:465-469`) finds the route whose `port == p` and
returns `` `https://${route.subdomain}.vercel.run` ``; it **ignores `route.url`**
and hardcodes `.vercel.run`. With no matching route it throws
`No route for port <p>`.

So a create with `ports:[3000]` must answer one route per port. The stub now
answers `routes:[{"url":"http://127.0.0.1:3999","subdomain":"golden-sandbox-3000","port":3000}]`,
and `driver.mjs` / `live.mjs` assert both `routes` and `domain(3000)` resolves
while an undeclared port still throws. aiboxd derives `url` from the request's
own scheme+host and `subdomain` as `<sandboxID>-<port>`; `domain(3000)` therefore
returns `https://<sandboxID>-3000.vercel.run`, which is **not dialable** through
the daemon — host-side forwarding is out of scope, and `url` is the honest
address.

### Create-time `env` reaches the guest

`env` is sent in the create body (`capture.jsonl:1`, `{"FOO":"bar"}`). aiboxd
carries it on the aggregate/record, into the guest provisioning spec
(`GuestSpec.Env` → `payload.SpecRequest.Env`), and merges it into every exec's
environment with a per-request env value winning. `guest.mjs` asserts a per-run
create-time value is visible to the guest via `/bin/sh -c 'printf %s
"$AIBOXD_ENV_PROBE"'`; the fake backend's scripted streamer ignores env, so
`live.mjs` can only assert that create accepts it.

### `Sandbox.list` → `{sandboxes, pagination}`

- `list/empty-body`: `path=[sandboxes] expected array` and `path=[pagination] expected object`
- `list/top-level-only`: `path=[pagination,count] expected number` and
  `path=[pagination,next] expected string`  ← **observed quirk:** `next` is
  declared `string | null`, yet zod still complains "expected string" when the
  key is *absent*. Send `next: null` explicitly (accepted at `list/pagination-filled`).

### Command stream (waiting form)

- Metadata line: `path=[command,name] expected string` — the command's field is
  **`name`**, not `command`. (First surfaced by running with `"command":"echo"`.)
- Final line: `path=[command,exitCode] expected number, received null` /
  `received string` — `exitCode` must be a JSON number with no quotes.
- Bytes validity is checked: `application/x-ndjson` with a `command` line fed to
  the offset-probe endpoint yields
  `invalid_union … discriminator "stream" … Expected 'stdout' | 'stderr' | 'error'`,
  proving `CommandStdinResponse` and `LogLine` are distinct validators.

### Write/stop/stdin

- `fs/write` and `fs/mkdir` responses must be a JSON **object**:
  `path=[] Invalid input: expected object, received null` when served `null`.
- `stop` requires `{session:{…}}`:
  `path=[session] Invalid input: expected object, received undefined`.
- `stdin` requires `{command:{…}, bytesWritten}`:
  `path=[command] Invalid input: expected object, received undefined`.
  Omitting `bytesWritten` makes the SDK throw
  `The API did not report the bytes written to stdin.`

---

## 4. NDJSON ordering the SDK accepts

**Accepted** (`negatives.jsonl` `ndjson-control-correct-order` → `ACCEPTED`,
result `exitCode:0`, `_resolvedOutput.stdout="hello\n"`):

```
line 1  {"command":{"id","name","args","cwd","sessionId","exitCode":null,"startedAt"}}
line 2+ {"stream":"stdout"|"stderr","data":"…"}          ← zero or more
final   {"command":{…,"exitCode":<number>}}
```

Content type must be **exactly** `application/x-ndjson`.
`waiting-wrong-content-type-json` →
`Expected a stream of command data`.

**What a wrong order does:**

| violation | observed result (`negatives.jsonl`) |
|---|---|
| finished line **first** | `REJECTED` — `path=[command,exitCode] expected number, received null` (it reads line 1 as metadata and rejects the null exit code) |
| **log line first** | `REJECTED` — `path=[command] expected object, received undefined` |
| metadata missing entirely (logs then finished) | `REJECTED` — same `path=[command]` error |
| final line missing | does **not** fail at once → falls back to recovery (§5) |
| final `exitCode` as string `"0"` | `REJECTED` — `expected number, received string` |

Ordering is therefore **structurally enforced**, not merely conventional.

**Detached form is a different media type.** `detached-answered-with-ndjson` →
`REJECTED: Can't parse JSON: SyntaxError: Unexpected non-whitespace character after JSON`.
Detached returns plain JSON `{"command":{…}}` (the detached capture in
`capture.jsonl`).

---

## 5. Streaming / transport facts proven from the bytes

**Write body is a real tar.gz** (the write capture in `capture.jsonl`): gzip
magic `1f8b`, gunzips to a 2048-byte POSIX tar, header `name="tmp/hello.txt"`,
`mode="000644"`, `size=12`, typeflag `0`, payload `"hello world\n"`.

> **Fixture-stability warning.** The tar `mtime` field (bytes 136–147, octal
> epoch seconds) is the **live clock**, and it changes the header checksum
> (byte ~153). Two consecutive driver runs produced byte-identical
> `capture.jsonl` on every line **except** the write body: `body_bytes` 114 vs
> 115, and only those mtime/checksum bytes differ in the decompressed tar
> (verified by offset diff). A golden comparison must normalize tar
> `mtime`+`checksum`, or compare the decompressed tar with those fields zeroed.

**Stdin protocol** (the three stdin captures) — three requests, in order:

1. `{}` — an offset **probe**; server must reply `bytesWritten`.
2. `{data:"<base64>", offset:0}` — base64 of `ping-from-conformance\n` (23 B).
3. `{offset:0, close:true}` — EOF.

The reported "base64 + offset" is **confirmed**, with the nuance that the very
first stdin POST is empty and exists only to learn the current offset
(`command.js`). `offset` stayed `0` because the stub answered `bytesWritten: 0`;
answering `5` silently swallowed the data write.

**Stream recovery is a real fallback path** (not described in the report):
when the `POST …/cmd` NDJSON ends before the final line, the SDK does *not*
fail — it polls

- `GET /v2/sandboxes/sessions/{sid}/cmd/{cmdid}/logs` (NDJSON of pure
  `{stream,data}` lines, retried up to 3 attempts), and
- `GET /v2/sandboxes/sessions/{sid}/cmd/{cmdid}` for the finish marker.

With both served, the call **succeeds** (`stream-ends-early-logs-recovery-endpoint`
→ `ACCEPTED`, `stderr:"oops\n"` recovered). With neither, the SDK surfaces the
raw 501. The common reading that the SDK is lenient about truncation is
therefore half-right: it recovers, but only via these two extra endpoints —
**a self-hosted backend must implement them or the SDK hangs/retries**.

**Stop is bodyless**: the stop capture carries `content-length: 0` and an empty
body — the backend must accept a POST with no body.

---

## 6. Steps attempted

All 10 driver steps succeeded (`steps.jsonl`); **none were `unreached`**.

1. `Sandbox.create` — OK
2. `runCommand` (waiting) — OK
3. `runCommand` (detached:true) — OK
4. `writeFiles` — OK (tar.gz path)
5. `readFile` — OK (`application/octet-stream` → stream)
6. `mkDir` — OK
7. `writeStdin`/`closeStdin` — OK (added; proves the stdin contract)
8. `stop` — OK
9. `Sandbox.get` — OK
10. `Sandbox.list` — OK (`paginator.pages()`; there is **no** `paginator.next()`)

Encountered-and-fixed while building this (each cost a debugging cycle, and
each is recorded so nobody pays for it twice): `teamId`+`projectId` required;
`readFile` requires `application/octet-stream`; `paginator` exposes `pages()`;
`runCommand(string, args)` returns `CommandFinished` (the detached form is the
params overload).

---

## 7. Claims that did not survive verification

| prior claim | observed |
|---|---|
| `baseUrl` in `WithFetchOptions` | **confirmed working** |
| `VERCEL_SANDBOX_API_URL` | **confirmed working** |
| endpoints mix `/v3` (create) + `/v2` | **confirmed**; `/v3` is create only |
| NDJSON for command output | **confirmed**; ordering structurally enforced |
| tar.gz for file writes | **confirmed** (real gzip+tar, mutable mtime) |
| base64+offset for stdin | **confirmed**; preceded by an empty offset probe |
| (not previously described) | `teamId`+`projectId` mandatory; stream-recovery endpoints; detached = JSON not NDJSON; list uses `project` query key; stop is bodyless |

---

## 8. Stop / resume — the wire contract after snapshots

Before stop/resume and snapshots were implemented, `stop` was terminal and a
session route on a stopped sandbox answered `409 sandbox_stopped`, which is
**not** a resume signal. That is no longer true. `stop` now preserves the sandbox's
writable rootfs and a stopped-with-preserved sandbox is resumable in-process, so
the session routes answer **410 `sandbox_stopped`** — the SDK's
`isSandboxStoppedError` (`sandbox.js`) — and `withResume` (`sandbox.js`)
resumes and retries once. `live.mjs` step 7 is rewritten to prove exactly this
against the real SDK and the scripted fake backend; run `aiboxd dev conformance`.

### 8.1 The status/code matrix (as implemented)

| situation | route | status + code |
|---|---|---|
| session route (cmd, stdin, logs, fs write/read/mkdir) on a **stopped-with-preserved** sandbox | any session route | **410 `sandbox_stopped`** — the resume signal |
| session route carrying a **stale epoch** (a session id from a boot that ended) | any session route | **410 `sandbox_stopped`** (the sandbox now serves a newer `sess_<id>_<n>`) |
| session route on a stopped-**without-preserved** or `failed` sandbox | any session route | **409 `sandbox_not_resumable`** |
| session route while a stop is in flight | any session route | **422 `sandbox_stopping`** |
| session route while a snapshot capture is in flight | any session route | **422 `sandbox_snapshotting`** |
| session route before the sandbox is ready | any session route | **409 `sandbox_not_ready`** |
| `POST …/sessions/{id}/stop` | stop | **200** idempotent (already stopped ⇒ 200, same body); stale epoch ⇒ **410 `sandbox_stopped`**; stopping/snapshotting ⇒ **422** |
| create naming a sandbox that already exists | `POST /v3/sandboxes` | **409 `sandbox_exists`** |
| `GET /v2/sandboxes/{name}?resume=true` | get | **never 410.** Ready ⇒ 200 `resumed:false` (no-op); stopped-with-preserved ⇒ 200 `resumed:true` + new `sess_<id>_<n>`; stopped-without-preserved/failed ⇒ **409 `sandbox_not_resumable`**; stopping/snapshotting ⇒ **422**; not-ready ⇒ **409 `sandbox_not_ready`** |
| `GET /v2/sandboxes/{name}` (plain) | get | **200**, reports the sandbox's status — a stopped sandbox stays readable as `stopped`, carrying its pre-stop session id |

`GET ?resume=true` never answers 410 because the request **is** the resume: a 410
there would make `withResume` retry its own answer forever
(`handlers/session.go` `resumeError`).

**Snapshot-scoped 410 `snapshot_not_found`** is now served, on the routes and only
the routes listed below. The SDK distinguishes it from the resume signal by the
code (`sandbox.js`), which is why the scoping rule matters: a `410` on a
`withResume`-wrapped sandbox route must stay `sandbox_stopped`.

### 8.1.1 The snapshot status/code matrix (as implemented)

The explicit-snapshot surface is four routes (`api-client.js`) plus the
create-from-snapshot form. The 410 on a snapshot-scoped route is
`snapshot_not_found`, and it is **scoped to those routes and to the
create-from-snapshot form** — never to a `withResume`-wrapped sandbox route,
where 410 means `sandbox_stopped` (the resume signal).

| situation | route | status + code |
|---|---|---|
| capture a **running** session | `POST …/sessions/{id}/snapshot` | **200** `{snapshot, session}` — `session` is the one the capture ended: `status:"stopped"`, `stopReason:"snapshot"`, `stoppedAt`, `snapshottedAt`; snapshot `status:"created"` |
| capture on a **stopped-with-preserved** sandbox | `POST …/snapshot` | **410 `sandbox_stopped`** — this route **is** `withResume`-wrapped (`sandbox.js`), so it resumes and retries once; the 410 is the signal, not `snapshot_not_found` |
| capture while `stopping` / `snapshotting` | `POST …/snapshot` | **422 `sandbox_stopping`** / **422 `sandbox_snapshotting`** (retried by `withResume`) |
| capture on a `failed` sandbox | `POST …/snapshot` | **409 `sandbox_not_resumable`** |
| capture on a pending/booting sandbox | `POST …/snapshot` | **409 `sandbox_not_ready`** |
| capture with `expiration < 0` | `POST …/snapshot` | **400** (refused before any side effect) |
| list snapshots | `GET /v2/sandboxes/snapshots` | **200** `{snapshots, pagination:{count,next:null}}` — created snapshots only; deleted ones are gone |
| read a live snapshot | `GET /v2/sandboxes/snapshots/{id}` | **200** `{snapshot}` |
| read a deleted/unknown snapshot | `GET …/snapshots/{id}` | **410 `snapshot_not_found`** |
| delete a live snapshot | `DELETE …/snapshots/{id}` | **200** `{snapshot}` with `status:"deleted"` — clears `currentSnapshotId` on sandboxes that named it |
| delete a deleted/unknown snapshot | `DELETE …/snapshots/{id}` | **410 `snapshot_not_found`** |
| create from a live snapshot | `POST /v3/sandboxes` `source:{type:"snapshot",snapshotId}` | **200** (no `image`; the snapshot's own image is used; `currentSnapshotId` set, `sourceSnapshotId` on the session) |
| create from a deleted/unknown snapshot | `POST /v3/sandboxes` `source:{…}` | **410 `snapshot_not_found`** — the ONE sandbox-level route that emits it (it is what `getOrCreate` deletes-and-recreates on, `sandbox.js`) |
| create naming both `image` and `source` | `POST /v3/sandboxes` | **400** |
| create naming a snapshot whose sandbox name collides | `POST /v3/sandboxes` | **409 `sandbox_exists`** |

**A GET of a sandbox whose current snapshot was deleted still answers 200.**
Measured on this tree against the `fake` backend: after `DELETE
/v2/sandboxes/snapshots/{id}`, `GET /v2/sandboxes/{name}` returns `200` with the
sandbox `stopped`, `currentSnapshotId` **absent** (the delete cleared it), and
`GET …?resume=true` returns `200 resumed` on a new epoch — the sandbox resumes
from its **own** preserved disk, because the delete removed the snapshot's copy
and not the sandbox's. So `snapshot_not_found` does **not** reach the
`GET /v2/sandboxes/{name}` route at all; `Sandbox.get` after the delete returns
the running sandbox, it does not throw. The `410 snapshot_not_found` surface is
exactly the three snapshot routes, the create form, and nothing else. `live.mjs`
step 8 asserts the cleared reference through the sandbox that was **created
from** the snapshot (a plain `GET`, `currentSnapshotId` undefined), and asserts
the captured sandbox's resume through its own handle.

### 8.2 The resume round-trip `live.mjs` proves

`live.mjs` step 7 (`stopped: get stays stopped, runCommand resumes once,
get ?resume=true runs`) asserts, through the SDK's own parser:

1. After `stop`, a plain `Sandbox.get` reports `stopped` and still names the
   pre-stop session id.
2. `runCommand` on the **same handle** succeeds — the SDK catches the 410,
   calls `GET ?resume=true`, installs the new session and retries once. The
   `onResume` spy fires **exactly once** (the hook fires only on a truthy
   `response.json.resumed`, `sandbox.js`), and the session id changed from
   `sess_<id>` to `sess_<id>_2` (epoch 2 — `aiboxd/internal/domain/sandbox/model/session.go`).
3. `Sandbox.get({ resume: true })` on a stopped sandbox returns a **running**
   session, `resumed:true`, at epoch 3 (`sess_<id>_3`), without a command.
4. A command on the handle's now-stale epoch-2 session gets a 410, resumes onto
   the already-running epoch-3 sandbox (`resumed:false`, so `onResume` stays
   silent), and retries — the stale-epoch 410 is a signal.

The scripted fake never reads argv, so step 7 asserts the resume evidence
(return-with-exit-code, `onResume` count, session-id change) rather than the
retried command's output; the output of well-known commands is proven in steps 4
and 5.

### 8.2.1 The snapshot round-trip `live.mjs` step 8 proves

`live.mjs` step 8 (`snapshot: capture, get, list, create-from, delete (410
snapshot_not_found, source stays resumable)`) asserts, through the SDK's parser:

1. `sandbox.snapshot()` on a **running** sandbox returns a `Snapshot` whose
   required fields parse (id, sourceSessionId = the captured session, `regions`
   = one non-empty region, status `created`, sizeBytes a number, createdAt/
   updatedAt real dates). The captured sandbox's GET reports `stopped`, its
   session `stopReason:"snapshot"` with `snapshottedAt`, and `currentSnapshotId`
   = the capture.
2. `Snapshot.get(id)` resolves; `Snapshot.list().toArray()` includes it.
3. `Sandbox.create({source:{type:"snapshot",snapshotId}})` (no image) succeeds
   and its `currentSnapshotId` is the source.
4. `snapshot.delete()` returns `status:"deleted"`; `Snapshot.get(id)` after the
   delete throws APIError 410 `snapshot_not_found`; the id is gone from the list;
   a create from it is 410 `snapshot_not_found`.
5. After the delete, the captured sandbox resumes from its **own** preserved disk
   (`runCommand` → `onResume` once), and the sandbox created from the snapshot
   still runs and reports its `currentSnapshotId` cleared.

**Two SDK quirks this step encodes (verified by running it):**

- `Snapshot` has **no** `region` accessor — only `regions` (`snapshot.d.ts`,
  `snapshot.js`). The required wire `region` is seen through `regions`.
- `Snapshot.list().toArray()` yields the **raw** snapshot records (plain objects
  with `id`), not `Snapshot` instances; the id is matched as `.id` there while
  `Snapshot.get`/`delete` use the instance accessor.
- `session.snapshot` replaces only `session` (`session.js`), not the sandbox
  half, so the handle's `currentSnapshotId` still reads the create-time value;
  the backend's answer is read with a `GET`.

### 8.3 The real-guest round-trip (`guest.mjs`, `make conformance-guest`)

The fake cannot prove a real VM. `guest.mjs` step 5 creates a sandbox, writes a
per-run token to `/aiboxd-writable-probe` on the container rootfs (the writable
layer on `/dev/vdb`), reads `boot_id` and `/etc/resolv.conf`, **stops** the
sandbox, then calls `runCommand` on the SAME handle — which auto-resumes — and
asserts the marker is byte-identical, `boot_id` changed, and `/etc/resolv.conf`
is still present. **Step 6** is the explicit-snapshot
counterpart: a fresh sandbox writes the same marker and records `boot_id`,
`sandbox.snapshot()` captures it, `Sandbox.create({source:{type:"snapshot",
snapshotId}})` boots a new sandbox from the restored disk, the marker reads back
byte-identical and `boot_id` differs, then the snapshot is deleted and both the
captured sandbox and the copy still run.

**Real-guest run — PASS (32/32 steps OK).** The earlier **20/28** run was against
the daemon still running the **pre-change binary**: steps 5 (stop/resume) and 6
(snapshot round-trip) failed with the old contract's answers (`409
sandbox_stopped` on session routes; `404 no route` on `POST
/v2/sandboxes/sessions/{id}/snapshot`) — the stale binary, **not** a defect in
the suite. After the daemon was rebuilt and restarted (new binary, startup log
`startup sweep: 1 transient artifact dir(s) removed`, serving
`127.0.0.1:8081`), the suite was rerun with
`cd conformance && AIBOXD_AUTH_TOKEN="$AIBOXD_AUTH_TOKEN" node guest.mjs` →
**32/32 steps OK**:

- **Step 5 — stop/resume (sandbox `guest-proof-c-…`):** `Sandbox.stop (writable
  preserved)`; `Sandbox.get after stop reports stopped`; `cat
  /aiboxd-writable-probe after the stop (this call resumes)` returned
  `aiboxd-resume-1797709565431-1l335by9` (auto-resume via `withResume`);
  `boot_id` `ac0ea4fd-fbc8-435d-b501-1edb03de461e` →
  `f9336dca-ff19-4f44-86de-7fc43ef9c170`; `/etc/resolv.conf` `nameserver
  <resolver>` before and after. Summary: `OK stop/resume: marker persists,
  boot_id changes, DNS survives`.
- **Step 6 — snapshot round-trip (sandbox `guest-proof-d-…`):**
  `sandbox.snapshot (status created)` → `id=snap-1 sourceSession=sess_guest-proof-d-…
  regions=["iad1"]`; `Sandbox.get after snapshot reports stopped` →
  `status=stopped stopReason="snapshot" currentSnapshotId="snap-1"`;
  `Sandbox.create (from snapshot snap-1)` → `guest-proof-e-…
  currentSnapshotId="snap-1"`; marker on the copy
  `aiboxd-snapshot-1797709571257-ec72rdjb` byte-identical; `boot_id` on the copy
  `61145895-7a80-45a4-88b5-203e3bb6923f` (differs from the source
  `9feb215d-92ee-4ed8-8943-5df30f0b39f1`); `snapshot.delete` → `id=snap-1
  status=deleted`; the copy still runs (`echo <token>` ok); the captured sandbox
  still resumes after the snapshot delete (`cat /aiboxd-writable-probe ... (this
  resumes)` ok). Summary: `OK snapshot round-trip: marker persists on the copy,
  boot_id changes, delete is scoped`.

Reproduce:

```sh
AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> \
  node conformance/guest.mjs          # or: make conformance-guest
```

### 8.4 The resume spike evidence — the final PASS

The proof harness `aiboxd/cmd/resume-spike` (`-backend=real`; built with
`make resume-spike` or `go build ./cmd/resume-spike` in `aiboxd/`) boots a sandbox,
writes a marker in the container, flushes the guest filesystem with a bounded
`/bin/sync`, kills the VMM (`Runtime.Stop`), boots a SECOND fresh VM on the same
preserved disk, re-runs the Provision RPC sequence, and reports.

**Observed on the real backend (verified):**

- A fresh VM booting the preserved writable rootfs **re-runs the Provision RPC
  sequence successfully** against the second guest — no `AlreadyExists`, the
  container is recreated over the existing rootfs.
- The marker written before the stop **survives only after a bounded guest
  `sync` before the VMM `SIGKILL`**: unflushed writes die in page cache (the
  first real run lost its marker exactly this way).
- `boot_id` **changes** across the stop/resume (a new VM, not a resumed one).

**Final run — PASS (`aiboxd/cmd/resume-spike -backend=real`).** Verbatim lines:

```
observed backend=real assets-dir=<assets-dir> test-id=resume-spike-1797693114
observed writable=<cache-dir>/sandboxes/resume-spike-1797693114/artifact.ext4
observed marker-before="fb1bf2220bae11a4" marker-after="fb1bf2220bae11a4"
observed boot-id-before="026d8f56-da5e-4f89-bc21-464a940cff5d\n" boot-id-after="552a3239-8be2-4f4b-aa7d-6d115f0aeb64\n"
observed sync=ok
observed exec="ok" container-rootfs="alpine-release"
observed resolv-conf-before="nameserver <resolver>" resolv-conf-after="nameserver <resolver>"
PASS marker-persisted boot-id-changed exec-ok
```

- The marker is **byte-identical** before/after (`fb1bf2220bae11a4`).
- `boot_id` **changed** (`026d8f56-…` → `552a3239-…`).
- `sync=ok`; `exec="ok"` with `container-rootfs="alpine-release"` — the
  container rootfs listing after the second boot is non-empty.
- `/etc/resolv.conf` is **identical** before/after
  (`nameserver <resolver>`).
- The harness printed `PASS marker-persisted boot-id-changed exec-ok`.

---

## 9. Golden fixtures and the resume/snapshot work — untouched

Stop/resume adds an optional `resumed` boolean to the `GET /v2/sandboxes/{name}`
response body. It is declared `omitempty`, so a plain get (and every existing
golden body) is **byte-identical** to before — the field appears only on a
`?resume=true` response whose resume did work.

Snapshots add the optional snapshot fields (all `omitempty`): on the **sandbox**
`currentSnapshotId` (`validators.js`); on the **session** `stopReason`,
`stoppedAt`, `sourceSnapshotId`, `snapshottedAt` (`validators.js`). A plain
running session still renders exactly its ten required keys, so every pre-snapshot
body — and every golden — is byte-identical. The `Snapshot` DTO's seven required
fields (`id, sourceSessionId, region, status, sizeBytes, createdAt, updatedAt`)
appear only on the snapshot routes, which no golden records.

Nothing hand-edited any golden:

- `aiboxd/internal/adapters/inbound/daemon/testdata/*.json` — unchanged.
- `conformance/capture.jsonl`, `conformance/negatives.jsonl`,
  `conformance/zod-demands.jsonl`, `conformance/stubs/responses.json` — unchanged.

Verified by `go test ./internal/adapters/inbound/daemon/tests -run
'Test(GoldenResponses|SessionCarriesEveryZodField|RenderingIsStable)'` (passes),
which pins the create/get/stop bodies, the session's zod field set, and stable
field ordering.

### 9.1 Lifetime and durability limits

Resume and explicit snapshots are **filesystem-only**: nothing of the previous
VM's memory is restored, and the guest clock jumps to the new boot. On
`-backend=real`, sandbox and snapshot records are persisted as two atomic
versioned JSON manifests under `<cache-dir>/state/` (`sandboxes.json`,
`snapshots.json`) and loaded before the startup artifact sweep, which receives
the restored live sets (preserved `snapshot.ext4` files and `snapshots/<id>/`
trees named by live records are kept). Non-settled sandboxes are reconciled to
`Failed` on restart with `machineRef` 0 and live network handles cleared
(address metadata kept); `Stopped`/`Failed` keep their state. A corrupt manifest
fails startup before the sweep. `-backend=fake` remains ephemeral, and command
logs/ledger stay ephemeral. Sync on stop — plain stop *and* an explicit capture —
is best-effort, so a crash between the last guest write and the bounded `sync`
can lose that write (the failure the resume spike observed on its first run).
The backing store is reflink-capable on XFS/btrfs; on a filesystem without
reflink the cloner removes the partial destination and retries with a full copy
— correct, but not cheap — and the startup preflight emits an advisory naming
the directory. Real probe I/O errors still fail startup.

**Internal `meta.json` sizeBytes is 0.** The manifest the store writes beside a
snapshot's disk (last, atomically, after the rootfs) carries `sizeBytes:0`: it is
an internal document read by this process only, and the size is not known until
the store has made the file. The **API record** a client sees
(`GET …/snapshots/{id}`, the capture response) carries the true `sizeBytes` the
store returned. A reader of `meta.json` on disk should not treat its
`sizeBytes` as the snapshot's size.

**Lifecycle and the implicit disk.** Resume of a *stop* uses that sandbox's own
preserved disk. An explicit *snapshot* additionally copies that disk under
`snapshots/<snapID>/rootfs.ext4` + `meta.json`. A `DELETE` removes the snapshot's
tree and clears `currentSnapshotId` on sandboxes that named it — it does **not**
touch a sandbox's own preserved disk, so the captured sandbox still resumes, and
a sandbox already **created from** the snapshot keeps its restored copy. That is
what `live.mjs` step 8 and `guest.mjs` step 6 assert.

### 9.2 Stopped entries that predate resume

A sandbox stopped **before resume existed**, or stopped **without** preserving its
disk (a stop from `Booting`, or a failed stop), is a **legacy stopped entry**:
its session routes answer `409 sandbox_not_resumable` and
`GET ?resume=true` answers `409 sandbox_not_resumable`. aiboxd never invents a
fresh disk for it — a legacy stopped sandbox is refused, never silently replaced
by an empty one.
