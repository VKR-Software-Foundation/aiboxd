# Verification and evidence

Detailed evidence behind the claims in the [root README](../README.md) and the
[aiboxd architecture deep dive](../aiboxd/README.md): full transcripts, dates,
measured values, failure histories and caveats. The READMEs stay short and link
here; nothing in this file is a new claim.

## Table of Contents

* [Wire conformance (fake backend)](#wire-conformance-fake-backend)
  * [The 8/8 gate](#the-88-gate)
  * [Resume and snapshot behaviour](#resume-and-snapshot-behaviour)
  * [Ordering rules the SDK enforces](#ordering-rules-the-sdk-enforces)
  * [Provenance](#provenance)
* [Real guest gates](#real-guest-gates)
  * [make conformance-guest (32/32)](#make-conformance-guest-3232)
  * [make conformance-fs (13/13)](#make-conformance-fs-1313)
  * [make agent-demo](#make-agent-demo)
  * [aiboxd/cmd/resume-spike](#aiboxdcmdresume-spike)
  * [Real backend create measurement](#real-backend-create-measurement)
* [Guest identity and backend evidence](#guest-identity-and-backend-evidence)
  * [What the conformance suite cannot prove](#what-the-conformance-suite-cannot-prove)
  * [kata.Agent and the filesystem routes](#kataagent-and-the-filesystem-routes)
  * [fs/write history and scope](#fswrite-history-and-scope)
  * [stdin: unverified against a live guest](#stdin-unverified-against-a-live-guest)
  * [gid-policy, image map, region and cwd](#gid-policy-image-map-region-and-cwd)
  * [The 500 ms exit drain](#the-500-ms-exit-drain)
* [Testing environment caveats](#testing-environment-caveats)
* [Startup and operations details](#startup-and-operations-details)

## Wire conformance (fake backend)

`make conformance` runs on the `fake` backend on purpose: it proves the wire
layer, not that a guest booted. It builds the daemon, starts it on a temporary
config, and drives the real, unmodified `@vercel/sandbox` against it. The SDK's
own zod validators are the oracle, so a pass means the vendor's client accepted
the responses — not that a transcribed schema matched.

### The 8/8 gate

Abridged output (timings elided; the tree also prints per-step detail lines):

```
$ make conformance
OK   Sandbox.create
OK   Sandbox.get
OK   Sandbox.list
     got exitCode=0 stdout="hello\n" want exitCode=0 stdout="hello\n"
OK   runCommand (stdout + exit 0)
     got exitCode=7 stdout="" want exitCode=7
OK   runCommand (exit 7, not thrown)
OK   stop
OK   stopped: get stays stopped, runCommand resumes once, get ?resume=true runs
OK   snapshot: capture, get, list, create-from, delete (410 snapshot_not_found, source stays resumable)

8/8 steps OK
```

The eight steps are create, get, list, runCommand (stdout and a non-zero exit),
stop, the stop/resume round-trip (`410 sandbox_stopped` → SDK `withResume` →
`GET ?resume=true` → retry once, new session epoch), and the explicit-snapshot
lifecycle (capture, get, list, create-from, delete with `410 snapshot_not_found`
and a scoped delete). It proves the HTTP surface and the use cases behind it
against the scripted `fake` adapters. It does **not** prove a guest booted: that
needs `-backend=real`, a jailer, a kernel and a Kata rootfs, and is a separate,
host-specific run.

### Resume and snapshot behaviour

The resume step is the one to read. After `stop`, a command on the same handle
is answered `410 sandbox_stopped`; the SDK's `withResume` resumes it
(`GET ?resume=true`) and retries **once**, the `onResume` spy fires exactly once,
and the session id has advanced an epoch (`sess_<id>_2`). A stale id answered
`410` is the same signal, not a terminal failure.

The snapshot step is read the same way: the capture, its read-back, the
create-from, and the delete are all parsed by the SDK's own zod schema, so a
pass means the vendor's client accepted them. The delete is **scoped** — the
deleted snapshot's id then throws `410 snapshot_not_found` on `Snapshot.get` and
on a create-from-it, while both the captured sandbox (from its own preserved
disk) and the sandbox already made from it keep running. Compatibility usually
breaks on negative paths; this gate asserts several.

### Ordering rules the SDK enforces

The waiting command form must stream NDJSON. Content-type must be exactly
`application/x-ndjson`, and the line order is structurally enforced by the SDK:
a metadata line first (`{"command":{"id","name",…,"exitCode":null,…}}`), then
zero or more `{"stream":"stdout"|"stderr","data":"…"}` lines, then a final line
whose `exitCode` is a **JSON number** (not a string, not `null`). Put the
finished line first, or a log line first, and the SDK rejects the stream.

| violation | what the SDK does |
|---|---|
| finished line first | `REJECTED` — `path=[command,exitCode] expected number, received null` |
| log line first | `REJECTED` — `path=[command] expected object, received undefined` |
| final `exitCode` as string `"0"` | `REJECTED` — `expected number, received string` |
| content-type `application/json` | `REJECTED` — `Expected a stream of command data` |

### Provenance

Every claim in the wire section is cited to a captured line in
[`conformance/FINDINGS.md`](../conformance/FINDINGS.md) — 13 request/response
pairs in `capture.jsonl`, plus deliberate violations in `negatives.jsonl` and
staged minimal bodies in `zod-demands.jsonl`. The wire contract was derived by
running the SDK, not by reading its docs: `FINDINGS.md` is the record, and it
disagrees with the vendor's published description in places.

Two facts from `conformance/FINDINGS.md` you must not skip:

- **`teamId` and `projectId` are mandatory even with a custom `baseUrl`.**
  `{ baseUrl, token }` alone fails before any request with
  `Error: Missing credentials parameters to access the Vercel API: teamId, projectId`
  (source: `get-credentials.js:110-120`). The repo uses literal dummies
  (`team_dummy`, `prj_dummy`); the daemon is the one checking the token, not
  these ids.
- **`VERCEL_SANDBOX_API_URL` also works** as an env-var seam, without passing
  `baseUrl` (verified: case `env-var-baseurl-seam` → `ACCEPTED`). Without either,
  the SDK really hits Vercel (case `no-baseurl-uses-env-default` →
  `REJECTED: Status code 403 is not ok: Not authorized`).

`capture.jsonl:1` in `conformance/` is the first request the real SDK made in a
recording run; `headers.host` is the local listener, proving the switch:

```
method=POST  path=/v3/sandboxes  query=?teamId=team_dummy
headers.host=127.0.0.1:3999
headers.authorization=Bearer dummy-token-not-a-jwt
body={"projectId":"prj_dummy","ports":[3000],"timeout":60000,
      "image":"vercel/sandbox/universal:latest","env":{"FOO":"bar"}}
```

The daemon never trims the credential: it compares the presented header
byte-for-byte against the configured token with a constant-time compare, so a
stray space after the token is a different string and is rejected
(`internal/adapters/inbound/daemon/httpx/auth.go:72-128`). The SDK's `token`
must therefore match exactly. The bundled CLI is laxer on its own side only: it
trims trailing whitespace off the token file it reads, so a file ending in a
newline still works.

## Real guest gates

The real-guest evidence is four separate gates against the real backend.

### make conformance-guest (32/32)

Every guest assertion is something only a booted microVM can answer, and every
one goes through `Sandbox.runCommand` (the exec path). The suite now has 32
steps, including the stop/resume and snapshot round-trips; an abridged excerpt
from the 32/32 run recorded in
[`conformance/FINDINGS.md`](../conformance/FINDINGS.md) §8.3:

```
$ make conformance-guest
OK   Sandbox.create guest-proof-a-…
OK   uname -sr: the guest runs the booted kernel
OK   uname -a: a guest kernel, not the host
OK   echo <per-run token>: the guest ran this argv
OK   sh -c 'echo <token> > /aiboxd-writable-probe': the guest wrote its token
OK   cat /aiboxd-writable-probe (second exec): the write persisted across execs
OK   cat /proc/sys/kernel/random/boot_id (sandbox A)
OK   Sandbox.create guest-proof-b-…
OK   cat /proc/sys/kernel/random/boot_id (sandbox B)
OK   boot_id is non-empty and differs between two sandboxes
...
OK   stop/resume: marker persists, boot_id changes, DNS survives
     boot_id "ac0ea4fd-…" -> "f9336dca-…"; marker "aiboxd-resume-…"; resolv "nameserver <resolver>"
OK   snapshot round-trip: marker persists on the copy, boot_id changes, delete is scoped
     boot_id "9feb215d-…" -> "61145895-…"; marker "aiboxd-snapshot-…"; copy still runs=true; captured-resumed=true
stopped guest-proof-a-…
stopped guest-proof-b-…
stopped guest-proof-c-…
stopped guest-proof-d-…
stopped guest-proof-e-…

32/32 steps OK
```

The two `boot_id`s differ, so the daemon boots a separate microVM per sandbox
rather than reusing one. The token written to `/aiboxd-writable-probe` in one
exec is read back byte-identical in a second, separate exec — visibility across
execs, not a claim about where on disk the bytes live. The stop/resume step stops
sandbox C and asserts, after the SDK's auto-resume, that the marker is
byte-identical, `boot_id` changed, and `/etc/resolv.conf` is still present. The
snapshot round-trip captures a fresh sandbox, creates a new sandbox from the
snapshot, asserts the marker is byte-identical on the copy with a different
`boot_id`, then deletes the snapshot and asserts both the copy still runs and the
captured sandbox still resumes from its own preserved disk.

A run against a privileged daemon on 2026-12-17 returned OK at every step —
10/10, for the suite at that time; the suite has since grown to 32 steps and
passed 32/32 against `-backend=real` (`conformance/FINDINGS.md` §8.3). Its
original five assertions, each through `Sandbox.runCommand`:

- `uname -sr` returns exactly `Linux 6.18.62`, two fields parsed apart, resting
  on the `-kernel` image (`vmlinux-6.18.62-211`;
  `internal/adapters/outbound/runtime/firecracker/boot/config/config.go:65-66`
  renders no release arg) and on a double's `hello\n` parsing to one field
  (`guest.mjs:48-53,161-181`).
- `uname -a` is non-empty and carries no `microsoft`/`wsl` marker, the weakest
  of the five because it excludes one failure mode rather than proving a guest
  (`:58,184-196`).
- `echo <per-run token>` returns the token, which exists only in that command's
  argv and is never shell-expanded (`:64,199-208`).
- a token written to `/aiboxd-writable-probe` in one exec is read back in a
  second, separate exec (`:230-268`).
- two sandboxes report different `boot_id`s, each a UUID (`:283-312`), which is
  per-kernel-boot and so cannot repeat if one boot served both. Both sandboxes
  were created in one daemon run and their `boot_id`s differ (`b57c5975-…`
  against `6422f28f-…`), so the daemon mints a separate microVM per sandbox
  rather than reusing one.

The persistence assertion is deliberately no stronger than cross-exec
visibility: **do not assert an attribution we do not manage.** The step does not
run `df -P /`, which would require `/` to be a `/dev/` block device: what the
guest mounts `vdb` as is Kata's storage layout, not an aiboxd property, and a
gate on it would fire for a reason that is not an aiboxd defect
(`:219-226`). Nothing here claims the writable disk, the device, the filesystem
type, or that a write reached disk rather than a cache — a reader who expects a
disk-attribution check will not find one, and its absence is the decision.

### make conformance-fs (13/13)

This is the real-guest gate for the three filesystem routes: every operation is
the real SDK's (`Sandbox.fs.writeFile` → `POST …/fs/write`, `Sandbox.fs.readFile`
→ `POST …/fs/read`, `Sandbox.fs.mkdir` → `POST …/fs/mkdir`), and the results are
checked two ways: `fs.readFile`'s returned string/Buffer is compared in-process
against the expected content/md5 (`conformance/fs-write.mjs`), while guest
`Sandbox.runCommand` checks the on-disk file (`cat`, `md5sum`, `wc -c`,
`test -d`). Real output from a run on 2026-12-18 against a `-backend=real`
daemon:

```
$ make conformance-fs
OK   Sandbox.create fs-proof-1797633642742-m7ee (1875ms)
     observed: fs-proof-1797633642742-m7ee
OK   test -e /vercel/sandbox/notes/README.md before the write (18ms)
     observed: exitCode=1 stdout=""
OK   fs.writeFile /vercel/sandbox/notes/README.md (1040 B) (25ms)
     observed: returned: undefined
OK   guest cat /vercel/sandbox/notes/README.md: the bytes are at the requested path (8ms)
     observed: exitCode=0 stdout="line 01: lorem ipsum dolor sit amet, consectetur adipiscing elit\n ... line 16: ...\n"
OK   guest md5sum /vercel/sandbox/notes/README.md: the bytes match writeFile's input (6ms)
     observed: exitCode=0 stdout="cae3ea1c76c775d415572970b4043e23  /vercel/sandbox/notes/README.md\n"
OK   guest wc -c /vercel/sandbox/notes/README.md: the size matches (6ms)
     observed: exitCode=0 stdout="1040\n"
OK   fs.readFile /vercel/sandbox/notes/README.md ("utf8") (10ms)
     observed: returned: 1040 chars
OK   fs.mkdir /vercel/sandbox/mkdir-probe/nested ({recursive: true}) (5ms)
     observed: returned: undefined
OK   guest test -d /vercel/sandbox/mkdir-probe/nested (5ms)
     observed: exitCode=0 stdout=""
OK   fs.writeFile /vercel/sandbox/big.bin (200000 B, 3 chunks) (40ms)
     observed: returned: undefined
OK   guest md5sum /vercel/sandbox/big.bin: the chunked bytes match (6ms)
     observed: exitCode=0 stdout="6b97b51c82a3b6527cf89ebb6f420651  /vercel/sandbox/big.bin\n"
OK   guest wc -c /vercel/sandbox/big.bin: the chunked size matches (5ms)
     observed: exitCode=0 stdout="200000\n"
OK   fs.readFile /vercel/sandbox/big.bin (Buffer): the chunked bytes round-trip (20ms)
     observed: returned: <Buffer 200000 B md5=6b97b51c82a3b6527cf89ebb6f420651>
stopped fs-proof-1797633642742-m7ee

13/13 steps OK
```

That is the byte-for-byte landing of `fs.writeFile` at the requested path in a
real guest, not just a `200`. The 200,000-byte write is larger than one Exec
argv chunk (`guestfs.PayloadMax` = 98,031 bytes of content per chunk,
`internal/domain/guestfs/write_argv.go:143`), so it exercised the chunked
staging under `/tmp` and the single `mv -f` rename into place (3 chunks), and
the guest md5 matched. In that image (`vercel/sandbox/universal:latest`, guest
Alpine 3.20.10) the container rootfs is a single ext4 filesystem on `/dev/vdb`,
and `/tmp` shares it with `/vercel/sandbox` and every normal container path
(`/home`, `/root`, `/var`, `/etc`, `/usr`, `/opt`, `/run`, ...), so the `/tmp`
staging → `mv -f` rename is same-mount for those paths (measured 2026-12-19).
The guest's only separate mounts are the pseudo/tmpfs ones (`/proc`, `/sys`,
`/dev`, `/dev/pts`, `/dev/shm`, `/dev/mqueue`); a target on one of those (e.g.
`/dev/shm`) would be cross-device from `/tmp` and is not covered by that
measurement. The claim is scoped to that measured image and layout, not to
every possible mount or path. `fs.readFile` returned the 1040-character text and
the 200,000-byte buffer byte-identically, and `fs.mkdir` created a missing nested
directory that the guest then saw.

### make agent-demo

A real model wrote a real file inside a real microVM. On 2026-12-18, against the
same `-backend=real` daemon, the `lorem` scenario drove a real model
(`DeepSeek-V4.1-Flash-1214`) through an OpenAI-compatible endpoint with
`generateText` and three tools: `run_in_sandbox` (`Sandbox.runCommand`),
`write_file` (`Sandbox.fs.writeFile`) and `read_file` (`Sandbox.fs.readFile`,
offered but not used). The prompt stated one outcome — create
`/vercel/sandbox/notes/README.md` holding lorem ipsum — never the steps. The
run took 4 steps (`finishReason: stop`) in sandbox `sb-6` and the model:

- called `write_file` first, for `/vercel/sandbox/notes/README.md`, which landed
  and created the missing parent `/vercel/sandbox/notes` itself;
- ran `ls -l /vercel/sandbox/notes/README.md` — `-rw-r--r-- 1 root root 441`;
- ran `cat /vercel/sandbox/notes/README.md` — the 7 lines matched what was written;
- ran `wc -l -w -c /vercel/sandbox/notes/README.md` — `7 67 441`.

After the loop the harness issued its own `cat /vercel/sandbox/notes/README.md`
through `sandbox.runCommand`, printed the guest's output and `exitCode: 0`, and
compared those bytes with the content the write tool had been handed. A model
that claimed success and wrote nothing fails that check.

This is direct evidence that the SDK's `Sandbox.fs.writeFile` landed at the
requested path in a real microVM: the model's first `write_file` succeeded
without a separate `mkdir`, creating the missing parent itself
(`guestfs.FileWriteCommands` runs `mkdir -p` before staging,
`internal/domain/guestfs/write_argv.go:272-274`), and the guest's `ls`/`cat`/`wc`
confirmed the 441-byte, 7-line file. `fs/write`'s delivery is also directly
measured by `make conformance-fs` above.

It cannot be the doubles: `fs/write` answers `501` under `fake`, so there would
be no file to `cat` back, and the fake's command script is `hello\n`/exit 0
then exit 7, not the guest's `ls`/`cat`/`wc` output.

The agent-loop's `uname` run is the model-chosen counterpart to the guest suite,
and its `lorem` run is the stronger one: `make agent-demo` drove a model through
an OpenAI-compatible endpoint with `generateText`, the model chose `uname -a`,
and the sandbox returned
`Linux sb-2 6.18.62 #1 SMP Tue Nov 17 12:01:13 UTC 2026 x86_64 Linux` with exit 0
against the same privileged daemon. (The `lorem` run on 2026-12-18 was 4 steps,
`finishReason: stop`, sandbox `sb-6`: the model's first `write_file` landed at
`/vercel/sandbox/notes/README.md`, created the missing parent itself, and the
guest's `ls -l` / `cat` / `wc -l -w -c` reported 441 bytes and `7 67 441`;
recorded under `fs/write` below and in `docs/FEASIBILITY.md` §2.) The doubles
answer `hello\n`/exit 0 for any command and never read it
(`internal/composition/wiring/wiring.go:223-230`,
`internal/adapters/outbound/fake/stream.go:161-173`), so that line cannot be
theirs; `6.18.62` is the `-kernel` image and `sb-2` is the sandbox id sent as
the guest's hostname
(`internal/adapters/outbound/runtime/kata/payload/payload_sandbox.go:39`,
`internal/domain/sandbox/usecase/provision.go:59`). The demo fails the run if
the model skips the tool or if a result matches the script for a command that
could not produce it (`demo/agent-loop/main.mjs:202-204`, re-checked at
`:641-644`), and it exited 0. The model only reported what the tool returned;
the guest identity rests on the same kernel and hostname facts the suite
asserts, not on the model verifying anything.

### aiboxd/cmd/resume-spike

The harness that first proved the preserved writable rootfs re-boots as a fresh
VM, re-runs the Provision RPC sequence, and keeps the marker only with a bounded
guest `/bin/sync` before the VMM is killed. It boots a sandbox, writes a marker
in the container rootfs, reads `boot_id` and `/etc/resolv.conf`, flushes the
guest filesystem with a bounded `/bin/sync`, stops the VM (`Runtime.Stop` +
`Network.Detach`, keeping the writable), boots a **second fresh VM** on the same
preserved disk, re-runs the Provision RPC sequence, and asserts the marker is
byte-identical, `boot_id` changed, `exec` works, the container rootfs is intact
and the resolver is present. The flush is mandatory: `Stop` SIGKILLs the VMM, so
unflushed writes die in page cache (the first real run lost its marker exactly
this way).

Built with `make resume-spike` (from the repo root) or
`go build ./cmd/resume-spike` in `aiboxd/`. The binary takes its flags directly
(it accepts no `-config`): `-backend=fake|real` (default `fake`), `-assets-dir`,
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

### Real backend create measurement

`-backend=real` has completed a create. A run on 2026-12-17 of the conformance
suite's seven steps against `aiboxd -backend=real` as root (`-jailer`,
`-firecracker`, `-kernel`, `-rootfs`, `-chroot-base=/var/lib/aiboxd-jail`,
`-cache-dir=/var/lib/aiboxd-cache`); all seven returned OK — create, get, list,
both command forms, stop — with create at 4,661 ms against 24 ms for the same
suite on the doubles (measured). The suite now has eight steps (the explicit
snapshot step); `make conformance` passes 8/8. The real-guest suite
(`make conformance-guest`) passed 32/32 including the stop/resume and snapshot
round-trips, and `aiboxd/cmd/resume-spike` printed its PASS line. The run before
it failed inside a booted guest (`vsock handshake failed … guest port 1024`), so
the real path was live. Create also got past the carrier wait, which is where a
`vdb` the VMM could not open would have surfaced — so constraint 7's chown is no
longer untested, though the failure mode it prevents stays derived rather than
observed: a VMM that cannot open `vdb` is expected to die before it attaches the
NIC, and the symptom is a carrier timeout, not a permission error
(`internal/adapters/outbound/network/ports/runner.go:113`,
`internal/adapters/outbound/network/carrier.go:15-35`).

## Guest identity and backend evidence

### What the conformance suite cannot prove

`make conformance` cannot prove guest identity from its assertions. The suite's
two command assertions are `echo hello` → `hello\n`
(`conformance/live.mjs:198-210`) and `sh -c "exit 7"` → `exitCode 7`
(`:213-224`), which are exactly what the fake's script answers
(`internal/composition/wiring/wiring.go:223-230`,
`internal/adapters/outbound/fake/stream.go`), because one suite had to pass
against both; `make conformance` on the default backend prints the same OK lines
here, `got … want …` text included. What separates the two runs is that the
backend cannot fall back
(`internal/adapters/inbound/cli/options/assets/assets.go:35-58`), that under
`real` the streaming port is the guest agent and not the script
(`internal/composition/wiring/real.go:68-121`, `selectStream` at
`internal/composition/wiring/wiring.go:202-210`), and the 4.7 s boot against
24 ms. **Guest identity is proved by a separate suite, and it is the primary
evidence.** `conformance/guest.mjs` runs via `make conformance-guest`
(`Makefile:207-217`): it requires `AIBOXD_URL`, never starts or builds a server,
and so can only be pointed at a `-backend=real` daemon. It needs no model and no
provider key, which makes it deterministic and re-runnable — a gate, not an
anecdote.

The selection itself is covered by tests — `TestStreamSelectionFollowsTheBackend`,
`TestFileSystemIsWiredForTheRealBackend`, `TestVMIDsFeedBothAdapters`,
`TestBackendRealRequiresAssets` — but those assert configuration and call order,
not a boot. The adapters' own suites still run without root: the Firecracker
tests write a stub jailer script into `t.TempDir()`
(`newHarness` in `internal/adapters/outbound/runtime/firecracker/boot/tests/harness_test.go:114-124`)
and the network tests substitute `network.Config.Runner`
(`internal/adapters/outbound/network/tests/constructor_test.go:31-32`). The
conformance suite still cannot tell the two backends apart.

### kata.Agent and the filesystem routes

`kata.Agent` has talked to a real kata-agent — for create, for commands and for
the filesystem routes. The adapter is wired under `-backend=real`
(`internal/composition/wiring/real.go:68-121`), and `WaitReady` and `Provision`
reached a booted guest (create does not return without both,
`internal/domain/sandbox/usecase/provision.go:157,166`). `Exec` is the part with
re-runnable evidence: `make conformance-guest` issues `uname -sr`, `uname -a`,
`echo <per-run token>` and `cat <boot_id>` through `runCommand`, and each
returned what only a process exec'd with that argv could return (quoted above),
plus a write and a separate read-back: the token written to
`/aiboxd-writable-probe` came back byte-identical
(`aiboxd-persist-1797538230551-2whp5ek2`, the 2026-12-17 run), which is
visibility across two execs in one sandbox and not a claim about where the
bytes live. The agent-loop's `uname -a` is a further `Exec`, and the only one a
model chose. The doubles cannot mimic any of these: they ignore the command and
answer `hello\n`/exit 0. Its own tests still use a stub `AgentService` behind a
real `CONNECT`/`OK` handshake and real ttrpc
(`internal/adapters/outbound/runtime/kata/tests/harness_test.go:21-27,366-372`), which
exercises framing, protobuf encoding and status encoding — not a guest.
`fs/write`, `fs/read` and `fs/mkdir` all reach the guest through this same
`Exec` path and were exercised on a live guest by `make conformance-fs` (13/13);
`stdin` is implemented and wired for `-backend=real`, but has not been exercised
against a live guest — its tests stop at a stub agent.

### fs/write history and scope

`fs/write` is guest-verified by `make conformance-fs` (13/13) — the bytes land
at the requested path inside the container. The handler is implemented and its
payload is pinned end to end — a real HTTP request through the real `kata.Agent`
over real ttrpc to a stub agent — by
`internal/adapters/inbound/daemon/tests/fswrite_payload_test.go:81,296,412`,
and `serveHTTP` calls `SetFileSystem` only when `fileSystem` returns non-nil,
which is `-backend=real` only
(`internal/adapters/inbound/cli/daemonrun/serve.go:95,140-142`,
`internal/composition/wiring/wiring.go:158-163`): the fake has no guest, so the
route answers a typed `501` rather than report a write that went nowhere
(`internal/adapters/inbound/daemon/export_fs_test.go:28`,
`TestFsWriteWithoutAChannelIsTyped501`; control
`internal/adapters/inbound/daemon/tests/fs_write_unwired_test.go:18`).

The route was **100% dead** before the first fix: it composed
`/run/kata-containers/rootfs/…`, while the agent strips only
`KATA_GUEST_SHARE_DIR` (`/run/kata-containers/shared/containers/`, kata
`rpc.rs:136`, strip at `:2334-2345`) and failed every write with "prefix not
found". The path was then `kataSharedDir + path` (`kataSharedDir` is defined in
`internal/adapters/outbound/runtime/kata/payload/payload_guest_paths.go:1-74`,
whose comment documents why CopyFile is rooted at the GUEST's shared dir and
cannot reach the container), which reached the guest's shared dir but not the
container: the container mounts only `/proc`, `/sys`, `/dev`, `/dev/pts`,
`/dev/shm` and `/dev/mqueue`
(`internal/adapters/outbound/runtime/kata/payload/payload_spec.go:94`), and
`CreateContainerRequest.SharedMounts` — the field that would carry the shared
dir in — is never assigned (it appears only in the generated bindings,
`internal/adapters/outbound/runtime/kata/protocols/grpc/agent.pb.go:51`). So
that mechanism could only ever return success while putting the file where the
sandbox could not read it. **That mechanism is now deleted: `fs/write` delivers
by `Exec` inside the container.** `deliverFiles` runs every install through
`command.ExecAgent.Exec`, the same mechanism `fs/mkdir` and `fs/read` use
(`internal/adapters/inbound/daemon/handlers/fs.go:135-163`,
`internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:213-231`);
`ports.FileWriter`, its `WriteFiles` builder and the kata `CopyFile` adapter
method are gone, and the route is wired through `SetFileSystem`
(`internal/adapters/inbound/daemon/server_options.go:74-83`). One exec message
cannot carry 64 MiB, so `guestfs.FileWriteCommands` chunks each entry: each chunk
is bounded by the kernel's per-argument limit `MAX_ARG_STRLEN` (131,072 bytes),
the chunks are staged under `/tmp`, and the target is installed with one `mv -f`
(`internal/domain/guestfs/write_argv.go:237-291`).

**Guest-verified.** `make conformance-fs` (2026-12-18, sandbox
`fs-proof-1797633642742-m7ee`) drove the real SDK's `fs.writeFile`, `fs.readFile`
and `fs.mkdir` against `-backend=real` and passed 13/13: the 1040-byte write
matched the guest's `md5sum` and `wc -c`; the 200,000-byte write was larger than
one chunk (`guestfs.PayloadMax` = 98,031 bytes,
`internal/domain/guestfs/write_argv.go:143`), exercised the 3-chunk staging
under `/tmp` + `mv -f` rename, and matched the guest's `md5sum`
(`6b97b51c82a3b6527cf89ebb6f420651`) and `wc -c` (`200000`); `fs.readFile`
returned the text and the Buffer byte-identically; `fs.mkdir` created a missing
nested directory the guest saw. In that image
(`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) the rootfs is one ext4
filesystem on `/dev/vdb`, shared by `/tmp`, `/vercel/sandbox` and every normal
container path (`/home`, `/root`, `/var`, `/etc`, `/usr`, `/opt`, `/run`, ...),
so the `/tmp` staging → `mv -f` rename is same-mount for those paths (measured
2026-12-19); the only separate mounts are the pseudo/tmpfs ones (`/proc`,
`/sys`, `/dev`, `/dev/pts`, `/dev/shm`, `/dev/mqueue`), and a target on one of
those (e.g. `/dev/shm`) would be cross-device from `/tmp` and is not covered.
That is scoped to the measured image and layout, not every possible mount or
path. `make agent-demo` (2026-12-18, 4 steps) is consistent: the model's first
`write_file` landed at `/vercel/sandbox/notes/README.md` and created the missing
parent itself (`guestfs.FileWriteCommands` runs `mkdir -p`,
`internal/domain/guestfs/write_argv.go:237,272-274`), and the guest's
`ls -l`/`cat`/`wc -l -w -c` reported 441 bytes and `7 67 441`.

### stdin: unverified against a live guest

`stdin` is implemented and wired for `-backend=real`, but **has not run against a
live guest, and should not be read as proven.** Its tests stop at a stub agent
behind real ttrpc, which pins framing and payload fields, not guest behaviour.
Two guest-side facts remain unverified: (1) whether kata-agent accepts a
`WriteStdin` for an exec started on an earlier, now-closed connection — the
adapter dials fresh per call, and the assumption that the agent keys processes by
`(container, exec id)` in its own state is documented as a hypothesis
(`internal/adapters/outbound/runtime/kata/guest/stdin.go:16-29`); (2) that the
guest is not idempotent on close, so the "already closed" behaviour lives in the
route rather than in the adapter
(`internal/adapters/outbound/runtime/kata/guest/stdin.go:89-98`).

`fs/read` and `fs/mkdir` are guest-verified by `make conformance-fs` (13/13):
the guest saw the 1040-character text and 200,000-byte Buffer read back, and the
nested directory created by `fs.mkdir` (`test -d` exit 0). `fork` and
`cmd/{id}/kill` are not routes at all, so they are `404`. Mounts, regions, and
network policy have no implementation (`persistent:true` is
`400 unsupported_parameter`,
`internal/adapters/inbound/daemon/handlers/sandbox_create.go:22-32`; a create
body carrying a field the schema does not model is `400` because unknown fields
are rejected, `internal/adapters/inbound/daemon/httpx/httpx.go:138-160`).

Stop/resume and explicit snapshots **are** implemented: a stopped-with-preserved
sandbox's session routes answer `410 sandbox_stopped` and resume on
`?resume=true` (`GET ?resume=true` never answers `410`: `200` with
`resumed:true/false`, `409 sandbox_not_resumable`/`sandbox_not_ready`, `422`
while stopping or snapshotting, `404` unknown); the four snapshot routes
(`POST …/sessions/{id}/snapshot`, `GET /v2/sandboxes/snapshots`,
`GET|DELETE /v2/sandboxes/snapshots/{id}`) and create-from-snapshot serve the
contract in `conformance/FINDINGS.md` §8.1.1. Both are **filesystem-only**: a
resume or a create-from-snapshot boots a fresh VM (no memory is restored,
`boot_id` changes, the guest clock jumps to the new boot). On `-backend=real`,
sandbox and snapshot records are persisted as two atomic versioned JSON
manifests under `<cache-dir>/state/` and loaded before the startup artifact
sweep; non-settled sandboxes are reconciled to `Failed` on restart with
`machineRef` 0 and live network handles cleared (address metadata kept), while
`Stopped`/`Failed` keep their state. A corrupt manifest fails startup before the
sweep; `-backend=fake` remains ephemeral and command logs/ledger stay ephemeral.
The store is still a single-daemon local cache, not shared storage. Sync on stop
and on capture is best-effort, so a crash between the last guest write and the
bounded `sync` can lose that write. A legacy stopped entry
(stopped without a preserved disk, or before resume existed) answers
`409 sandbox_not_resumable`; `persistent:true` is `400 unsupported_parameter`;
there is no CLI snapshot subcommand (snapshots are SDK/HTTP only); and the
internal `meta.json` beside a snapshot's disk carries `sizeBytes:0` (the API
record carries the true size).

### gid-policy, image map, region and cwd

`-gid-policy` reaches the payload builders; no guest has consumed it. The value
is parsed before startup
(`internal/adapters/inbound/cli/options/auth/auth.go:13-16`, called from
`internal/adapters/inbound/cli/daemonrun/cli_daemon.go:91`) and travels on
`sandbox.CreateCommand.GIDPolicy` → `ports.GuestSpec.GIDPolicy`
(`internal/domain/sandbox/usecase/provision.go:71`) →
`kata.CreateContainerFromImage`
(`internal/adapters/outbound/runtime/kata/guest/agent_provision.go:20`,
`internal/adapters/outbound/runtime/kata/payload/payload_container.go:113`), and
separately into `artifacts.Config.UserGroupPolicy` so the artifact's default
working directory is owned by the same user
(`internal/composition/wiring/real.go:69-75`,
`internal/adapters/outbound/artifacts/ingest/build.go:86`,
`internal/adapters/outbound/artifacts/ingest/build.go:194-214`). It decides
**only the gid for an image whose `User` names a bare uid**: an explicit
`uid:gid` is taken verbatim, and an image with no `USER` is `0:0` under either
policy (`internal/shared/image/tests/user_ids_test.go:54-99`). It is not a
security control and mitigates nothing — in particular not `setuid`. The hop is
pinned by
`internal/domain/sandbox/tests/create_image_config_policy_test.go` and
`internal/adapters/outbound/runtime/kata/tests/spec_user_gid_test.go`; under
`-backend=fake` the spec reaches `fake.Agent.Provision`, which records it and
does nothing with it (`internal/adapters/outbound/fake/agent.go:60-67`).

The image map's targets are placeholders. The seven managed names (`universal`,
`node:22`, `node:24`, `node:26`, `python:3.14`, `ubuntu`, `arch`) are Vercel's;
the OCI references they point at are stand-ins (`alpine:3.20`, `ubuntu:24.04`,
…) that contain none of the tooling Vercel's base images ship. `arch` maps to
`REFUSE:arm64` because this host is x86_64, so it is a
`400 unsupported_image_arch` rather than a wrong-architecture boot. The table
says this about itself
(`internal/adapters/inbound/daemon/views/imagemap.json`).

The session `region` and `cwd` are defaults, not observations.
`defaultRegion = "iad1"` and `defaultCwd = kernel.DefaultWorkingDir`
(`/vercel/sandbox`) are constants in
`internal/adapters/inbound/daemon/handlers/sandbox.go:30,38`, applied at
`internal/adapters/inbound/daemon/handlers/sandbox_create.go:86,88,97,162,164,176`
`internal/adapters/inbound/daemon/handlers/sandbox_get.go:89`,
`internal/adapters/inbound/daemon/handlers/snapshot.go:80,105`. Neither is read
from Vercel or from the guest, and they rest on different grounds. `region` is
the SDK's own documented default — `const DEFAULT_SANDBOX_REGION = "iad1"`
(`conformance/node_modules/@vercel/sandbox/dist/constants.js:5`), described on
the create parameter as "The region to create the sandbox in. Defaults to
`iad1`" (`conformance/node_modules/@vercel/sandbox/dist/sandbox.d.ts:97`) —
chosen because a client that omits `region` expects `iad1` and this backend
answers it. `cwd` is this backend's choice: `/vercel/sandbox` is the SDK's
documented *write* default (`sandbox.d.ts:963`, "Defaults to writing to
/vercel/sandbox unless an absolute path is specified") and the value on the
`cwd` accessor (`:487`), which makes it a defensible value for a session field,
but nothing observes it. The conformance capture cannot corroborate either: its
responses were served from this project's own stub, not by Vercel
(`conformance/FINDINGS.md:9`, answered on `127.0.0.1:3999` per `:28`), so it
pins the SDK's request and parse shapes and never Vercel's response values.
FINDINGS.md records that provenance but does not draw this line itself.

### The 500 ms exit drain

The 500 ms exit drain can truncate a burst. kata-containers 4.4.0 drains a
process's pipes for at most 500 ms after exit and then reports EOF
(`src/agent/src/rpc.rs:817-895`, recorded at
`internal/adapters/outbound/runtime/kata/guest/readstream/readstream.go:15-27`).
A process that writes more than the drain window can therefore have its tail
truncated. Unverified against a real guest.

## Testing environment caveats

`mknod` is `EPERM` on this host (SELinux Enforcing, no `CAP_MKNOD`, inside
`unshare -r` or not), so no test creates a real device node.
`TestIngestRefusesCharDevice` therefore exercises the production decision
function `sanitiseEntry` directly with the mode `Lstat` reports for a char and a
block device, and `TestIngestRefusesCharDeviceThroughTheBuild` injects the
refusal through the `store.strip` seam to pin build's failure path
(`internal/adapters/outbound/artifacts/tests/ingest_privileged_metadata_test.go:334-413`).
Both the unlink before the error and "a real node is refused in a real image" are
**code-path-verified only** — reported as a coverage gap rather than claimed as
tested (`:353-355`).

The user-namespace requirement is real, and `go test ./...` alone does not
cover it: the artifact tests need to `chown` to arbitrary uids to preserve layer
ownership, so outside a user namespace they **skip** rather than fail
(`internal/adapters/outbound/artifacts/tests/support_test.go:355-369`, which
tells you to run `unshare -r go test ./...`). A green `go test ./...` on a host
without that privilege is therefore a subset, not the whole suite. `make test`
is plain `go test -count=1 ./...`; `make test-userns` is the wrapper that runs it
inside `unshare -r`, and it fails rather than silently skipping when `unshare`
is missing. On this host `unshare -r` maps only uid 0 (`uid_map` is
`0 1000 1`), so `os.Chown` to the jailer's 1000:1000 fails with EINVAL: the boot
config tests probe that in `allowStagingChownInUserNS` and fall back to the
`Config.Chown` seam, while ownership stays asserted by `stage_chown_test.go`.
The snapshot cleanup test injects its cleanup refusal through
`snapshots.CreateWithCleanup` instead of chmodding a directory to 0555, which
does not block removal for uid 0 (`CAP_DAC_OVERRIDE`). `make cover` enforces the
aggregate statement-coverage floor (82.0%; measured 82.3%) over production
packages with `-coverpkg`, excluding generated kata protocols from the
denominator; `make check` runs `fmt vet test test-demo check-protos layout-guard
cover`, and `make check-full` adds `race` and `test-userns`.

The hand-rolled alternative was **considered and not taken**, and the reason is
a trade, not a proven outcome: no prototype exists and none was measured, so
nothing is claimed about how it would have performed. What is claimed is the
failure mode avoided — roughly 500 lines of framing and codec whose bug is a
wrong field number silently mis-encoding guest configuration. That decision is
recorded in `internal/domain/sandbox/tests/deps_test.go`.

## Startup and operations details

The full fake-backend demo output re-measured on this host on 2026-12-22
(`aiboxd run -backend=fake -dns 192.0.2.53`, exit 0; stdout is empty, the lines
below are stderr):

```
backend=fake (in-memory doubles; no root, no Firecracker, no network) auth=bearer-required dns=192.0.2.53
startup sweep: 0 transient artifact dir(s) removed
created sb-1 from alpine:3.20 (256MiB, 1vcpu): state=ready machine=4000 net=netns-sb-1 tap=tap-sb-1 guest=10.0.0.2/30
boot order: artifact.SweepTransient -> artifact.Materialize -> artifact.Writable -> network.Attach -> runtime.Boot -> network.Carrier -> network.Egress -> agent.WaitReady -> agent.Provision
hello
exec "/bin/sh -c true": exit=0
stopped sb-1: state=stopped
second stop: nil (idempotent)
exec after stop: refused (sandbox is stopped: sandbox "sb-1")
```

The `boot order` line is the recorder's call list printed after the create
returns (`internal/adapters/inbound/cli/daemonrun/lifecycle.go:163-167`), so it
is the order that executed, not a comment — which is why it gained
`artifact.Writable` when the clone became its own step.

The daemon's own help is the manual page: `aiboxd help`, `aiboxd <command> -h`.
Each is rendered from the same flag registrations the binary parses, so an option
cannot be documented without existing.

The wire contract is proven against `@vercel/sandbox` `5.4.0` — the version the
lockfile installs and the one every capture in `conformance/` records.
`conformance/package.json:14` pins the exact `"5.4.0"` (not a caret range);
later releases may drift and have not been validated. `aiboxd sdk latest`
reports the pin, the lockfile version and the registry's latest side by side so
the drift is visible rather than discovered.
