# Verification guide

What to run, what success looks like, and what each gate does and does not
prove. The evidence behind the claims in the [root README](../README.md) and the
[aiboxd architecture deep dive](../aiboxd/README.md) lives here and in
[`conformance/FINDINGS.md`](../conformance/FINDINGS.md).

## Table of Contents

* [Quick start](#quick-start)
* [Wire conformance (fake backend)](#wire-conformance-fake-backend)
  * [aiboxd dev conformance (9/9)](#aiboxd-dev-conformance-99)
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
  * [stdin: verified against a live guest](#stdin-verified-against-a-live-guest)
  * [fork and cmd/{id}/kill](#fork-and-cmdidkill)
  * [gid-policy, image map, region and cwd](#gid-policy-image-map-region-and-cwd)
  * [The 500 ms exit drain](#the-500-ms-exit-drain)
* [Testing environment caveats](#testing-environment-caveats)
* [Startup and operations details](#startup-and-operations-details)

## Quick start

From the repo root:

| command | needs | success looks like |
|---|---|---|
| `aiboxd dev conformance` | Go, Node `>=22.19.0`, `npm ci` in `conformance/` on first run; no root or VM | `9/9 steps OK` |
| `make conformance-guest` | `AIBOXD_URL`, `AIBOXD_AUTH_TOKEN`, a live `-backend=real` daemon | `32/32 steps OK` |
| `make conformance-fs` | same environment as `conformance-guest` | `13/13 steps OK` |
| `make agent-demo` | same environment plus `OPENAI_API_KEY` and `OPENAI_MODEL`; `npm ci` in `demo/agent-loop/` | `4 steps`, guest `cat` matches the written file |
| `make resume-spike` | Go; `-backend=real` run needs root, KVM, VM assets, `-chroot-base` and `-cache-dir` | `PASS marker-persisted boot-id-changed exec-ok` |

The three live gates never start or build a server, and they forward
`AIBOXD_AUTH_TOKEN` verbatim rather than defaulting it.

## Wire conformance (fake backend)

`aiboxd dev conformance` runs on the `fake` backend on purpose: it proves the
wire layer, not that a guest booted. It builds the daemon, starts it on a
temporary config, and drives the real, unmodified `@vercel/sandbox@5.4.1`
against it. The SDK's own zod validators are the oracle, so a pass means the
vendor's client accepted the responses, not that a transcribed schema matched.

The wire gate is now a subcommand of the binary rather than a `make` target; the
other gates named in this document are still individual `make` targets. That
changes only how a reader reproduces a run, never what was measured: the recorded
results below stand as measured at the dates given.

### aiboxd dev conformance (9/9)

```sh
aiboxd dev conformance
```

That runs the same steps as the retired `make conformance` target. `go run`
works from a checkout:

```sh
cd aiboxd && go run ./cmd/aiboxd dev conformance
```

Expected output (timings and per-step detail lines elided):

```
OK   Sandbox.create
OK   Sandbox.routes + domain(3000)
OK   Sandbox.get
OK   Sandbox.list
OK   runCommand (stdout + exit 0)
OK   runCommand (exit 7, not thrown)
OK   stop
OK   stopped: get stays stopped, runCommand resumes once, get ?resume=true runs
OK   snapshot: capture, get, list, create-from, delete (410 snapshot_not_found, source stays resumable)

9/9 steps OK
```

The nine steps cover create, get, list, `runCommand` (stdout and a non-zero
exit), stop, the stop/resume round-trip (`410 sandbox_stopped` → SDK
`withResume` → `GET ?resume=true` → retry once, new session epoch), the declared
ports route (`create` with `ports:[3000]` answers a route for 3000, the SDK's
`domain(3000)` resolves it, and an undeclared port throws), and the
explicit-snapshot lifecycle (capture, get, list, create-from, delete with `410
snapshot_not_found` and a scoped delete). The port route is an address only:
the URL names the declared port on the daemon's host and nothing listens or
forwards traffic there; that is a scope boundary, not a defect. It proves the
HTTP surface and the use cases behind it against the scripted `fake` adapters.
It does **not** prove a guest booted: that needs `-backend=real`, a jailer, a
kernel and a Kata rootfs, and is a separate, host-specific run.

The resume step is the one to read. After `stop`, a command on the same handle
is answered `410 sandbox_stopped`; the SDK's `withResume` resumes it
(`GET ?resume=true`) and retries **once**, the `onResume` spy fires exactly once,
and the session id advances an epoch (`sess_<id>_2`). A stale id answered `410`
is the same signal, not a terminal failure.

The snapshot step is read the same way: capture, read-back, create-from and
delete are all parsed by the SDK's own zod schema. The delete is **scoped**:
the deleted snapshot's id then throws `410 snapshot_not_found` on
`Snapshot.get` and on create-from-it, while both the captured sandbox (from its
own preserved disk) and the sandbox already made from it keep running.

### Ordering rules the SDK enforces

The waiting command form must stream NDJSON. Content-type must be exactly
`application/x-ndjson`, and the line order is structurally enforced by the SDK:
a metadata line first (`{"command":{"id","name",…,"exitCode":null,…}}`), then
zero or more `{"stream":"stdout"|"stderr","data":"…"}` lines, then a final line
whose `exitCode` is a **JSON number** (not a string, not `null`). Put the
finished line first, or a log line first, and the SDK rejects the stream.

| violation | what the SDK does |
|---|---|
| finished line first | `REJECTED`: `path=[command,exitCode] expected number, received null` |
| log line first | `REJECTED`: `path=[command] expected object, received undefined` |
| final `exitCode` as string `"0"` | `REJECTED`: `expected number, received string` |
| content-type `application/json` | `REJECTED`: `Expected a stream of command data` |

### Provenance

Every claim in the wire section is backed by a fixture in
[`conformance/FINDINGS.md`](../conformance/FINDINGS.md): the captured
request/response pairs in `capture.jsonl`, deliberate violations in
`negatives.jsonl`, and staged minimal bodies in `zod-demands.jsonl`. Reproduce
them from `conformance/`:

```sh
node driver.mjs        # 10 SDK operations against the recorder -> capture.jsonl, steps.jsonl
node negatives.mjs     # deliberate violations                     -> negatives.jsonl
node zod-demands.mjs   # staged minimal bodies                     -> zod-demands.jsonl
```

Two facts from `conformance/FINDINGS.md` matter most:

- **`teamId` and `projectId` are mandatory even with a custom `baseUrl`.**
  `{ baseUrl, token }` alone fails before any request with
  `Error: Missing credentials parameters to access the Vercel API: teamId, projectId`.
  The repo uses literal dummies (`team_dummy`, `prj_dummy`); the daemon checks
  the token, not these ids.
- **`VERCEL_SANDBOX_API_URL` also works** as an env-var seam without passing
  `baseUrl`. Without either, the SDK really hits Vercel.

The first captured request goes to the local listener, proving the switch:

```
method=POST  path=/v3/sandboxes  query=?teamId=team_dummy
headers.host=127.0.0.1:3999
headers.authorization=Bearer dummy-token-not-a-jwt
body={"projectId":"prj_dummy","ports":[3000],"timeout":60000,
      "image":"vercel/sandbox/universal:latest","env":{"FOO":"bar"}}
```

The daemon never trims the credential: it compares the presented header
byte-for-byte against the configured token with a constant-time compare, so a
stray space after the token is a different string and is rejected. The SDK's
`token` must therefore match exactly. The bundled CLI is laxer on its own side
only: it trims trailing whitespace off the token file it reads, so a file ending
in a newline still works.

## Real guest gates

The real-guest evidence is four separate gates against the real backend.

### make conformance-guest (32/32)

Every guest assertion is something only a booted microVM can answer, and every
one goes through `Sandbox.runCommand` (the exec path).

```sh
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> make conformance-guest
```

Expected output (abridged):

```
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
OK   snapshot round-trip: marker persists on the copy, boot_id changes, delete is scoped

32/32 steps OK
```

The two `boot_id`s differ, so the daemon boots a separate microVM per sandbox
rather than reusing one. The token written to `/aiboxd-writable-probe` in one
exec is read back byte-identical in a second, separate exec: visibility across
execs, not a claim about where on disk the bytes live. The stop/resume step
stops a sandbox and asserts, after the SDK's auto-resume, that the marker is
byte-identical, `boot_id` changed, and `/etc/resolv.conf` is still present. The
snapshot round-trip captures a fresh sandbox, creates a new sandbox from the
snapshot, asserts the marker is byte-identical on the copy with a different
`boot_id`, then deletes the snapshot and asserts both the copy still runs and the
captured sandbox still resumes from its own preserved disk.

The original five assertions each go through `Sandbox.runCommand`:

- `uname -sr` returns exactly `Linux 6.18.62`, two fields parsed apart. It rests
  on the `-kernel` image (`vmlinux-6.18.62-211`) and on a double's `hello\n`
  parsing to one field.
- `uname -a` is non-empty and carries no `microsoft`/`wsl` marker, the weakest
  of the five because it excludes one failure mode rather than proving a guest.
- `echo <per-run token>` returns the token, which exists only in that command's
  argv and is never shell-expanded.
- a token written to `/aiboxd-writable-probe` in one exec is read back in a
  second, separate exec.
- two sandboxes report different `boot_id`s, each a UUID, which is per-kernel-boot
  and so cannot repeat if one boot served both.

The persistence assertion is deliberately no stronger than cross-exec visibility:
**do not assert an attribution we do not manage.** The step does not run
`df -P /`, which would require `/` to be a `/dev/` block device: what the guest
mounts `vdb` as is Kata's storage layout, not an aiboxd property, and a gate on
it would fire for a reason that is not an aiboxd defect. Nothing here claims the
writable disk, the device, the filesystem type, or that a write reached disk
rather than a cache. A reader who expects a disk-attribution check will not find
one, and its absence is the decision.

### make conformance-fs (13/13)

This is the real-guest gate for the three filesystem routes: every operation is
the real SDK's (`Sandbox.fs.writeFile` → `POST …/fs/write`,
`Sandbox.fs.readFile` → `POST …/fs/read`, `Sandbox.fs.mkdir` →
`POST …/fs/mkdir`), and the results are checked two ways: `fs.readFile`'s
returned string/Buffer is compared in-process against the expected content/md5
(`conformance/fs-write.mjs`), while guest `Sandbox.runCommand` checks the
on-disk file (`cat`, `md5sum`, `wc -c`, `test -d`).

```sh
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> make conformance-fs
```

Expected output (abridged):

```
OK   Sandbox.create fs-proof-…
OK   fs.writeFile /vercel/sandbox/notes/README.md (1040 B)
OK   guest cat /vercel/sandbox/notes/README.md: the bytes are at the requested path
OK   guest md5sum /vercel/sandbox/notes/README.md: the bytes match writeFile's input
OK   guest wc -c /vercel/sandbox/notes/README.md: the size matches
OK   fs.readFile /vercel/sandbox/notes/README.md ("utf8")
OK   fs.mkdir /vercel/sandbox/mkdir-probe/nested ({recursive: true})
OK   guest test -d /vercel/sandbox/mkdir-probe/nested
OK   fs.writeFile /vercel/sandbox/big.bin (200000 B, 3 chunks)
OK   guest md5sum /vercel/sandbox/big.bin: the chunked bytes match
OK   guest wc -c /vercel/sandbox/big.bin: the chunked size matches
OK   fs.readFile /vercel/sandbox/big.bin (Buffer): the chunked bytes round-trip

13/13 steps OK
```

That is the byte-for-byte landing of `fs.writeFile` at the requested path in a
real guest, not just a `200`. The 200,000-byte write is larger than one Exec
argv chunk (`guestfs.PayloadMax` = 98,031 bytes of content per chunk), so it
exercised the chunked staging under `/tmp` and the single `mv -f` rename into
place (3 chunks), and the guest md5 matched. In that image
(`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) the container rootfs is
a single ext4 filesystem on `/dev/vdb`, and `/tmp` shares it with
`/vercel/sandbox` and every normal container path (`/home`, `/root`, `/var`,
`/etc`, `/usr`, `/opt`, `/run`, ...), so the `/tmp` staging → `mv -f` rename is
same-mount for those paths (measured 2026-12-19). The guest's only separate
mounts are the pseudo/tmpfs ones (`/proc`, `/sys`, `/dev`, `/dev/pts`,
`/dev/shm`, `/dev/mqueue`); a target on one of those (e.g. `/dev/shm`) would be
cross-device from `/tmp` and is not covered by that measurement. The claim is
scoped to that measured image and layout, not to every possible mount or path.
`fs.readFile` returned the 1040-character text and the 200,000-byte buffer
byte-identically, and `fs.mkdir` created a missing nested directory that the
guest then saw.

### make agent-demo

A real model wrote a real file inside a real microVM. On 2026-12-18, against the
same `-backend=real` daemon, the `lorem` scenario drove a real model
(`DeepSeek-V4.1-Flash-1214`) through an OpenAI-compatible endpoint with
`generateText` and three tools: `run_in_sandbox` (`Sandbox.runCommand`),
`write_file` (`Sandbox.fs.writeFile`) and `read_file` (`Sandbox.fs.readFile`,
offered but not used). The prompt stated one outcome: create
`/vercel/sandbox/notes/README.md` holding lorem ipsum, never the steps.

Both captures below predate the move to random sandbox ids, so their `sb-6` and
`sb-2` are sequential names from that build; a real-backend id today is `sb-` plus
sixteen random characters.

```sh
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> \
OPENAI_API_KEY=<key> OPENAI_MODEL=<model> make agent-demo
```

The run took 4 steps (`finishReason: stop`) in sandbox `sb-6` and the model:

- called `write_file` first, for `/vercel/sandbox/notes/README.md`, which landed
  and created the missing parent `/vercel/sandbox/notes` itself;
- ran `ls -l /vercel/sandbox/notes/README.md`: `-rw-r--r-- 1 root root 441`;
- ran `cat /vercel/sandbox/notes/README.md`: the 7 lines matched what was
  written;
- ran `wc -l -w -c /vercel/sandbox/notes/README.md`: `7 67 441`.

After the loop the harness issued its own `cat /vercel/sandbox/notes/README.md`
through `sandbox.runCommand`, printed the guest's output and `exitCode: 0`, and
compared those bytes with the content the write tool had been handed. A model
that claimed success and wrote nothing fails that check.

This is direct evidence that the SDK's `Sandbox.fs.writeFile` landed at the
requested path in a real microVM: the model's first `write_file` succeeded
without a separate `mkdir`, creating the missing parent itself
(`guestfs.FileWriteCommands` runs `mkdir -p` before staging), and the guest's
`ls`/`cat`/`wc` confirmed the 441-byte, 7-line file. `fs/write`'s delivery is also
directly measured by `make conformance-fs` above.

It cannot be the doubles: `fs/write` answers `501` under `fake`, so there would
be no file to `cat` back, and the fake's command script is `hello\n`/exit 0 then
exit 7, not the guest's `ls`/`cat`/`wc` output.

The agent-loop's `uname` run is the model-chosen counterpart to the guest suite,
and its `lorem` run is the stronger one: `make agent-demo` drove a model through
an OpenAI-compatible endpoint with `generateText`, the model chose `uname -a`,
and the sandbox returned
`Linux sb-2 6.18.62 #1 SMP Tue Nov 17 12:01:13 UTC 2026 x86_64 Linux` with exit 0
against the same privileged daemon. The doubles answer `hello\n`/exit 0 for any
command and never read it, so that line cannot be theirs; `6.18.62` is the
`-kernel` image and `sb-2` is the sandbox id sent as the guest's hostname. The
demo fails the run if the model skips the tool or if a result matches the script
for a command that could not produce it, and it exited 0. The model only reported
what the tool returned; the guest identity rests on the same kernel and hostname
facts the suite asserts, not on the model verifying anything.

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

The full verbatim run is in [`conformance/FINDINGS.md`](../conformance/FINDINGS.md)
§8.4.

### Real backend create measurement

`-backend=real` has completed a create. A run on 2026-12-17 of the conformance
suite's seven steps against `aiboxd -backend=real` as root (`-jailer`,
`-firecracker`, `-kernel`, `-rootfs`, `-chroot-base=/var/lib/aiboxd-jail`,
`-cache-dir=/var/lib/aiboxd-cache`) returned OK at every step (create, get,
list, both command forms, stop), with create at 4,661 ms against 24 ms for the
same suite on the doubles (measured). The suite now has nine steps (the explicit
snapshot step and the declared-ports route step); `aiboxd dev conformance` passes 9/9.
The real-guest suite (`make conformance-guest`) passed 32/32 including the
stop/resume and snapshot round-trips, and `aiboxd/cmd/resume-spike` printed its
PASS line. The run before it failed inside a booted guest (`vsock handshake
failed … guest port 1024`), so the real path was live. Create also got past the
carrier wait, which is where a `vdb` the VMM could not open would have
surfaced, so constraint 7's chown is no longer untested, though the failure mode
it prevents stays derived rather than observed: a VMM that cannot open `vdb` is
expected to die before it attaches the NIC, and the symptom is a carrier
timeout, not a permission error.

## Guest identity and backend evidence

### What the conformance suite cannot prove

`aiboxd dev conformance` cannot prove guest identity from its assertions. The
suite's two command assertions are `echo hello` → `hello\n` and
`sh -c "exit 7"` → `exitCode 7`, which are exactly what the fake's script
answers, because one suite had to pass against both; `aiboxd dev conformance` on
the default backend prints the same OK lines here, `got … want …` text included.
What separates the two runs is that the backend cannot fall back, that under
`real` the streaming port is the guest agent and not the script, and the 4.7 s
boot against 24 ms. **Guest identity is proved by a separate suite, and it is the
primary evidence.**
`conformance/guest.mjs` runs via `make conformance-guest`: it requires
`AIBOXD_URL`, never starts or builds a server, and so can only be pointed at a
`-backend=real` daemon. It needs no model and no provider key, which makes it
deterministic and re-runnable, a gate, not an anecdote.

The selection itself is covered by tests
(`TestStreamSelectionFollowsTheBackend`,
`TestFileSystemIsWiredForTheRealBackend`, `TestVMIDsFeedBothAdapters`,
`TestBackendRealRequiresAssets`), but those assert configuration and call order,
not a boot. The adapters' own suites still run without root: the Firecracker
tests write a stub jailer script into `t.TempDir()` and the network tests
substitute `network.Config.Runner`. The conformance suite still cannot tell the
two backends apart.

### kata.Agent and the filesystem routes

`kata.Agent` has talked to a real kata-agent: for create, for commands and for
the filesystem routes. The adapter is wired under `-backend=real`, and
`WaitReady` and `Provision` reached a booted guest (create does not return
without both). `Exec` is the part with re-runnable evidence: `make
conformance-guest` issues `uname -sr`, `uname -a`, `echo <per-run token>` and
`cat <boot_id>` through `runCommand`, and each returned what only a process
exec'd with that argv could return, plus a write and a separate read-back: the
token written to `/aiboxd-writable-probe` came back byte-identical, which is
visibility across two execs in one sandbox and not a claim about where the bytes
live. The agent-loop's `uname -a` is a further `Exec`, and the only one a model
chose. The doubles cannot mimic any of these: they ignore the command and answer
`hello\n`/exit 0. Its own tests still use a stub `AgentService` behind a real
`CONNECT`/`OK` handshake and real ttrpc, which exercises framing, protobuf
encoding and status encoding, not a guest. `fs/write`, `fs/read` and `fs/mkdir`
all reach the guest through this same `Exec` path and were exercised on a live
guest by `make conformance-fs` (13/13); `stdin` is implemented and wired for
`-backend=real`, and has been driven against a live guest through that backend,
so it is no longer a code-path-only claim (see below).

### fs/write history and scope

`fs/write` is guest-verified by `make conformance-fs` (13/13): the bytes land at
the requested path inside the container. The handler is implemented and its
payload is pinned end to end (a real HTTP request through the real `kata.Agent`
over real ttrpc to a stub agent), and `serveHTTP` calls `SetFileSystem` only
when `fileSystem` returns non-nil, which is `-backend=real` only: the fake has
no guest, so the route answers a typed `501` rather than report a write that
went nowhere.

The route was **100% dead** before the first fix: it composed
`/run/kata-containers/rootfs/…`, while the agent strips only
`KATA_GUEST_SHARE_DIR` (`/run/kata-containers/shared/containers/`) and failed
every write with "prefix not found". The path was then `kataSharedDir + path`,
which reached the guest's shared dir but not the container: the container mounts
only `/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm` and `/dev/mqueue`, and
`CreateContainerRequest.SharedMounts`, the field that would carry the shared
dir in, is never assigned. So that mechanism could only ever return success
while putting the file where the sandbox could not read it. **That mechanism is
now deleted: `fs/write` delivers by `Exec` inside the container.**
`deliverFiles` runs
every install through `command.ExecAgent.Exec`, the same mechanism `fs/mkdir`
and `fs/read` use; `ports.FileWriter`, its `WriteFiles` builder and the kata
`CopyFile` adapter method are gone, and the route is wired through
`SetFileSystem`. One exec message cannot carry 64 MiB, so
`guestfs.FileWriteCommands` chunks each entry: each chunk is bounded by the
kernel's per-argument limit `MAX_ARG_STRLEN` (131,072 bytes), the chunks are
staged under `/tmp`, and the target is installed with one `mv -f`.

**Guest-verified.** `make conformance-fs` (2026-12-18, sandbox
`fs-proof-1797633642742-m7ee`) drove the real SDK's `fs.writeFile`, `fs.readFile`
and `fs.mkdir` against `-backend=real` and passed 13/13: the 1040-byte write
matched the guest's `md5sum` and `wc -c`; the 200,000-byte write was larger than
one chunk (`guestfs.PayloadMax` = 98,031 bytes), exercised the 3-chunk staging
under `/tmp` + `mv -f` rename, and matched the guest's `md5sum`
(`6b97b51c82a3b6527cf89ebb6f420651`) and `wc -c` (`200000`); `fs.readFile`
returned the text and the Buffer byte-identically; `fs.mkdir` created a missing
nested directory the guest saw. In that image
(`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) the rootfs is one ext4
filesystem on `/dev/vdb`, shared by `/tmp`, `/vercel/sandbox` and every normal
container path (`/home`, `/root`, `/var`, `/etc`, `/usr`, `/opt`, `/run`, ...),
so the `/tmp` staging → `mv -f` rename is same-mount for those paths (measured
2026-12-19); the only separate mounts are the pseudo/tmpfs ones (`/proc`, `/sys`,
`/dev`, `/dev/pts`, `/dev/shm`, `/dev/mqueue`), and a target on one of those
(e.g. `/dev/shm`) would be cross-device from `/tmp` and is not covered. That is
scoped to the measured image and layout, not every possible mount or path.
`make agent-demo` (2026-12-18, 4 steps) is consistent: the model's first
`write_file` landed at `/vercel/sandbox/notes/README.md` and created the missing
parent itself (`guestfs.FileWriteCommands` runs `mkdir -p`), and the guest's
`ls -l`/`cat`/`wc -l -w -c` reported 441 bytes and `7 67 441`.

Bounds: entries over the 64 MiB `guestfs.MaxEntry` cap are refused `400`; the
256 MiB total bound applies while decompressing; nothing on the route bounds an
entry path. Entry paths are refused at `writePathMax` bytes or more, and the
staging name is a fixed-length SHA-256 (`ChunkTmp`), so the staging path cannot
grow with the entry name.

### stdin: verified against a live guest

`stdin` is implemented and wired for `-backend=real`, and it has been driven
against a live guest: a sandbox on `-backend=real` (image `alpine:3.20`, guest
kernel `6.18.62`) ran a detached `sh -c 'read line; echo GOT:$line'`, a separate
client process wrote 17 bytes to it on a connection of its own, and the command's
logs carried `GOT:hello-from-stdin` back. That write is what shows the per-call
dial reaches a command it did not start: the command belonged to an earlier
client invocation, and a new connection delivered bytes to it.

Closing stdin reaches the guest too, and the refusal after it lives in the route,
not in the adapter: a detached `cat > /tmp/stdin_done; echo stdin-eof-seen`
finished after a write, so the close was a real EOF at the command's stdin, and a
second write to that closed command exited 1 with `command_stdin_unavailable:
stdin is no longer accepting input for this command`. That second write was
refused by the route because the command was already closed, so it says nothing
about what the adapter would have done with a fresh dial; the 17-byte write above
is what settles the connection question. What the run establishes is the
route-to-guest path for commands this daemon started; it does not observe how
kata-agent keys those processes in its own state, which stays a documented
hypothesis rather than a measured fact.

The stub-agent tests still exist and still stop at the agent boundary: they pin
framing and payload fields, and the live run above is what covers guest
behaviour. `-backend=fake` remains distinct: the route answers a typed `501`
there, because only the real backend wires a stdin writer.

`fs/read` and `fs/mkdir` are guest-verified by `make conformance-fs` (13/13):
the guest saw the 1040-character text and 200,000-byte Buffer read back, and the
nested directory created by `fs/mkdir` (`test -d` exit 0).

### fork and cmd/{id}/kill

`fork` and `cmd/{id}/kill` are registered routes, not `404`s, and both have been
exercised against a live guest. `POST /v2/sandboxes/{name}/fork` creates a new
sandbox from the source's preserved disk (or its base image when the source has
none), copies the source's config, and refuses the SDK fork fields this daemon
does not model by name. It is served on both backends. A fork of a **running**
source with no preserved disk answered `200`, the new sandbox reported `running`
with its own session, and a command exec'd in it ran on the guest. The fork
booted from the base image rather than inheriting the source's filesystem: the
copy comes from the source's preserved disk and a running source has none, which
is the documented rule rather than a defect. A fork of a **stopped** source has
no recorded run, so that path stays uncovered, and no conformance step covers the
route.

`POST …/cmd/{cmdID}/kill` sends an explicit signal to one command's guest
process, defaulting to `SIGTERM` when the body names none or names zero, refuses
a command with no guest process bound yet, and answers a typed `501` under
`-backend=fake` because only the real backend wires a signaller. Live, a kill
of a detached `sh -c 'echo kill-target-started; sleep 300; echo
kill-target-survived'` carrying `{"signal":15}` answered `200` with the command
object, and the command's log output never advanced past `kill-target-started`.
A second kill sent `{}` (the `SIGTERM` default) to a `sleep 4; echo survived >
/tmp/killmarker`, also answered `200`, and the marker was absent after the 5 s
the command needed to reach that line. The signal value is the remaining gap: no
run has named anything but `SIGTERM`, so delivery of an arbitrary signal is
**not covered**.

`DELETE /v2/sandboxes/{name}` is implemented, and the CLI has matching verbs:
`aiboxd delete NAME` and `aiboxd sandbox delete NAME`. The CLI refuses a running
sandbox before sending anything unless `-force` is given, and
`-orphan-snapshots` sends `?deleteOrphanSnapshots=true`. The running refusal is
enforced **server-side** as well: a `DELETE` on a running sandbox answers `409
sandbox_running` unless the query carries `force=true` (the literal string).
That gate is **live-proven**: a direct `curl` `DELETE` of a running sandbox
returned `409`, and the same call with `?force=true` returned `200`. Orphan
snapshot cleanup runs **before** the sandbox is removed, so a cleanup failure
returns an error and changes nothing: the sandbox and its snapshot are still
there and the call can be retried; the cleanup is triggered only by the literal
`deleteOrphanSnapshots=true`. A successful delete answers `200` with the sandbox
object reporting `stopped` (the wire enum has no `deleted`), and a second delete
answers `404 sandbox_not_found`.

Mounts, regions, and network policy have no implementation (`persistent:true` is
`400 unsupported_parameter`; a create body carrying a field the schema does not
model is `400` because unknown fields are rejected).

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
bounded `sync` can lose that write. A legacy stopped entry (stopped without a
preserved disk, or before resume existed) answers `409 sandbox_not_resumable`;
`persistent:true` is `400 unsupported_parameter`; there is no CLI snapshot
subcommand: no verb captures, lists, gets or deletes a snapshot by id, and the
CLI reaches snapshots only through `create -source-snapshot` and
`delete -orphan-snapshots`; and the internal `meta.json` beside a snapshot's
disk carries `sizeBytes:0` (the API record carries the true size).

### gid-policy, image map, region and cwd

`-gid-policy` reaches the payload builders; no guest has consumed it. The value
is parsed before startup and travels on `sandbox.CreateCommand.GIDPolicy` →
`ports.GuestSpec.GIDPolicy` → `kata.CreateContainerFromImage`, and separately
into `artifacts.Config.UserGroupPolicy` so the artifact's default working
directory is owned by the same user. It decides **only the gid for an image whose
`User` names a bare uid**: an explicit `uid:gid` is taken verbatim, and an image
with no `USER` is `0:0` under either policy. It is not a security control and
mitigates nothing, in particular not `setuid`. The hop is pinned by
`create_image_config_policy_test.go` and `spec_user_gid_test.go`; under
`-backend=fake` the spec reaches `fake.Agent.Provision`, which records it and
does nothing with it.

The image map's targets are placeholders. The seven managed names (`universal`,
`node:22`, `node:24`, `node:26`, `python:3.14`, `ubuntu`, `arch`) are Vercel's;
the OCI references they point at are stand-ins (`alpine:3.20`, `ubuntu:24.04`,
…) that contain none of the tooling Vercel's base images ship. `arch` maps to
`REFUSE:arm64`; any `REFUSE:<arch>` entry is refused on any host, and the
`400 unsupported_image_arch` error names the real host architecture
(`runtime.GOARCH`). The table says this about itself (`imagemap.json`).

The session `region` and `cwd` are defaults, not observations.
`defaultRegion = "iad1"` and `defaultCwd = kernel.DefaultWorkingDir`
(`/vercel/sandbox`) are constants in the handlers. Neither is read from Vercel or
from the guest, and they rest on different grounds. `region` is the SDK's own
documented default (`DEFAULT_SANDBOX_REGION = "iad1"`, described on the create
parameter as "The region to create the sandbox in. Defaults to `iad1`"), chosen
because a client that omits `region` expects `iad1` and this backend answers it.
`cwd` is this backend's choice: `/vercel/sandbox` is the SDK's documented *write*
default ("Defaults to writing to /vercel/sandbox unless an absolute path is
specified") and the value on the `cwd` accessor, which makes it a defensible
value for a session field, but nothing observes it. The conformance capture
cannot corroborate either: its responses were served from this project's own
stub, not by Vercel (answered on `127.0.0.1:3999`), so it pins the SDK's request
and parse shapes and never Vercel's response values. FINDINGS.md records that
provenance but does not draw this line itself.

### The 500 ms exit drain

The 500 ms exit drain can truncate a burst. kata-containers 4.4.0 drains a
process's pipes for at most 500 ms after exit and then reports EOF. A process
that writes more than the drain window can therefore have its tail truncated.
Unverified against a real guest.

## Testing environment caveats

`mknod` is `EPERM` on this host (SELinux Enforcing, no `CAP_MKNOD`, inside
`unshare -r` or not), so no test creates a real device node.
`TestIngestRefusesCharDevice` therefore exercises the production decision
function `sanitiseEntry` directly with the mode `Lstat` reports for a char and a
block device, and `TestIngestRefusesCharDeviceThroughTheBuild` injects the
refusal through the `store.strip` seam to pin build's failure path. Both the
unlink before the error and "a real node is refused in a real image" are
**code-path-verified only**, reported as a coverage gap rather than claimed as
tested.

The user-namespace requirement is real, and `go test ./...` alone does not cover
it: the artifact tests need to `chown` to arbitrary uids to preserve layer
ownership, so outside a user namespace they **skip** rather than fail (the test
support code tells you to run `unshare -r go test ./...`). A green
`go test ./...` on a host without that privilege is therefore a subset, not the
whole suite. `make test` is plain `go test -count=1 ./...`; `make test-userns` is
the wrapper that runs it inside `unshare -r`, and it fails rather than silently
skipping when `unshare` is missing. On this host `unshare -r` maps only uid 0
(`uid_map` is `0 1000 1`), so `os.Chown` to the jailer's 1000:1000 fails with
EINVAL: the boot config tests probe that in `allowStagingChownInUserNS` and fall
back to the `Config.Chown` seam, while ownership stays asserted by
`stage_chown_test.go`. The snapshot cleanup test injects its cleanup refusal
through `snapshots.CreateWithCleanup` instead of chmodding a directory to 0555,
which does not block removal for uid 0 (`CAP_DAC_OVERRIDE`). `make cover`
enforces the aggregate statement-coverage floor (82.0%; measured 82.3%) over
production packages with `-coverpkg`, excluding generated kata protocols from the
denominator; `aiboxd dev check` runs `fmt vet test test-demo check-protos
layout-guard cover`, and `make check-full` runs those plus `race` and
`test-userns`.

Architecture coverage is split: the asset fetch, install and default-path unit
tests derive both the amd64 and arm64 plans, per-architecture pins and release
spellings, and they run on the amd64 host. Real arm64 boot, packaging metadata
and arm64 CI are not exercised here and remain follow-ups.

The hand-rolled alternative was **considered and not taken**, and the reason is
a trade, not a proven outcome: no prototype exists and none was measured, so
nothing is claimed about how it would have performed. What is claimed is the
failure mode avoided: roughly 500 lines of framing and codec whose bug is a
wrong field number silently mis-encoding guest configuration. That decision is
recorded in the sandbox dependency tests.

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
returns, so it is the order that executed, not a comment, which is why it gained
`artifact.Writable` when the clone became its own step.

The daemon's own help is the manual page: `aiboxd help`, `aiboxd <command> -h`.
Each is rendered from the same flag registrations the binary parses, so an option
cannot be documented without existing.

The wire contract is proven against `@vercel/sandbox` `5.4.1`, the version the
lockfile installs and the one every capture in `conformance/` records.
`conformance/package.json` pins the exact `"5.4.1"` (not a caret range); later
releases may drift and have not been validated. `aiboxd sdk latest` reports the
pin, the lockfile version and the registry's latest side by side so the drift is
visible rather than discovered.
