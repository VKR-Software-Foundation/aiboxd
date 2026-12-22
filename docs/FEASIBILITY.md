# FEASIBILITY — self-hosted AI-SDK-compatible agent sandbox

Research document. Every non-obvious claim below carries a primary source.
Claims are labelled `verified` where checked against the source named, `unverified`
where they were not. §16.9–§16.10 are measurements from a demo that was built and
run on real hardware, and are labelled accordingly.

> **Reading note.** §1–§14 describe an earlier architecture; §15 records the
> decisions that superseded it — most importantly, that containerd is no
> longer the lifecycle substrate. Where §1–§14 conflict with §15, **§15 is
> current**. §16 is the consolidated schema that follows from those decisions.
> §16.9 records what the demo measured; §16.10 records what it did not
> exercise, and no claim elsewhere should be read as resting on those
> untested areas. Where an earlier statement is contradicted by a §16.9
> measurement, a marker at that statement names §16.9 and says what changed.

---

## 1. Subject

The proposed system is a self-hosted agent sandbox that presents itself to the
Vercel AI SDK as a network sandbox, backed by a proprietary control plane written
over containerd's client API (not CRI), with each sandbox running as a Firecracker
microVM on a single host. The host-side lifecycle — containerd shim v2 — is ours
to write; the guest-side half of Kata Containers (the Rust `kata-agent`, the
`agent.proto` contract, `osbuilder`, and the guest kernel packaging) is reused
unmodified. The product surface is `createBashTool()` from `@ai-sdk/tool-bash`,
whose model emits `{command}` and receives `{stdout, stderr, exitCode}`; our
adapter is what turns that into a VM.

## 2. Verdict

`FEASIBLE` — the basis is demonstration, not argument. The verdict here was
`FEASIBLE WITH CORRECTIONS`, carrying four load-bearing corrections. Two are now
moot, one is resolved upstream, and the fourth is settled scope, so the label no
longer describes the body. What remains is not a feasibility question.

**The core sandboxing is proven, not projected.** `demo/jailer-net/run.sh` returns
`ALL CHECKS PASSED` in a single run: jailer confinement, guest boot at a 256 MiB
floor, two virtio-blk drives (read-only EROFS rootfs on `vda`, read-write artifact
on `vdb` — the `drives` block in `demo/jailer-net/run.sh`), guest networking in both directions,
and exec through `kata-agent`. §16.9 is the measured record; each row says how its
number was obtained.

**The wire contract is proven against the vendor's own client.** `make conformance`
(`Makefile:138-186`) builds the daemon, starts it, and drives the real, unmodified
`@vercel/sandbox@5.4.0` against it. Eight steps are attempted, each asserted by
the SDK's own zod validators rather than by a transcribed schema: create, get,
list, a streamed command with stdout and exit 0, a non-zero exit surfaced as a
number rather than a thrown error, stop, the stop/resume contract, and the
snapshot round-trip (`conformance/live.mjs:162-723`). The two later steps are the
interesting ones. After `stop`, a session route on a stopped-with-preserved
sandbox answers `410` with `error.code: "sandbox_stopped"` — the SDK's resume
signal, which `withResume` answers with `GET ?resume=true` and retries once —
so the handle resumes as a fresh VM rather than throwing; a stale session id is
the same `410` signal. The snapshot step captures, reads back, creates from, and
deletes a snapshot, asserting that the deleted id is `410 snapshot_not_found`
while the captured sandbox stays resumable (`live.mjs:227-723`). It is worth
stating because compatibility usually breaks on negative paths. §17.11 makes the
converse point: because the suite drives the vendor's unmodified client with that
client's own validators as the oracle, every release the incumbent ships is a
compatibility test the substitute did not write and cannot drift from.

**What remains is wiring the last mile, not feasibility.** The default backend is
still the in-memory doubles (`aiboxd/internal/shared/kernel/backend.go:3-9`,
`-backend=fake`), and `make conformance` runs that one deliberately: what the gate
proves is the wire layer, and it is the only backend that runs on any host with no
root, no Firecracker and no network (`aiboxd/internal/adapters/inbound/cli/options/model/options.go:10-14`). The adapters are no
longer unwritten. `-backend=real` constructs all of them
(`aiboxd/internal/composition/wiring/open.go:20-38`, `aiboxd/internal/composition/wiring/real.go:68-121`): the jailer + Firecracker `Runtime`
(`firecracker.New`, `aiboxd/internal/adapters/outbound/runtime/firecracker/firecracker.go:57-73`), the netns/TAP `Network`
(`network.New`, `aiboxd/internal/adapters/outbound/network/network.go:148`), the OCI `ArtifactStore`
(`artifacts.New`, `aiboxd/internal/adapters/outbound/artifacts/store.go:137`) and the guest-agent `Agent` over
ttrpc (`kata.NewAgent`, `aiboxd/internal/adapters/outbound/runtime/kata/kata.go:19`) — with one `-vmm-uid`/`-vmm-gid` pair
passed to both the jailer and the TAP owner so they cannot drift
(`aiboxd/internal/adapters/inbound/cli/options/methods.go:26`). A missing asset fails startup rather than falling
back to the doubles (`aiboxd/internal/adapters/inbound/cli/options/assets/assets.go:18-58`), so the binary cannot report one
backend while running the other. **A microVM has now been started through
`-backend=real`, and the vendor's client drove it end to end.** A privileged run
drove this suite against a `-backend=real` daemon (`-jailer`,
`-firecracker`, `-kernel`, `-rootfs`, `-chroot-base=/var/lib/aiboxd-jail`,
`-cache-dir=/var/lib/aiboxd-cache`); the suite then had seven steps and all
returned OK: create, get, list, both command forms and stop all completed
against a booted guest. The suite now has eight steps (the explicit-snapshot
step) and passes 8/8. The
duration is the part the doubles cannot imitate — `Sandbox.create` took 4,661 ms
there, against 24 ms for the same suite on the default backend, measured in this
tree (`make conformance`; earlier gate runs measured 22 ms). The run
immediately before it failed *inside* a booted guest (`vsock handshake failed …
guest port 1024`), so the real path was demonstrably live.

**The caveat belongs beside the result, not after it.** The suite cannot, by
itself, tell a real guest from the doubles. Its two command assertions are
`echo hello` → `hello\n` (`conformance/live.mjs:198-210`) and `sh -c "exit 7"` →
`exitCode 7` (`:213-224`), which are exactly the fake's scripted outputs
(`aiboxd/internal/composition/wiring/wiring.go:223-230`, `internal/adapters/outbound/fake/stream.go`) — because one
suite had to pass against both. Running `make conformance` on the doubles here
prints the same OK lines for the steps it had then, `got … want …` text
included. What makes the
privileged run a real one is independent of those assertions: the 4.7 s boot
against 24 ms, a backend that cannot fall back (`aiboxd/internal/adapters/inbound/cli/options/assets/assets.go:18-58`), and a
streaming port that under `real` is the guest agent rather than the script
(`aiboxd/internal/adapters/inbound/cli/backend/wiring_deps.go:56-63`, `aiboxd/internal/composition/wiring/wiring.go:99-115`; `SelectStream` at `aiboxd/internal/composition/wiring/wiring.go:202-210`) — so the command
answers did not come from the script. That gap is why a second suite exists:
`conformance/guest.mjs`, run by `make conformance-guest` (`Makefile:207-217`),
which requires `AIBOXD_URL` and never starts or builds a server — so it can
only be pointed at a `-backend=real` daemon.

**Guest identity is now established by that suite, and it is the primary
evidence.** A run on 2026-12-17 of `make conformance-guest` against a
`-backend=real` daemon returned OK at every step — 10/10, for the suite as it
then stood. That day both suites passed against `-backend=real` —
`make conformance` 7/7 and `make conformance-guest` 10/10 — after four
artifact-root and network-name fixes. The suites have since grown: `make
conformance` is 8/8 (the explicit-snapshot step) and `make conformance-guest`
is 32/32 (the stop/resume and snapshot round-trips), both passing against
`-backend=real`; `aiboxd/cmd/resume-spike` also printed `PASS
marker-persisted boot-id-changed exec-ok` (see `conformance/FINDINGS.md`
§8.3–§8.4). The guest suite's `Sandbox.create` took
4,492 ms on a cold image and 2,861 ms warm; the 24 ms figure above is the
conformance suite's on the doubles, not this one's. It needs no model and no
provider key, so it is deterministic and re-runnable: a gate rather than an
anecdote. Its original five assertions each go through the SDK's ordinary
`Sandbox.runCommand`, and each is about what the guest said:

- **`uname -sr` returns exactly `Linux 6.18.62`** — two fields, sysname and
  release, parsed apart (`conformance/guest.mjs:48-53,161-181`). It rests on the
  kernel the daemon boots: `-kernel` defaults to
  `assets/kata/root/opt/kata/share/kata-containers/vmlinux.container` →
  `vmlinux-6.18.62-211`, and `aiboxd/internal/adapters/outbound/runtime/firecracker/boot/config/config.go:65-66` renders no kernel-release boot arg, so
  `UTS_RELEASE` is the image's own `6.18.62` — the `-211` is Kata's packaging
  suffix, not part of the version. The value was measured on a real guest rather
  than inferred from the asset name. A double answering `hello\n` parses to one
  field, so the field count separates the two, and the release is compared
  exactly rather than by prefix.
- **`uname -a` names a guest kernel** — non-empty, and free of the `microsoft`
  and `wsl` markers a host kernel reached from a container would carry
  (`guest.mjs:58,184-196`). This is the weakest of the five: it excludes one
  failure mode rather than proving a guest. The nodename it prints is the
  sandbox name (the id reaching the guest as its hostname,
  `aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_sandbox.go:39`), printed and never asserted (`guest.mjs:44`).
- **`echo <per-run token>` returns that token** (`guest.mjs:64,199-208`). The
  token is generated per run and carried in both `cmd` and `args` of that one
  command, never expanded by a shell, so nothing in the request holds a copy a
  double could read back; only a process really exec'd with that argv can print
  it.
- **A token written to `/aiboxd-writable-probe` in one exec is read back in a
  second, separate exec** (`guest.mjs:230-268`). That is the whole claim: a file
  written by one command is visible to the next, within one sandbox.
- **Two sandboxes report different `boot_id`s**, each a UUID
  (`guest.mjs:283-312`). `boot_id` is minted per kernel boot, so a repeated value
  would mean one boot served both sandboxes.

The fourth assertion is deliberately no stronger than cross-exec visibility, and
the reason is a ruling worth recording: **do not assert an attribution we do not
manage.** The step originally also ran `df -P /` and required `/` to be a `/dev/`
block device. That half was **removed, not fixed**: `aiboxd` supplies an ext4
built from the image and passes it as `vdb`, but what the guest mounts it as is
Kata's storage layout, not a aiboxd property, and a gate on it would fire for a
reason that is not a aiboxd defect (`guest.mjs:219-226`). The suite therefore
says nothing about the device, the filesystem type, tmpfs against disk, or
whether the bytes reached the disk rather than a cache. A reader looking for a
disk-attribution check will not find one, and its absence is the decision, not an
omission.

The `boot_id` assertion carries a second finding: **both sandboxes were created in
one daemon run and their `boot_id`s differ** — `b57c5975-…` for sandbox A against
`6422f28f-…` for sandbox B — so the daemon mints a separate microVM per sandbox
rather than reusing one.

Later steps extend the same suite to stop/resume and explicit snapshots (32
assertions in total): step 5 stops a sandbox and asserts that the auto-resumed
sandbox keeps the marker byte-identical, reports a changed `boot_id` and still
has `/etc/resolv.conf`; step 6 captures a snapshot, creates a new sandbox from
it, checks the marker on the copy with a different `boot_id`, and deletes the
snapshot while both the captured sandbox and the copy still run. See
`conformance/FINDINGS.md` §8.3.

**An AI SDK agent performed a multi-step file-write task inside a real microVM,
verified by the guest's own `cat` — and the write landed through `fs/write`.**
This is a separate claim from guest identity above, and not a weaker one: it
needs a model, a real guest and commands that change the guest's filesystem, and
it cannot be satisfied by the doubles. A run on 2026-12-18 of `make agent-demo`
under `-backend=real` (token-authenticated, `AIBOXD_AUTH_TOKEN`) used the `lorem`
scenario — the default. A real model (`DeepSeek-V4.1-Flash-1214`), driven through
an OpenAI-compatible endpoint, was given `generateText`, three tools
(`run_in_sandbox`, `write_file`, `read_file`) and one stated outcome: create
`/vercel/sandbox/notes/README.md` holding lorem ipsum text. It ran 4 steps
(`finishReason: stop`) in sandbox `sb-6`: it called `write_file` first — the
write landed and created the missing parent `/vercel/sandbox/notes` itself —
then ran `ls -l` (`-rw-r--r-- 1 root root 441`), `cat` (7 lines matching what was
written) and `wc -l -w -c` (`7 67 441`) from the guest. `read_file` was offered
and not used.

The guest filesystem had to be changed and the model did it without a separate
`mkdir`: `fileWriteCommands` runs `mkdir -p` before staging
(`aiboxd/internal/domain/guestfs/write_argv.go:237,272-274`), which is what the
route's current `Exec` delivery does. The older 2026-12-17 run of the same
scenario (8 steps, `finishReason: tool-calls`, 835 bytes) is a dated historical
measurement from the deleted `CopyFile` route: the model's checks (`ls`, `wc`,
`test -e`, `find`) failed because the directory did not exist, while the
CopyFile-era write went to the guest shared dir (invisible at the container
path). It is superseded by the 2026-12-18 run above.

The evidence is not the model's prose. After the loop ended, the harness issued
its own `sandbox.runCommand({cmd: "cat", args: [TARGET_PATH]})`, printed the
guest's output and `exitCode: 0`, and compared those bytes with the content the
write tool had been handed (`demo/agent-loop/main.mjs:740-765`; comparison at
`:747-755`, VERIFIED line at `:757-759`). A model that claims success and wrote
nothing fails there, which is why the check runs after the model is done. The run cannot be the fake backend's: the fake answers `501`
for `fs/write` — the handler exists but `SetFileSystem` is wired only under
`-backend=real` (`aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:95,140-142`, `aiboxd/internal/composition/wiring/wiring.go:158-163`) — so no file could have been
written, let alone read back, against the doubles. The model's own report is a
separate thing and proves nothing; the verification was the harness's `cat`.

**The direct `fs/write` gate: `make conformance-fs`, 13/13 OK (2026-12-18).**
`conformance/fs-write.mjs` drives the real SDK's `Sandbox.fs.writeFile`,
`fs.readFile` and `fs.mkdir` against `-backend=real` and checks the results two
ways: `fs.readFile`'s returned string/Buffer is compared in-process against the
expected content/md5, while guest `Sandbox.runCommand` checks the on-disk file
(`cat`, `md5sum`, `wc -c`, `test -d`). Against sandbox
`fs-proof-1797633642742-m7ee` it passed 13/13: a 1040-byte `fs.writeFile` matched
the guest's `md5sum` (`cae3ea1c76c775d415572970b4043e23`) and `wc -c` (`1040`);
`fs.readFile` ("utf8")
returned 1040 chars; `fs.mkdir` created a nested directory the guest saw with
`test -d` (exit 0); and a 200,000-byte `fs.writeFile` (3 chunks) matched the
guest's `md5sum` (`6b97b51c82a3b6527cf89ebb6f420651`) and `wc -c` (`200000`),
with `fs.readFile` (Buffer) round-tripping the same bytes. The 200,000-byte write
is larger than one Exec argv chunk (`guestfs.PayloadMax` = 98,031 bytes,
`aiboxd/internal/domain/guestfs/write_argv.go:143`), so it exercised the chunked staging under `/tmp` plus the
single `mv -f` rename into place for target `/vercel/sandbox/big.bin` in that
guest image. On that image (`vercel/sandbox/universal:latest`, guest Alpine
3.20.10) the rootfs is one ext4 filesystem on `/dev/vdb`, shared by `/tmp`,
`/vercel/sandbox` and every normal container path (`/home`, `/root`, `/var`,
`/etc`, `/usr`, `/opt`, `/run`, ...), so the `/tmp` staging → `mv -f` rename is
same-mount for those paths (measured 2026-12-19); the only separate mounts are
the pseudo/tmpfs ones (`/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm`,
`/dev/mqueue`), and a target on one of those (e.g. `/dev/shm`) would be
cross-device from `/tmp` and is not covered. That is scoped to the measured
image and layout, not every possible mount or path.

**A defect the 2026-12-17 run exposed, and the anti-pattern that hid it.** `fs/write`
composed the guest path as `/run/kata-containers/rootfs/…`, the container's
rootfs mount (`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_container.go:13`). kata-agent 4.4.0 does not accept that:
`CopyFile` may only write below `KATA_GUEST_SHARE_DIR`
(`/run/kata-containers/shared/containers/`, `rpc.rs:136`), it strips exactly
that prefix (`rpc.rs:2334-2345`) and resolves everything after it
container-relative, so every write failed with `prefix not found` before a byte
was written. The path was then composed from the shared dir
(`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_guest_paths.go:1-74`), which turned a guaranteed failure
into a write that succeeded **in the guest** — and nowhere the container could
see. The reason it went unnoticed is worth stating plainly: the unit test
`fswrite_payload_test.go` asserted the **rootfs-prefixed** path — it encoded the
implementation's assumption rather than the agent's contract, so the suite
stayed green while the route was 100% dead on a real guest. Those assertions
were later replaced with assertions on the `ExecProcess` the adapter actually
sends (`aiboxd/internal/adapters/inbound/daemon/tests/fswrite_payload_test.go:81,296,412`).
A test that restates the code is not a test of the contract.

**The deleted `CopyFile` mechanism did not deliver into the container.** It could
*look* like it did: the write was accepted, and the bytes landed at the guest's
`/run/kata-containers/shared/containers/…`. But the container's `/run` is a
different path object, so a file written there was not visible inside the
container at the path the caller asked for. The fix described above did not
change that — it made the failure *quieter*, which was worse.

The path that defect took: `fs/write` → one kata `CopyFile`
per tar entry → the guest's
`/run/kata-containers/shared/containers/…`. The container's `/run` is a
different path object. The container spec mounts only `/proc`, `/sys`, `/dev`,
`/dev/pts`, `/dev/shm` and `/dev/mqueue`
(`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_spec.go:94`), and the
`CreateContainerRequest.SharedMounts` field that would carry the shared dir into
the container is never assigned anywhere in the repo — it exists only in the
generated bindings (`aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc/agent.pb.go:51`). So a file written
that way was not visible at the requested path inside the container.

That mechanism is now **deleted, and the route delivers by `Exec` inside the
container**. `fs/write` calls `deliverFiles`, which runs every install through
`command.ExecAgent.Exec` — the same mechanism `fs/read` and `fs/mkdir` use
(`aiboxd/internal/adapters/inbound/daemon/handlers/fs.go:135-163`, `aiboxd/internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:183-203`) — so the three
routes now agree about where a file lives. The `FileWriter` port, its
`WriteFiles` builder and the kata `CopyFile` adapter method are removed; what
remains of that history is the constraint file `kata/payload/payload_guest_paths.go`, which is
comment-only and documents why `CopyFile` cannot serve this route.

**The delivery path is chunked, not single-threshold.** The old text here said
that anything over the bound is answered as a typed `400`. That was the whole
truth before the `Exec` reroute; on the rerouted path it is now three bands,
because one `Exec` message cannot carry 64 MiB while one *entry* is still
admitted to 64 MiB. What bounds one message is NOT the ttrpc frame: it is
`MAX_ARG_STRLEN`, the kernel's per-argument limit of 32 pages = 131,072 bytes
including the NUL (`aiboxd/internal/domain/guestfs/write_argv.go:47-55`). Each chunk travels as one
single-quoted `Args` element, so that limit — not the 4 MiB frame — is what a
payload is sized against:

1. **Up to one payload chunk** — `guestfs.PayloadMax` = 98,031 bytes (95.7 KiB),
   computed as `(maxArgStrLen − 1 − writeAppendOverhead) / 4 × 3`
   (`aiboxd/internal/domain/guestfs/write_argv.go:143`): the kernel limit, less the NUL and the non-payload
   part of the append statement (the `printf %s '' | base64 -d >> ''` wrapper
   plus the worst-case quoted staging path, `aiboxd/internal/domain/guestfs/write_argv.go:81-99`), divided down at base64's
   4/3 expansion. Delivered in a single `printf … | base64 -d` exec (`aiboxd/internal/domain/guestfs/write_argv.go:281-283`).
2. **Larger than one chunk, up to 64 MiB** — delivered by
   `guestfs.ChunkCount(size)` = `ceil(size / guestfs.PayloadMax)` appends
   (`aiboxd/internal/domain/guestfs/write_argv.go:145-153`; 685 appends at the 64 MiB maximum), preceded by
   `mkdir -p` plus a truncating `: > <staging>` and followed by
   `chmod` + `mv -f <staging> <target>` (`aiboxd/internal/domain/guestfs/write_argv.go:286-288`). All chunks land in a
   staging file under `/tmp` (`aiboxd/internal/domain/guestfs/write_argv.go:36-39,155-171`); the target is created only by the
   final rename, so it never exists partially, and an interrupted delivery can
   leave bytes only at the staging path (`aiboxd/internal/domain/guestfs/write_argv.go:193-202`).
3. **Over 64 MiB** — `guestfs.MaxEntry`, refused as a typed `400`
   (`aiboxd/internal/domain/guestfs/limits.go:37-42`, `aiboxd/internal/domain/guestfs/write_argv.go:259-262`). This is now the only
   size refusal left on the delivery path; the payload bound chunks rather than
   rejects. The 256 MiB total bound is unchanged and is still enforced while
   decompressing, not during delivery (`aiboxd/internal/domain/guestfs/write_decode.go:29,38`, `ReadTarGz`).

The safety of band 2 rests on that last step being a *rename within one mount*.
The code asserts `/tmp` is inside the container's own filesystem and therefore
same-mount (`aiboxd/internal/domain/guestfs/write_argv.go:36-39,163-165`). On the live guest image measured 2026-12-19
(`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) that holds for the
normal container paths: the rootfs is one ext4 filesystem on `/dev/vdb`, and
`/tmp` shares it with `/vercel/sandbox` and `/home`, `/root`, `/var`, `/etc`,
`/usr`, `/opt`, `/run`, so the `/tmp` staging → `mv -f` rename is same-mount
there (the 2026-12-18 `make conformance-fs` 3-chunk write to
`/vercel/sandbox/big.bin` matched the guest md5). The guest's only other mounts
are the pseudo/tmpfs ones (`/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm`,
`/dev/mqueue`); a target on one of those (e.g. `/dev/shm`) would be cross-device
from `/tmp` and is not covered by that measurement. Treat target-safety as
conditional on that rename for any layout not measured, not as a general claim.

Entry paths are bounded too: `ReadTarGz` refuses any entry whose resolved guest
path is `writePathMax` bytes or more, answering a typed `400`
(`aiboxd/internal/domain/guestfs/write_decode.go:62-65`), and `FileWriteCommands`
re-checks the same bound (`aiboxd/internal/domain/guestfs/write_argv.go:238-241`).
The append statement carries a fixed-length SHA-256 staging name (`ChunkTmp`), not
the entry path (`aiboxd/internal/domain/guestfs/write_argv.go:63-73`), so the
staging path cannot grow with the entry name.

The delivery mechanism is guest-verified for the paths `make conformance-fs`
exercises (2026-12-18, 13/13): the 1040-byte write, the 200,000-byte 3-chunk
write with staging under `/tmp` + `mv -f`, `fs.readFile` (text and Buffer) and
`fs.mkdir` (recursive), each checked by the guest's own commands. The same-mount
basis for the rename is the measured layout of that image (2026-12-19: one ext4
rootfs on `/dev/vdb` shared by `/tmp`, `/vercel/sandbox` and every normal
container path; the only separate mounts are the pseudo/tmpfs ones `/proc`,
`/sys`, `/dev`, `/dev/pts`, `/dev/shm`, `/dev/mqueue`, and a target on one of
those e.g. `/dev/shm` would be cross-device and is not covered); it is not
claimed beyond the measured image and layout.

**What the agent-demo file represents (2026-12-18).** The 4-step `lorem` run
wrote 441 bytes to `/vercel/sandbox/notes/README.md` with `write_file` first,
without a separate `mkdir`; the missing parent was created by `fs/write`'s
`mkdir -p` before staging. The guest's `ls -l`, `cat` and `wc -l -w -c`
(`7 67 441`) confirmed the file, and the harness's post-loop `cat` returned
`exitCode: 0`. This is consistent with `make conformance-fs`'s direct
measurement of `fs/write`'s delivery. The older 2026-12-17 8-step / 835-byte run
is superseded history.

The code is tested at unit and configuration level, and now exercised end to end
against a real microVM for create, get, list, command, stop, and the three
filesystem routes — `make conformance-fs` 13/13 on 2026-12-18 (1040-byte and
200,000-byte 3-chunk `fs/write`, `fs/read` text and Buffer, recursive
`fs/mkdir`), alongside `make conformance-guest` 32/32 and `make agent-demo`
(4 steps). `fs/read` and `fs/mkdir` are implemented and bound in the route table
(`aiboxd/internal/adapters/inbound/daemon/router_routes.go:116,120`) and served by
`internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go` — mkdir runs `mkdir -p` (`aiboxd/internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:77-105`), read runs
`test -f` then `cat` (`aiboxd/internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:113-155`), answering `application/octet-stream` and a
404 for a missing file. They are wired only for `-backend=real`
(`aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:95,140-142`; `aiboxd/internal/composition/wiring/wiring.go:158-163` returns nil
otherwise), so they answer a typed `501` under `-backend=fake` alone. Two of
the four areas in §16.10 remain unverified (interactive stdio/backpressure and
sparse files); snapshot resume and stop/resume are verified on a real guest by
`make conformance-guest` (32/32) and the `aiboxd/cmd/resume-spike` harness
(PASS); the fourth — the writable layer's storage attribution — is verified only
at the level of cross-exec visibility (a write is readable by the next exec, and
where the bytes live is not asserted), and every operation none of these runs
issues is still unexercised.

**The residual unknowns are the four in §16.10** — interactive stdio and
backpressure, sparse files, snapshot resume, and the writable layer's storage
attribution. The first two remain unverified; snapshot resume and stop/resume
are verified by the real-guest suite and the resume spike (§16.10,
`conformance/FINDINGS.md` §8.3–§8.4); the fourth is verified only as far as the
contract goes (a write survives into the next exec), with the guest's layout
left to Kata and deliberately not asserted. None is promoted to a risk to this
verdict.

**The guest half is unchanged.** It is stable shared Rust code with an independent
build toolchain (§5), and keeping it is cheaper than voiding it: the guest agent is
the least differentiated and most expensive part of the system (§14.7).

The four corrections, and what each is now:

| Correction | Status now | Authority |
|---|---|---|
| **C1** — runtime name `io.containerd.kata.v2` | moot — containerd is out of the lifecycle path, so there is no shim and no runtime class to name | §15 |
| **C2** — implement `HarnessV1NetworkSandboxSession` | moot as a correction — the daemon serves the vendor's HTTP contract, and that contract, not the AI SDK interface, is what is proven | §15, `conformance/live.mjs` |
| **C3** — `@vercel/sandbox ^3.9.0` has no `baseUrl` | resolved upstream — v5.4.0 ships `baseUrl` and `VERCEL_SANDBOX_API_URL`, and the seam was exercised against a local server | §17.4, `conformance/README.md:158` |
| **C4** — pause/resume is not a containerd primitive | stands, and is now scope rather than a correction — resume is not an operation the backend has, and memory snapshots are out of scope | §4 (C4), §15 |

## 3. Architecture overview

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

Caption: `kata-agent` (Rust), the OCI runtime spec it applies, and the kernel and
rootfs built by `osbuilder` are the reused Kata half. Ours are the control plane and
the three host services above — artifacts, network, VMM lifecycle. Deliberately
absent: no containerd daemon, no shim, no `TaskService`, no CRI, no Kubernetes
(§15; the absence list is §16.1). The jailer is in the path, not optional — §16.9's
marker records that the §16.1 sketch drawn without it was superseded by the measured
run. §16 is the detailed schema: §16.1 components, §16.2 create, §16.3 exec, §16.4
stop and resume; this section is the overview.

## 4. Four corrections to the design as originally written

### C1 — Runtime class name does not select Firecracker

**Plan says:** the runtime class is `io.containerd.kata-fc.v2`.

**Actually true:** containerd derives the shim binary name from the runtime name
by replacing `.` with `-`, taking the last two components, and prepending
`containerd-shim-`. So `io.containerd.kata-fc.v2` resolves to
`containerd-shim-kata-fc-v2`, which stock installs provide only as a wrapper
script that delegates to `containerd-shim-kata-v2`. Firecracker is selected by
kata configuration (`KATA_CONF_FILE` pointing at `configuration-fc.toml`), not by
the runtime name. The stock name is `io.containerd.kata.v2`. `verified` against
containerd `docs/runtime-v2.md` and kata
`docs/how-to/how-to-use-kata-containers-with-firecracker.md`.

Sources: <https://github.com/containerd/containerd/blob/main/docs/runtime-v2.md>,
<https://github.com/kata-containers/kata-containers/blob/main/docs/how-to/how-to-use-kata-containers-with-firecracker.md>

**Consequence:** a plan built on `io.containerd.kata-fc.v2` silently depends on a
distro wrapper script and on a kata config file being installed at the path the
wrapper assumes. Neither is part of our contract, and the wrapper delegates to the
Go shim we are replacing.

**Fix:** own the name. Our shim installs as `containerd-shim-<ours>-v2` and we
register our own runtime name; there is no wrapper indirection and no reliance on
kata's config-file discovery.

*Superseded by §15: containerd is dropped from the lifecycle path, so there is no shim and no runtime class to name — see §15 for the reasoning.*

### C2 — The AI SDK interface does not exist as named

**Plan says:** implement `HarnessV1SandboxProvider`, and expose an `executeCode`
builtin.

**Actually true:** there is no exported `HarnessV1SandboxProvider`;
`packages/harness/src/v1/harness-v1-sandbox-provider.ts` returns 404. The real
extension point is the `HarnessV1NetworkSandboxSession` interface, together with
`HarnessV1SandboxTemplate` and the create/resume option types, described in
`architecture/sandbox-abstraction.md`. There is also no `executeCode` builtin: the
documented UX is `createBashTool()` from `@ai-sdk/tool-bash`, wired through
`experimental_sandbox`; the model emits `{command}` and receives
`{stdout, stderr, exitCode}`. `verified` — GitHub API listing of
`packages/harness/src/v1` contains no such file, and earlier work
independently confirmed the absence.

Sources: <https://raw.githubusercontent.com/vercel/ai/main/architecture/sandbox-abstraction.md>,
<https://ai-sdk.dev/docs/ai-sdk-core/tools>

**Consequence:** code written against a `HarnessV1SandboxProvider` type does not
compile, and a plan that budgets for an `executeCode` builtin budgets for a
component nobody has to build.

**Fix:** implement `HarnessV1NetworkSandboxSession` (plus the template and
create/resume option types). Treat `createBashTool()` as the only tool surface for
v1.

*Superseded by §15: the daemon serves the vendor's HTTP contract, not an AI SDK provider interface, and that contract is what is proven — see §15 for the reasoning.*

### C3 — Endpoint override is blocked by a version pin

**Plan says:** point the existing Vercel sandbox provider at our host via a base
URL.

**Actually true:** `@ai-sdk/sandbox-vercel@1.0.213` depends on
`@vercel/sandbox: ^3.9.0`. `baseUrl` / `VERCEL_SANDBOX_API_URL` landed in
`@vercel/sandbox` 5.4.0 (commit `634b15d`, 2026-12-14). In v3, `WithFetchOptions`
exposes only `{fetch?}` — there is no base-URL knob to set. `verified` against the
npm registry metadata for `@ai-sdk/sandbox-vercel` and the commit metadata for
`634b15d`.

Sources: <https://registry.npmjs.org/@ai-sdk%2Fsandbox-vercel>,
<https://api.github.com/repos/vercel/sandbox/commits/634b15d>

**Consequence:** option (a) or (b) below requires emulating the Vercel control
plane's HTTP surface exactly; there is no supported "point it elsewhere" flag in
the version actually installed.

**Three options, cheapest first:**

- **(a) Inject a custom `fetch`** that rewrites `https://api.vercel.com` → our
  host. No fork, no dependency override. Cheapest, but it makes our host speak the
  Vercel wire format forever.
- **(b) Override the dependency** to `^5.4.0` and set `baseUrl`. Breaks the
  declared range of `@ai-sdk/sandbox-vercel@1.0.213`; upstream may rely on v3
  behaviour we cannot see.
- **(c) Write our own `HarnessV1NetworkSandboxSession` adapter** directly over our
  REST API. Cleanest: the contract becomes explicit and ours, and no Vercel wire
  format is implied.

Control-plane HTTP surface to emulate if choosing (a) or (b): `POST /v3/sandboxes`,
`GET /v2/sandboxes/{name}`, `POST /v2/sandboxes/sessions/{id}/cmd` (ndjson
streaming), `/fs/read`, `/fs/write`, `/stop`, `/snapshot`, Bearer auth.

**Fix:** choose (c) unless time-to-demo dominates; it is also the smallest surface
to keep working.

*Superseded by §17.4: `@vercel/sandbox` v5.4.0 ships `baseUrl` and `VERCEL_SANDBOX_API_URL`, so the pin no longer blocks endpoint override — see §17.4.*

### C4 — pause/resume is not a containerd primitive for microVMs

**Plan says:** pause and resume sandboxes as the idle-cost control.

**Actually true:** `task.Pause()` freezes the shim's cgroup, not the VM. Kata's
`docs/Limitations.md` states plainly: "The runtime does not provide `checkpoint`
and `restore` commands." The agent's `PauseContainer` / `ResumeContainer` freeze
guest processes, not the VM. Real VM suspend is Firecracker snapshot/restore,
which we would own end to end. `verified` against kata `docs/Limitations.md`.

Source: <https://github.com/kata-containers/kata-containers/blob/main/docs/Limitations.md>

**Consequence:** a pause/resume acceptance criterion cannot be met by delegating
to containerd or to the agent; it either becomes a Firecracker snapshot project or
it does not ship.

**Fix:** drop pause/resume from v1 acceptance criteria. Ship stop/start; add
snapshot/restore later as an explicitly-owned feature.

*Superseded by §15: memory snapshot/restore is out of scope, not deferred — filesystem-only snapshots cover Vercel parity — see §15 for the reasoning. **Implemented:** stop preserves the writable rootfs and `Stopped → Booting` resumes it, and `POST …/sessions/{id}/snapshot` captures that rootfs as an explicit, reflink-copied snapshot; both boot a fresh VM, as this section requires. See §16.4 and `conformance/FINDINGS.md` §8.*

## 5. What the Kata guest half gives us (and what it costs)

| Component | Status | Reused by us? |
|---|---|---|
| `kata-agent` (Rust, `src/agent/`) | SHARED by both runtimes, NOT deprecated | Reused as-is |
| `agent.proto` (`src/libs/protocols/protos/agent.proto`) | Shared canonical proto, **marked `// unstable`** | Reused; churn risk |
| `osbuilder` (`tools/osbuilder/`) | Independent | Reused to build guest kernel + ext4 rootfs |
| Guest kernel (`tools/packaging/kernel`) | Independent | Reused |
| `containerd-shim-kata-v2` (Go, `src/runtime/cmd/`) | **DEPRECATED** since 4.0.0 (July 2026); no new features; removal no sooner than 5.0.0 (~Q1 2028) | Replaced by our shim |
| `configuration-fc.toml.in` (Go) | Deprecated | Replaced |
| `kata-fc` RuntimeClass | Deprecated (Go only); runtime-rs has `configuration-rs-fc.toml.in` + `firecracker` Cargo feature but ships **no** `kata-fc-runtime-rs` RuntimeClass | Not used |

The deprecation applies to the host-side Go shim only. The guest half is shared
Rust code with an independent build toolchain, and it is the half that does the
security-relevant work. Replacing the host side is therefore a *port against a
stable proto*, not a rewrite of Kata. `verified` against kata
`docs/migrating-config-go-runtime-to-runtime-rs.md`,
`docs/kata-deploy-runtimeclasses.md`, and `versions.yaml`.

The one caveat inside the reused half is `agent.proto`, which carries an
`// unstable` marker. That is a churn risk on our side of the contract, not a
correctness risk: our shim compiles against a pinned copy, and proto drift shows
up as a build break rather than a runtime surprise.

## 6. Host↔guest contract (what our shim must implement)

**Protocol: ttRPC, not gRPC**, despite `package grpc;` appearing in the proto file.
`verified` — the agent serves ttRPC; gRPC stubs generated from that proto will not
interoperate.

- Agent listens on `vsock://-1:1024` (agent default, `src/agent/src/config.rs`).
- Host connects to **CID 3** for Firecracker (`defaultGuestVSockCID = 0x3`,
  `src/runtime/virtcontainers/fc.go`).

**Required agent RPCs:** `Check` (readiness, ~30s timeout), `CreateSandbox`,
`DestroySandbox`, `CreateContainer`, `StartContainer`, `RemoveContainer`,
`ExecProcess`, `SignalProcess`, `WaitProcess`, `WriteStdin` / `ReadStdout` /
`ReadStderr`, `CloseStdin`, `TtyWinResize`, `UpdateContainer`, `StatsContainer`,
`ReseedRandomDev`, `UpdateInterface` / `UpdateRoutes`, `CopyFile`.

**Shim v2 minimum:**

- `start` subcommand: read `BootstrapParams` from stdin, write `BootstrapResult` to
  stdout (containerd 2.3+ bootstrap protocol).
- `delete` subcommand.
- Task service: `State`, `Create`, `Start`, `Delete`, `Pids`, `Kill`, `Exec`,
  `ResizePty`, `CloseIO`, `Update`, `Wait`, `Stats`, `Connect`, `Shutdown`.
- FIFO stdio relay.
- Ordered event publishing: `TaskCreate` → `TaskStart` → `TaskExit` → `TaskDelete`.

Sources: containerd `docs/runtime-v2.md`,
`api/runtime/bootstrap/v1/bootstrap.proto`.

## 7. Hidden costs the proto does not reveal

The proto describes the message set. It does not describe the work between "we
have a proto" and "a shell command returns stdout".

| Hidden cost | Why it bites |
|---|---|
| Firecracker API configuration (`/machine-config`, `/drives`, `/vsock`, `/boot-source`) | Every boot is a multi-call HTTP sequence over the FC socket; partial configuration produces a VM that starts and never answers |
| Kernel cmdline construction (`agent.server_addr=vsock://-1:1024`, `console=ttyS0`) | The agent reads its config from `/proc/cmdline`; a missing parameter means the agent binds the wrong address and `Check` times out with no diagnostic |
| Block devices passed as `grpc.Storage` with `driver="mmioblk"` | Rootfs and any extra volume must be expressed as agent storage entries, not as a mount table |
| Post-boot `Check` readiness handshake | Nothing else tells you the agent is up; boot success is not readiness |
| `ReseedRandomDev` for CRNG entropy | Without it the guest CRNG may block; this is a correctness item, not an optimisation |
| initrd-vs-image difference | initrd ⇒ agent is PID 1 and must mount cgroups, `setsid`, set hostname; ext4 image ⇒ systemd is PID 1 and launches the agent. The two paths are different code |
| OCI spec transformation (`constrainGRPCSpec`: strip hooks, rewrite SELinux, remove network/time/cgroup namespaces, empty namespace paths) | A host OCI spec cannot be forwarded as-is; the transformation is where silent breakage lives |
| OCI capability list = container capability set | `rustjail`'s `restrict_bounding_set` drops every capability the spec does not list, so a hand-written list that omits `CAP_NET_RAW` leaves `ping` unable to open `SOCK_RAW` — and the failure is silent if only stdout is captured. Use Moby's `DefaultCapabilities`. See §16.9 |

## 8. Simplification our architecture unlocks

Because we own the host side, **devmapper becomes optional**. Kata needs devmapper
only because Firecracker has no virtiofs and container images must therefore reach
the guest as block devices. If we build rootfs images with `osbuilder`
(`image_builder.sh` → ext4) and attach them directly as virtio-blk, there is no
snapshotter, no thin pool, and no image unpack path. That removes the single most
common kata-fc install failure (`verified` — kata issues #12558 and #12581).

Tradeoff, stated plainly: no arbitrary OCI images. You need a prebuilt rootfs per
language/toolchain, and "install a package at runtime" is a rebuild, not a pull. If
OCI image support is required, devmapper (or nydus) comes back and so does the
thin-pool operational burden.

*Superseded by §15: devmapper is not required — the direct pull/unpack/ext4/virtio-blk path is taken unconditionally — see §15 for the reasoning.*

## 9. Isolation: the acceptance criterion is wrong

`cat /etc/shadow` inside a microVM reads the **guest's** shadow file. It exists and
is readable as root, so the test passes trivially and proves nothing about
isolation. Replace it with tests that can actually fail:

- Host canary file (`/tmp/host-canary-<uuid>`) is unreadable from the guest.
- `/proc/1/root/tmp/host-canary` is unreadable from the guest.
- The metadata service `169.254.169.254` is unreachable from the guest. The TAP
  gateway is deliberately **not** on this list: `10.0.0.1` answers ICMP from the guest
  by design (§16.9), so requiring it unreachable would assert a network property the
  design does not have.
- Guest `ps` shows only guest processes.
- Guest sees only its own `/dev`.
- After teardown, no Firecracker process, cgroup, jail chroot, tap device, or state
  file remains.
- After `kill -9` of the control plane, the same holds after a grace period.
  Note the qualifier §10 requires: the startup sweep removes the jail directory
  and kills the VMM only when it can *prove* ownership, so for an unprovable
  live pid the criterion is "the jail remains and is logged", not "nothing
  remains". Whether a `Setsid` VMM survives the daemon's `SIGKILL` is unverified
  (§10).

**Networking:** with no CNI, `internetworking_model = "none"` creates a tap that
goes nowhere — the closest thing to a no-NIC configuration without patching kata.
With our own shim we can simply not attach a NIC at all. Consequence to state
plainly: no outbound network means no `pip install` / `npm install` inside the
sandbox unless a NIC plus an egress allowlist is added. That is a product decision,
not a bug.

*Superseded in part by §16.9: the demo now attaches a per-VM network namespace and
TAP with the host at `10.0.0.1`, and guest→host ICMP, guest→host TCP (to a listener
inside the same network namespace) and host→guest ICMP all succeed — "not attaching a
NIC" is a choice, not a constraint. The isolation
test above, "host gateway … unreachable from the guest", therefore no longer holds
as written once a NIC exists: what must stay unreachable is the host filesystem, the
host process table and the metadata service, not the TAP gateway. Beyond the gateway,
reach is a host routing and forwarding setting rather than a sandbox property: ICMP is
not forwarded, DNS was absent in the guest at the time of this measurement, and TCP to
`1.1.1.1` fails with
`ENETUNREACH` — no route past the TAP — so a package install fails in this
configuration, as a consequence of these host rules rather than of the sandbox's
design. No host rule is asserted in this tree (§16.9).*

*Superseded in code: `aiboxd` now implements that host rule set — per-sandbox
veth + `/30` + `proxy_arp` + `MASQUERADE` + `FORWARD` ACCEPTs + host route
(`aiboxd/internal/adapters/outbound/network/egress/egress.go:148-190`, `aiboxd/internal/adapters/outbound/network/egress/egress_steps.go:1-309`) — and delivers a guest
resolver: `-dns`, else `AIBOXD_DNS`, else `/etc/resolv.conf` with `127.0.0.0/8`
skipped; when `/etc/resolv.conf` yields only loopback nameservers it falls back
to `/run/systemd/resolve/resolv.conf`, and an absent, unreadable or loopback-only
fallback keeps the existing startup error while explicit loopback from `-dns`,
`AIBOXD_DNS` or the config is still refused. The list is passed to the guest as
`CreateSandboxRequest.Dns`
(`aiboxd/internal/adapters/inbound/cli/options/dns/dns.go:42-77,79-147`). The paragraph above is the
demo's measurement, not a description of `aiboxd`.*

## 10. No orphan VMs

Firecracker does not die with its parent — mainline has no `PR_SET_PDEATHSIG`, and
the jailer does not add one. Leases protect content, not running VMs, so a crashed
control plane leaks VMs until the host runs out. `verified` against the E2B and
Kodus implementations cited below, which both exist because of this.

In this tree the leak was not hypothetical. `Boot` spawns the jailer with
`SysProcAttr{Setsid: true}` (`aiboxd/internal/adapters/outbound/runtime/firecracker/boot/launch/launch.go:80`),
deliberately, so the VM does not share the daemon's session; `Repo` is in memory
(`aiboxd/internal/domain/sandbox/store/repo.go:50,70`); and shutdown stopped no sandboxes — it
cancelled the `HTTP` server and returned
(`aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:165-177`). So a daemon that died left the VMM
running and its jail directory on disk, and the next daemon started on top of
both with no record of either.

**`Pdeathsig` is not the fix and will not be.** It was considered and rejected as
insufficient: `PR_SET_PDEATHSIG` is cleared across `execve`, and the jailer
`execv`s into the VMM, so a death signal set on the jailer cannot reach the
process that actually orphans. Nothing in the design should be read as waiting for
it.

What handles the startup case today is a **startup sweep**, taken under an
exclusive lock on the chroot base, before `net.Listen`
(`aiboxd/internal/adapters/outbound/runtime/firecracker/sweep/sweep.go`, `sweep_plan.go`,
`ownership.go`; wired in `aiboxd/internal/adapters/inbound/cli/backend/sweep/startup_sweep.go`, called from
`aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:127-139`). Per jail directory under `<ChrootBase>/<exec-base>/` it
decides one of three things: **remove** (no pid file, unparsable pid, dead pid, or
a zombie — no signal in any of these); **`SIGKILL` then remove** (live pid with
ownership *proven* by all three probes in `ownership.go`); **keep** (live pid
whose ownership cannot be proven — the directory is kept and one line logged, and
no signal is sent). That last rule is what makes it safe to run as root: a pid is
signalled only when `/proc/<pid>/root/fc.json`, `/proc/<pid>/exe` and
`/proc/<pid>/root/serial.log` all prove this adapter booted this jail. A sweep
error is logged and startup continues; a lock error fails startup, so two daemons
cannot own one chroot base.

**Still open, and not answered here:** whether a `Setsid` VMM actually *survives*
a `SIGKILL` of the daemon at the kernel level is **unverified**, pending a probe.
The sweep is correct either way — it also clears dead-directory litter — so the
open question does not block it, and it must not be read as resolved.

The full requirement is still more than the startup case:

- A **journaled reconciler** is still needed for the rest — the sweep is a
  start-of-process reconciliation against `/proc` and jail directories, not a
  continuous one, and it has no journal to compare against. The case it does not
  cover is a VMM that outlives the daemon and whose jail the sweep must keep
  because ownership is unprovable.

The reconciler, when built, still has these requirements:

1. Record intent (the VM, its cgroup, its tap, its chroot, its state file) before
   boot.
2. On startup, compare `/proc` and the cgroup tree against the journal.
3. Kill orphans older than a grace period, under a machine-wide lock.
4. Clean cgroup + chroot + tap + state file, then mark the journal entry closed.

The startup sweep implements steps 2 and 4 directly against the jail tree, with
step 3's lock taken ahead of serving and its "kill" narrowed to *proven* or else
no action. What it does not implement is the journal in step 1, and therefore not
the cgroup/tap/state-file reconciliation of step 4 that depends on it: it removes
jail directories and kills the VMMs it can prove are theirs, and nothing else.

References: E2B `pkg/startupreclaim`, Kodus
`internal/isolation/firecracker/orphans.go`.

## 11. Effort

> **No effort figure in this section has a basis.** Every row below is a placeholder
> guess, not a measurement, and any total formed by summing them looks derived without
> being so. They are retained only to record what was assumed. Nothing in this project
> has been timed. Do not plan against these numbers.

| Work item | Estimate |
|---|---|
| Control plane API + auth/quotas | ~5–7d |
| Own shim v2 host lifecycle | ~10–15d (the big one) |
| vsock/ttrpc client + FIFO relay | ~3–5d |
| Rootfs build via osbuilder | ~3d |
| Reconciler | ~3d (the aiboxd startup sweep already covers the start-of-process jail/VMM case — `aiboxd/internal/adapters/outbound/runtime/firecracker/sweep/sweep.go`; this row is the journaled, cgroup/tap-aware reconciler §10 still describes) |
| Isolation test suite | ~2d |
| AI SDK adapter | ~2–3d |
| Host validation + worker script | ~2d |

No total is given. The sum of the guesses above is not an estimate of anything.
Riskiest items in order: the shim host lifecycle port, then reconciler races, then
proto churn (`// unstable`).

## 12. Open questions

- Why does runtime-rs FC compile but ship no RuntimeClass — quality gap or
  packaging gap? **open**
- What is the churn rate of the `// unstable` agent proto? **open**
- Is the jailer mandatory in production? **open, narrower** — the jailer now runs in
  the demo (`run.sh --mem 256`) as uid 1000, in its own mount namespace, with
  `/dev/kvm` and `/dev/net/tun` `mknod`'d inside the chroot, so the mechanism is
  proven on this host. Whether production *requires* it, and what it costs per VM,
  is a policy and measurement question the demo does not settle.
- ~~What is the canonical FC guest kernel config?~~ **resolved** — Kata 4.4.0 ships
  `config-6.18.62-211`, and every option the design needs is built in (`=y`, no
  modules): `VIRTIO_BLK`, `VIRTIO_VSOCKETS`, `VIRTIO_MMIO`, `EXT4_FS`, `EROFS_FS`.
  A guest booted with that kernel.
- ~~Minimum viable rootfs size vs osbuilder's ~150–200MB?~~ **resolved** — Kata
  4.4.0's guest rootfs is **97,517,568 B** as a raw EROFS partition (156 MB
  apparent / 149 MB extracted, 6,772 entries, Ubuntu 26.04). The old ~150–200 MB
  figure was an overestimate of the packed image.
- ~~Is OCI image support required? This decides devmapper.~~ **resolved** — required:
  the self-hosted target must accept arbitrary OCI images. It does **not** require
  devmapper: `pull → apply → mkfs.ext4 -d → reflink` was run end to end with no
  devmapper, no snapshotter and no containerd daemon.
- ~~Does the guest network path work at all — virtio-net over a per-VM TAP, with the
  agent configuring addressing because Firecracker provides no DHCP?~~ **resolved** —
  yes, in both directions, measured on `tap0` (`10.0.0.1/30`): guest → host ICMP 2/2
  received at 0.207 / 0.267 / 0.328 ms, host → guest ICMP 2/2 at 0.147 / 0.192 /
  0.238 ms, guest → host TCP `nc -w 2 10.0.0.1 18080` exit 0. Guest `eth0` came up
  at `10.0.0.2/30` with `UpdateInterface`/`UpdateRoutes` and the default route via
  `10.0.0.1`. See §16.9 for how each was measured.
- ~~What is the minimum guest memory?~~ **resolved** — 256 MiB booted and served:
  `kata-agent` started and answered RPCs at that size. Nothing smaller was tried, so
  256 MiB is a proven operating point, not a proven floor.

## 13. Sources

- containerd `docs/runtime-v2.md` — <https://github.com/containerd/containerd/blob/main/docs/runtime-v2.md>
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

## 14. Variant: voiding Kata entirely

### 14.1 Answer

`YES, MECHANICALLY — NO, ECONOMICALLY.` Kata can be removed while keeping
containerd: nothing in containerd requires Kata, an image, or a snapshot. But the
in-guest agent is the most expensive component in the system, and rebuilding it
costs more than porting the host shim against Kata's existing protocol. Kata's
guest half is the part that is neither deprecated nor expensive to keep.

### 14.2 What containerd actually requires (verified)

- A container is a metadata object. `client.NewContainer(ctx, id)` with zero
  options is legal; snapshot and rootfs are optional `NewContainerOpts`. Source:
  `client/container_opts.go`, `client/container.go` (pkg.go.dev).
- `WithRootFS(mounts []mount.Mount) NewTaskOpts` lets the caller override whatever
  the snapshotter computed at task-creation time. Source: `client/task_opts.go:37-42`.
- `CreateTaskRequest.rootfs` is a plain `repeated containerd.types.Mount` — the shim
  interprets it. Source: `api/runtime/task/v2/shim.proto`.
- What the shim receives depends on the snapshotter: overlayfs → an `overlay` mount
  (merged host directory); native → a `bind` mount (host directory); devmapper → a
  block device. Source: containerd `docs/runtime-v2.md` § Root Filesystems.
- `MountCapabilities { repeated string types = 1; repeated string transforms = 2; }`
  is advertised by the shim as an extension of `BootstrapResult`, and the proto
  comment states verbatim: "a VM based runtime, for example, may pass a disk image
  directly to the guest instead of having a loop device set up for it on the host."
  Source: `api/types/mount.proto`.
- **Consequence:** with our own shim, devmapper is optional. Use overlayfs/native,
  pack the directory to ext4, attach as virtio-blk. Devmapper was mandatory only
  because kata-fc demanded a block device.

### 14.3 What voiding Kata transfers to us

| Capability | Kata provides | Own agent must build | Needed in v1? |
|---|---|---|---|
| exec process | `ExecProcess` | process spawn + argv/env/cwd/uid | **yes** |
| wait / exit code | `WaitProcess` | child reaping, exit status relay | **yes** |
| stdout/stderr streaming | `ReadStdout`/`ReadStderr` | duplex framing over vsock | **yes** |
| stdin / close-stdin | `WriteStdin`/`CloseStdin` | half-close semantics | **yes** |
| signal forwarding | `SignalProcess` | kill/timeout/cancel path | **yes** (timeout/cancel) |
| tty + resize | `TtyWinResize` | pty allocation, winsize ioctl | no |
| guest cgroups | `UpdateContainer` | cgroup v2 subtree per container | no |
| guest networking | `UpdateInterface`/`UpdateRoutes` | netlink, tap inside guest | no |
| stats | `StatsContainer` | mem/cpu sampling | no |
| OOM events | agent event stream | memcg oom watcher | no |
| entropy reseed | `ReseedRandomDev` | CRNG reseed ioctl | no |
| guest clock | agent init | settimeofday from host | no |
| OCI image→rootfs | kata image path | unpack + overlay in guest | no |
| container-in-VM semantics | `CreateContainer`/`StartContainer` | mount ns, pivot_root | no |

v1 load-bearing: exec, wait/exit, stdout/stderr, stdin, signal (for timeout/cancel).
Everything else is skippable in v1.

### 14.4 Prior art: open-source guest agents that exist

| Project | Language | License | Guest-side | Adoptable standalone? |
|---|---|---|---|---|
| `e2b-dev/runtime` → `packages/envd` | Go | Apache-2.0 | in-guest daemon over vsock + HTTP, ~23.5k lines `main.go`; processes, filesystem, cgroups, port forwarding, live upgrade | no — protocol shared via `packages/shared` |
| `superradcompany/microsandbox` → `crates/agentd` | Rust | Apache-2.0 | statically built to `FROM scratch` | no — protocol in `crates/protocol` |
| `firecracker-microvm/firecracker-containerd` → `agent/` | Go | Apache-2.0 | vsock → runc, ~2k lines; **archived 2026-11-10** | no — but smallest, cleanest reference design |
| `earendil-works/gondolin` → `guest/` | Zig | Apache-2.0 | guest agent | no |
| `Vistara-Labs/hypercore` | — | — | host-side only, no guest agent | n/a |
| `n8n-io/n8n-sandbox-service` | — | — | host-side only, no guest agent | n/a |
| `weaveworks/ignite` | — | — | host-side only, no guest agent; archived | n/a |
| `firecracker-microvm/firectl` | — | — | host-side only, no guest agent; archived | n/a |

Note: the `microsandbox` GitHub org has zero public repos; the real repo is under
`superradcompany`.

All of these are **reference designs, not pluggable libraries** — each shares its
protocol definition with its own host side.

### 14.5 Ecosystem status (verified 2026-12-17)

Both `firecracker-microvm/firecracker-go-sdk` and
`firecracker-microvm/firecracker-containerd` were **archived on 2026-11-10** ("no
longer maintained"); `firectl` and `weaveworks/ignite` are archived too.

Consequence: there is no maintained open-source containerd↔Firecracker integration
other than Kata, and no maintained Go SDK for Firecracker. Drive Firecracker with a
JSON config file and `--config-file <path> --no-api`, which
skips the HTTP API entirely: the endpoints `PUT /boot-source`, `PUT /drives/{id}`,
`PUT /machine-config`, `PUT /vsock`, `PATCH /vm`, `PUT /actions` (spec at
`src/firecracker/swagger/firecracker.yaml`) are not needed. Verified against
Firecracker v1.17.0 — `--help` lists both flags, and a guest was booted with them.
What remains is writing the config struct and dialling vsock.

### 14.6 Effort comparison

These figures cover the **runtime layer only** — the guest agent and the containerd shim. They are not the project total; the control plane, reconciler, adapter, tests, and ops work in §11 are not covered here and are not quantified.

- **A — Kata guest + own shim (runtime layer):** ~10–15 days.
- **B — own agent + own shim (runtime layer):** ~16–24 days (shim ~10–15, or ~8–12 since no
  OCI-spec transformation and no ttrpc; agent ~6–9 with the firecracker-containerd
  agent as reference, ~8–12 to reach E2B/microsandbox feature parity).
- **C — no containerd, direct Firecracker:** rejected — containerd is a stated hard
  requirement, and it is the only thing providing shim supervision, GC, leases, and
  namespaces.

*Superseded by §15: containerd is dropped from the lifecycle path — see §15 for the reasoning.*

Note: B is not catastrophic; it is roughly 1.5–2× A, and it buys removal of the
`// unstable` proto dependency.

Scope note: the shim line item is already inside §11's option-A estimate. Choosing A or B changes that line item and the agent line item only; no total is restated, because §11's figures have no basis.

### 14.7 Recommendation

Keep **A** for v1. Record **B** as the documented escape hatch, to be taken if (i)
the `// unstable` `agent.proto` churns in the exec/stdio/wait subset, (ii) the kata
rootfs build chain becomes a blocker, or (iii) a dependency-free guest becomes an
audit or licensing requirement. Do not build B speculatively — the guest agent is
the least differentiated and most expensive part of the system.

### 14.8 What would flip the decision

- Proto churn in the load-bearing subset (exec/stdio/wait) — a build break that is
  not a one-line pin bump.
- A need for protocol features kata lacks.
- An audit requirement to carry zero kata code.
- Evidence that porting the shim against kata's proto exceeds ~20 days in practice.

---

## 15. Decision record — what later research changed

This section supersedes specific claims made earlier in this document. The superseded
text is left in place, with a one-line marker beneath each occurrence, so the reasoning
trail that produced it survives the correction. Where a row below and an earlier
section disagree, this section wins. Nothing here is new measurement: every figure and
quotation is carried forward from earlier work.

| Decision | Was | Now | Why |
|---|---|---|---|
| containerd | Hard requirement, justified by Vercel SDK parity and OCI image support | **Dropped from the lifecycle path.** Retained at most as an ingestion library, or replaced by `go-containerregistry` | (a) Vercel's own explainer states "Vercel manages this infrastructure through an implementation independent of Kata", and Vercel's runtime does not use containerd. (b) containerd's unique contribution reduces to refcounted GC/leases and pull robustness — manifest/digest/platform resolution, registry auth and layer extraction are available as a Go library. (c) The shim is the largest single work item and exists only because containerd defines `TaskService` with its 16 methods, the bootstrap protocol, the shim-manager handshake and OOM-score handling — dropping containerd removes that component class rather than shrinking it. (d) With containerd there are two sources of truth (containerd's task list and the control-plane journal), which is the origin of the orphan-reaper race; without it there is one |
| containerd shim | Write `containerd-shim-<name>-v2` translating `TaskService` → kata-agent's `AgentService` | **Write a supervisor that speaks `AgentService` directly** | Removes a translation layer between two service models; halves processes per VM (1 VMM instead of shim + VMM — ~1000 instead of ~2000 at 1000 VMs); `GET /v1/vms` becomes a journal read instead of a full task scan |
| devmapper | Required once OCI images are in scope | **Not required** | The direct path pull → merge → `mkfs.ext4 -d` → virtio-blk needs no device-mapper; devmapper's only Firecracker consumer (`firecracker-containerd`) is archived; a thin pool is a per-node operational tax with no cold-start payoff over plain ext4. Other projects differ: E2B and ignite create an empty ext4, loop-mount it and rsync into it; microsandbox writes EROFS directly; ocivm could not be located. See §16.8 |
| Writable layer | Pack overlayfs directory to ext4 per boot | **Reflink clone from a cached ext4 artifact** (`cp --reflink`) | Measured 23 ms for a 4 GiB clone on XFS versus 1,737 ms on ext4; needs nothing in the guest; the reflinked file is itself the snapshot delta. Requires the artifact store on XFS or btrfs |
| Warm pool | Pool of pre-booted leased VMs, 5-minute lease TTL, capacity 100 | **Dropped; replaced by a warm snapshot cache with on-demand restore** | Neither Vercel nor E2B runs a pool of leased running VMs — both restore snapshots on demand; a 5-minute TTL cannot bound a 1–24 hour session, and holding a leased VM for a session hoards its memory at ceiling; cold boot is <125 ms, which is ~0.007% of a 30-minute session, so boot latency was never the real problem; hypercore's own pool leaks (issue #25: 100-guest teardown, 45 s timeout, 82 VMs left running) |
| Memory snapshot/restore | Deferred to v2 (UFFD, `MAP_PRIVATE`, dirty-page tracking) | **Not needed for Vercel parity** | Vercel's `stop()` snapshots the filesystem only ("captures the state of a running sandbox, including the filesystem and installed packages"); resume boots a fresh session from that artifact. E2B defaults to memory snapshots but filesystem-only is its documented option. The lazy-memory-restore subsystem is therefore out of scope, not deferred |
| Density | ~337 VMs per 64 GiB host for idle snapshot-restored forks | **~34 concurrent agentic sessions per 64 GiB host, RAM-bound in practice** | Guest pages never return to the host — measured, a 1 GiB file read inside the guest leaves ~2.2 GiB host-backed, and `drop_caches` in the guest only drops the guest copy. RAM is the bound that bites first for this workload, but it is not the only bound and it is not the one the daemon enforces: `RLIMIT_NOFILE` per sandbox, the kernel's neighbour table, and the operator's `-max-sandboxes` cap are all separate constraints, and `-max-sandboxes` is the only one admission checks. Nothing measures which of the four binds on a given host; `aiboxd status` reports them side by side and names the smallest for the values it can read. Workload calibration: DSec reports median microVM lifetime 15.5 minutes, p99 over 3 hours |
| Parity scope | create/exec/stop | **Two tiers** — AI-SDK-adapter parity (create/exec/files/stop/snapshot) versus full `@vercel/sandbox` parity (adds multi-user isolation, `NetworkPolicy` transform/proxy rules, fork trees, snapshot retention, webhooks, workflow serialization; control-plane work alone) | Tiering keeps the adapter scoped to the surface an agentic demo needs instead of inheriting the whole product surface. `NetworkPolicy` **defaults to `"allow-all"`**, not deny-all — a permissive default is the thing to design against, not an absent feature |

**Consequences for §11.** The shim line item leaves the work breakdown; a smaller
supervisor takes its place, and the containerd bootstrap/shim-manager work goes with it.
The total is not restated — no later pass re-estimated it, and §11's figures have no
basis in any case.

**Consequences for §8 and §12.** The devmapper analysis stands as analysis, but its
condition no longer binds: the direct path is taken unconditionally, so §12's "is OCI
image support required? This decides devmapper" is no longer a decision.

---

## 16. Target architecture schema

Consolidated design after the decisions recorded in §15. Every component below is either maintained upstream or code we own; nothing is archived.

> **Status of this schema versus the tree.** This is the *target*. What ships
> differs in one load-bearing way: **there is no SQLite artifact store, no ref
> table and no journal** — the artifact store is the reflink tree on disk, and
> sandboxes and snapshot records are held in memory (`sandbox.Repo` and
> `snapshot.SnapshotRegistry`) with atomic JSON manifests under
> `<cache-dir>/state/` on the real backend (ephemeral on the fake). The
> API, auth, resume, explicit snapshots and the reflink artifact path are
> implemented; quota, the journal, snapshot TTL and the `refs`/GC layer are not.
> Read the boxes below as the target, and `aiboxd/README.md` plus
> `conformance/FINDINGS.md` for what is actually served.

### 16.1 Component schema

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

**Not in the path:** containerd, containerd-shim, `TaskService`, devmapper, warm pool, memory snapshots.

### 16.2 Create

```
POST /v3/sandboxes {image, vcpus, mem, timeout}
 1. resolve digest → cache hit? ──no──▶ pull → apply layers → mkfs.ext4 -d → blob
 2. BEGIN IMMEDIATE; insert sandbox row + ref; COMMIT        ← ref before boot
 3. cp --reflink artifact.ext4 /run/sb/<id>/rootfs.ext4       ← 23 ms / 4 GiB on XFS
 4. write fc.json (boot-source, drives vda+vdb, machine-config, vsock)
 5. ip netns add <netns>; then INSIDE it: ip netns exec <netns> ip tuntap add
    <tap> mode tap user <RUN_UID>                    ← TAP is created in the netns
 6. spawn jailer (uid 1000, own mount namespace, /dev/kvm + /dev/net/tun mknod'd
    inside) → firecracker --config-file fc.json --no-api
 7. open the vsock UDS → send "CONNECT 1024\n" → read "OK <host_port>\n"
 8. Check → SERVING;  Version → agent 4.4.0
 9. CreateSandbox                                   ← no Interfaces/Routes field
10. UpdateInterface                                 ← addresses eth0; must precede routes
11. UpdateRoutes                                    ← default route
12. CreateContainer(pause) then StartContainer(pause)   ← pause creates the pidns
13. CreateContainer(real, SandboxPidns) then StartContainer(real)  ← joins via setns
```

The TAP is created **inside** the namespace, not on the host and then moved:
`ip netns add` runs first (`demo/jailer-net/run.sh:485`), then `ip netns exec "$NETNS"
ip tuntap add "$TAP" mode tap user "$RUN_UID"` (`demo/jailer-net/run.sh:497`). Both halves matter —
Firecracker opens the device by name in the namespace the jailer `setns`'d it into,
and `TUNSETIFF` needs `CAP_NET_ADMIN` which uid 1000 lacks, so the kernel grants the
unprivileged attach only because the device's owner is that uid (`demo/jailer-net/run.sh:488-496`).

The container's rootfs is delivered by the agent's **storages** field, not by an OCI
mount: `Storages` and `OCI` are sibling fields on the same request
(`aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc/agent.pb.go:41-42` — `Storages` is field 5, `OCI` field 6). The real-container
request carries `Storages: []*agentgrpc.Storage{ContainerStorage()}`
(`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_container.go:113`), where `ContainerStorage()` is
`{Driver:"mmioblk", Source:"/dev/vdb", Fstype:"ext4",
MountPoint:"/run/kata-containers/rootfs", Options:["rw"]}` (`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_container.go:41`);
the same storage is attached by the pause builder (`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_container.go:59`). `vdb` is
therefore the **rootfs**, not an entry in the OCI `mounts` list — which holds only
`/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm` and `/dev/mqueue` (`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_spec.go:94`)
— and `Spec.Root.Path` equals that mount point (`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_spec.go:76-77`).

Steps 9–13 are `Provision`: a ttrpc dial, `Check`, then the ordered sequence above
(`aiboxd/internal/adapters/outbound/runtime/kata/guest/agent_provision.go:20-49`). Every step is sequenced rather
than concurrent because each is a precondition of the next. `SandboxPidns` belongs on
the **real** container only — the pause container is the one creating the namespace,
so setting it there fails with `EINVAL` on `setns` and then `ENOMEM` forking
(`aiboxd/internal/adapters/outbound/runtime/kata/guest/agent_provision.go:20-49`).

*Superseded by §16.9: this block is the sketch as originally written. The measured
run (`demo/jailer-net/run.sh`) booted the guest at 256 MiB and carried the network
path end to end, and the guest log (`assets/boot/agent-log-4.txt:168-174`) records
the storage mount; the block above has been corrected to that path.*

Measured, not assumed: Firecracker appends kernel arguments and the **last `root=` wins**, so a `boot_args` containing `root=` is silently overridden — do not rely on it. Attach **raw filesystems**, never partitioned disk images: a Kata MBR image whose partition 1 is EROFS failed with `cannot find valid erofs superblock` because the kernel reported the partition window as 95232 sectors against the table's 190464 (cause unproven); the same filesystem carved out raw and attached as `vda` booted. The container artifact is already a bare ext4 from `mkfs.ext4 -d`, so it cannot hit that failure.

### 16.3 Exec

```
POST /v2/sandboxes/sessions/{sessionID}/cmd {cmd, args, …, detached?, stdin?}
 → ExecProcess(container, Process{args,env,cwd,user,stdio})
 → rustjail: namespaces · cgroups · mounts · pivot_root
 → stdout/stderr streamed over vsock (ReadStdout / ReadStderr)
 → WaitProcess → exit code
```

`user` is the image's resolved `User`, applied on both the unary and streaming paths
(`aiboxd/internal/domain/command/ports/agent.go:32-33`); it is not a hardcoded root. The identity is
resolved once at provisioning and stamped onto every later exec
(`internal/domain/sandbox/usecase/provision.go:173-177`, `internal/domain/command/usecase/exec.go:97-99`).

The wire surface is mixed-version, and an implementer has to know it before writing a
router: create is `POST /v3/sandboxes`; every other route is `/v2` — `GET
/v2/sandboxes`, `GET /v2/sandboxes/{name}` (`?resume=true` resumes a stopped
sandbox), `POST /v2/sandboxes/sessions/{sessionID}/cmd`, `.../cmd/{cmdID}/stdin`,
`GET .../cmd/{cmdID}`, `.../cmd/{cmdID}/logs`, `.../fs/write`, `.../fs/read`,
`.../fs/mkdir`, `POST .../stop`, `POST .../snapshot`,
`GET /v2/sandboxes/snapshots`, `GET|DELETE /v2/sandboxes/snapshots/{snapshotID}`
(`aiboxd/internal/adapters/inbound/daemon/router_routes.go:53-127`).
This is the vendor's own inconsistency, reproduced rather than tidied: `capture.jsonl:1`
is the only `/v3` request, and `conformance/live.mjs` — the real SDK driving the
daemon — is what proves it. Streamed command output is NDJSON on the waiting form and
plain JSON when detached (`aiboxd/internal/adapters/inbound/daemon/handlers/command_exec.go:108-112`). Every non-`/fs/` request
body is capped at 1 MiB by `http.MaxBytesReader` in `ServeHTTP` (`aiboxd/internal/adapters/inbound/daemon/router.go:61-76`,
const at `aiboxd/internal/adapters/inbound/daemon/router.go:136-140`); an over-limit body answers `400 bad_request` rather than a
connection error.

### 16.4 Stop and resume

> **Status: implemented.** Resume and explicit snapshots ship in
> `aiboxd`. The sketch below is kept as the reasoning trail; where it and the
> shipped behaviour differ, the shipped behaviour wins, and it is recorded in
> `conformance/FINDINGS.md` §8 and §9.1 and `aiboxd/README.md`.
> What shipped, stated plainly: resume and capture are **filesystem-only** — the
> container rootfs (the writable ext4 on `/dev/vdb`) is preserved on stop and
> reflinked for a capture, and each resume or create-from-snapshot boots a
> **fresh VM** (memory is not restored; the guest `boot_id` changes; the workload
> must restart). Stop is `Runtime.Stop → Network.Detach → Preserve` (the writable
> is *preserved*, not discarded), and a capture adds a reflinked copy under
> `snapshots/<id>/`. On `-backend=real`, sandbox and snapshot records are
> persisted as two atomic versioned JSON manifests under `<cache-dir>/state/`
> and loaded before the startup artifact sweep, which receives the restored live
> sets; non-settled sandboxes are reconciled to `Failed` on restart with
> `machineRef` 0 and live network handles cleared (address metadata kept), while
> `Stopped`/`Failed` keep their state. A corrupt manifest fails startup before
> the sweep; `-backend=fake` remains ephemeral and command logs/ledger stay
> ephemeral. The blob DAG / `refs` / `blobs` model and its reaper in §16.5 are
> **not** implemented — the in-process map plus the JSON manifests is the
> current stand-in for that layer. A `Failed` sandbox
> is terminal for resume (`409 sandbox_not_resumable`), but `POST …/stop` on it
> is a cleanup retry: it idempotently stops any surviving VMM, detaches any
> remaining attachment and preserves the writable, leaving the state `Failed`
> (`aiboxd/internal/domain/sandbox/usecase/stop_phases.go:154-197`, `aiboxd/internal/domain/sandbox/usecase/stop_teardown.go:37-136`).

```
stop:   RemoveContainer → DestroySandbox → kill VMM → tear down TAP
        DestroySandbox terminates the agent (serial log: "kata-agent shutdown
        complete") — no agent RPC may follow it
        rootfs.ext4 IS the delta → move to blob store
        insert snapshot row (parent = base image digest); release ref

resume: lookup current_snapshot → cp --reflink → boot as Create step 4
        new VM · new session · filesystem preserved · memory not
```

This is the cooperative path. It requires the daemon to be alive to run it, so it
does not cover a daemon that died: that case is the startup sweep's, and the
residual kernel-level question is stated in §10, not answered here. This limitation
is unchanged in the implementation: a preserved `snapshot.ext4` left by a killed
daemon is kept by the next start's artifact sweep when a persisted sandbox
record still names it; one with no stored record is swept as transient.

### 16.5 Data model

> **Status: not implemented.** No `blobs`/`refs`/`snapshots` SQLite schema, no
> reaper and no GC ship. The current store is in-process (`sandbox.Repo` and
> `snapshot.SnapshotRegistry`) with atomic JSON manifests under
> `<cache-dir>/state/` on the real backend, so records survive restart; the
> sketch below remains the target data model, not a description of the tree.

```
blobs(digest PK, path, size, created_at)
refs(name PK, digest, kind, created_at)      -- kind: vm | snapshot | image
snapshots(child_digest PK, parent_digest)    -- DAG, not a chain
sandboxes(id PK, name, current_snapshot, status, expires_at)
```

Reaper = `refs where kind='vm' and no live process`. GC = reachable set from `refs` + `snapshots` walk. One table, two sweeps, `BEGIN IMMEDIATE` around the sweep.

### 16.6 Ownership

| Layer | Who | Status |
|---|---|---|
| control plane, supervisor, ingestion, artifact store | **us** | — |
| Firecracker | upstream | maintained |
| guest kernel + guest rootfs | osbuilder | maintained |
| kata-agent + rustjail + `agent.proto` | Kata | maintained; proto `// unstable`, vendor at a pinned release |
| pull/unpack | `go-containerregistry` | maintained |
| layer apply (whiteouts, xattrs, hardlinks, device nodes) | `containers/storage` `pkg/archive` (`UnpackLayer`/`Untar`); containerd `pkg/archive` (`Apply`) is the direct alternative | maintained; both daemon-free. **`aiboxd` uses containerd's, and additionally refuses device entries and strips `setuid`/`setgid`/`security.capability` after apply — the "device nodes" column is a library capability the project declines** |

### 16.7 Invariants

- **`mkfs.ext4 -d` produces what `mmioblk` expects** — the block-device rootfs is kata's native Firecracker path, not a workaround. The wiring is asserted, not assumed: `TestStoragePointsAtDevVdb` (`aiboxd/internal/adapters/outbound/runtime/kata/tests/payload_network_test.go:215-242`) checks `Storages[0].Source == "/dev/vdb"`, the `mmioblk` driver, `ext4`, the mount point, `Spec.Root.Path` agreeing with it, and that `CreateContainer` actually carries the storage.
- **Ref is taken before the VMM starts**, in the same transaction as the sandbox row — this is what closes the reaper/GC race. *(Design: not implemented — there is no ref table yet; the in-process `sandbox.Repo` is the stand-in, §16.5.)*
- **The reflinked file is the snapshot** — no separate diffing, no memory image. *Implemented: `ports.SnapshotStore` `Create`/`Restore` reflink the sandbox's preserved writable, and `ArtifactStore.Writable` reflinks the image artifact.*
- **Two drives, always:** the VM's own boot rootfs (osbuilder) and the container's rootfs (the image artifact). They are different artifacts with different lifecycles.
- **One writer** — single host means `BEGIN IMMEDIATE` is a real lock, not a distributed problem. *(Design: the daemon currently serialises through an in-process mutex, not SQLite.)*

### 16.8 Ingestion preconditions

Three conditions decide whether the ext4 artifact is a usable image of the tree. All three are verified against e2fsprogs source; none is optional. Note that the artifact is deliberately **not** a byte-faithful copy of the image: ingest strips `setuid`/`setgid` and `security.capability` and refuses device entries after the layers are applied (§16.9), so "faithful" below means "faithful to what the build needs", not "identical to the image".

1. **Apply layers with a whiteout-aware applier before `-d`.** `mke2fs -d` does not
   interpret OCI whiteouts: a `.wh.<name>` entry lands as an ordinary zero-byte file and
   the deleted path from the lower layer survives into the artifact. This is not code to
   write. `containers/storage` `pkg/archive` (`UnpackLayer`/`Untar`) and containerd
   `pkg/archive` (`Apply`) both resolve `.wh.<name>` and `.wh..wh..opq` and write
   uid/gid, xattrs, hardlinks and device nodes to disk; neither needs a daemon, a
   snapshotter or a content store. `go-containerregistry`'s `mutate.Extract` resolves both
   whiteout forms too, but returns a tar stream rather than files, so the on-disk write is
   still yours — use it for pull and decompression, not for application. `device nodes`
   there is a capability, not a requirement: `aiboxd` refuses such an entry instead of
   writing it (see §16.9 and `aiboxd/README.md`).
2. **Run as root, or map the image's uid/gid range.** Writing uid/gid, device nodes,
   hardlinks and symlinks into the image needs no privilege — the ext2 library writes
   those structures directly. Privilege is needed *earlier*: the layer applier's
   `Lchown` fails first, before `mke2fs` is reached. Measured: applying `alpine:3.20`
   under `unshare -r` with a single 65,536-id subuid range died on
   `Lchown "etc/shadow" for UID 0, GID 42: invalid argument`. Reading
   `security.capability` and `security.selinux` from source files also needs privilege.
   The applier is also where device-node handling diverges by host: containerd's
   `pkg/archive` skips block and char entries entirely when `RunningInUserNS()`
   (`tar_unix.go:99-107`) and `mknod`s them when not, so the same image yields an
   artifact with and without device nodes depending on the host, in the skipping case
   with **no error**. That host-dependence is precisely why `aiboxd` does not leave the
   decision to the applier: ingest refuses a device entry from the layer header on every
   host, before either branch runs (`aiboxd/internal/adapters/outbound/artifacts/ingest/build.go:161-169`, `aiboxd/internal/adapters/outbound/artifacts/ingest/sanitise.go:76-100`). `mkfs.ext4 -d` itself needs
   no privilege for them — it writes the inode fields directly, verified below.
3. **e2fsprogs ≥ 1.43.3.** Hardlink support in `-d` landed in 1.43.0; 1.43.0–1.43.2 produce corrupt images when hardlinked files are present. The fix shipped in 1.43.3.

`mke2fs -d` preserves uid/gid, setuid/setgid/sticky, symlinks (stored, not dereferenced), hardlinks (one inode, `nlink` incremented), device nodes, FIFOs, sockets, every xattr namespace, POSIX ACLs, sparse extents (`SEEK_DATA`/`SEEK_HOLE`) and timestamps. The loop-mount + `rsync -aHAX` alternative offers no additional fidelity and requires the same privilege. This is a property of the packer, not of the `aiboxd` artifact: ingest strips `setuid`/`setgid` and `security.capability` and refuses device entries *before* `mkfs.ext4 -d` is reached, so a sandbox artifact carries none of them.

Note on prior art: neither E2B nor ignite uses `-d` in production — both create an empty ext4, loop-mount it, and extract or `rsync` into the mount. `-d` is equivalent in fidelity by source inspection and strictly simpler, but it has no production track record in this role. The metadata test in the validation plan is what settles it.

The whiteout case is therefore a regression test of the chosen applier, not an architectural risk. Keep it — a naive untar is the failure mode — but it is a one-line sanity check, not a spike.

Host state leaks into the artifact: applying an image on a SELinux-enabled host labels every file from host policy, so an Alpine image — which ships no labels — produced `security.selinux="unconfined_u:object_r:user_home_t:s0"` on `/bin/sh` and `/etc/alpine-release` in the packed ext4. The same image therefore yields differently-labelled artifacts on different hosts. **`aiboxd` deliberately does not clear this**, and "clear every `security.*` xattr after apply" is the wrong remedy: the label is the host renderer's, and removing it fails with `EPERM` on this pipeline's own output — the first attempt at the sanitise step did exactly that and failed every build. What *is* stripped is `security.capability` alone, which is a grant the file carries rather than a host label. A reproducible artifact needs a fixed label policy at apply time, not blanket xattr clearing (§ `aiboxd/README.md`, "Ingest strips privileged metadata").

### 16.9 Measured results

> **Status: the numbers below are from the demo, and none of them covers
> stop/resume or explicit snapshots.** The resume/capture measurements on this
> tree are the conformance runs on the `fake` backend (`make conformance`, 8/8,
> wire only), the real-guest suite (`make conformance-guest`, PASS 32/32,
> including the stop/resume and snapshot round-trips), and the
> `aiboxd/cmd/resume-spike` harness (PASS). Do not read any row below as a
> resume or snapshot measurement; those are recorded in
> `conformance/FINDINGS.md` §8.3–§8.4.

Numbers from the demo, not estimates. Where a claim elsewhere in this document is
supported only by source inspection, this is what replaced it. Each row says how the
number was obtained; where a figure is an upper bound, it is labelled as one.

**The full vertical, in one run.** `demo/jailer-net/run.sh --mem 256` returned
`ALL CHECKS PASSED` with 0 failures. That single run exercised, in order: artifact
(pull → apply → `mkfs.ext4 -d` → reflink) → jailer chroot (uid 1000, its own mount
namespace, `/dev/kvm` and `/dev/net/tun` `mknod`'d inside) → per-VM network namespace
plus TAP `tap0` at `10.0.0.1/30` → Firecracker v1.17.0 `--config-file --no-api`, its
pid taken from the jailer's pid file → guest kernel 6.18.62 with EROFS `vda` and ext4
`vdb` → `Reached target kata-containers.target` → vsock `Check` SERVING, `Version`
agent 4.4.0 → `CreateSandbox` → `UpdateInterface` / `UpdateRoutes` → pause container →
`CreateContainer` → `StartContainer` → `ExecProcess` (`hello-from-guest`, uid 0 — that demo hardcoded
`User{UID: 0, GID: 0}` at `demo/agent-probe/spec.go:97-100`; `aiboxd` uses the
image's resolved `User`, see `aiboxd/README.md` "A command runs as the image's
`User`, not as root", Alpine 3.20.10) → `WaitProcess` exit 0. The verdict is the script's own.

| Measurement | Value |
|---|---|
| `alpine:3.20` flatten, end to end | 1,431 ms — pull 1,320 · apply 28 · `mkfs.ext4 -d` 83 |
| 50 reflink clones of a 64 MiB artifact | 68 ms total, ~1 ms each, 0 cross-contamination |
| `ingest` binary | 12,010,388 B (12.01 MB / 11.45 MiB); demo build list 232 modules in `go list -m all`, **14 linked into `./cmd/ingest`** (13 external + the `demo` main module). The other two demo binaries link only 2 each, so "232 modules" is the graph, not any binary's surface |
| Guest boot to `kata-containers.target` | ~1.4 s of kernel/systemd time in the serial log |
| `ExecProcess` round trip | exit 0; guest `Linux kata-demo 6.18.62 x86_64`, `alpine 3.20.10` |
| Guest boot to `kata-containers.target`, wall clock | 2–3 s across runs, timed by the demo's readiness wait, which polls every 0.5 s — an **upper bound, not a precise figure**. The serial-log figure above excludes VMM and jailer start-up before the guest's first line |
| Guest memory floor | **256 MiB** booted and served — `kata-agent` started and answered RPCs at that size under `--mem 256`. Nothing smaller was tried, so the true floor is at or below this |
| Guest → host ICMP across the TAP | 2/2 received, 0% loss, rtt min/avg/max = **0.207 / 0.267 / 0.328 ms** — `ping -c 2` run inside the guest container against `10.0.0.1` |
| Guest → host TCP | `nc -w 2 10.0.0.1 18080` exit 0, against a `socat` listener bound inside the per-VM network namespace |
| Host → guest ICMP | 2/2 received, 0% loss, rtt min/avg/max = **0.147 / 0.192 / 0.238 ms** — `ping` from the host to `10.0.0.2` across the TAP |
| Guest `eth0`, as dumped from inside the container | `<BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 state UP`, `link/ether aa:fc:00:00:00:01`, `inet 10.0.0.2/30 brd 10.0.0.3` |
| Guest route table, as dumped from inside the container | default via `10.0.0.1`; on-link `10.0.0.0/30` |

**Dependency counts are three different numbers.** Measured for `aiboxd/` on
`go 1.27.5`: **6** direct requires (`go.mod:5-12`, guarded by
`internal/domain/sandbox/tests/deps_test.go:74`), **18** modules actually compiled into the binary
(`go list -deps -f '{{if .Module}}{{.Module.Path}}{{end}}' ./...`, deduped, unchanged
under `-test`), and **232** modules in the build list (`go list -m all`, no
duplicates). **214 of the 232 are never imported**: they are the requirement set of
`containerd/v2` and `go-containerregistry` — `cgroups/v3`, `go-cni`, `cri-api`,
`k8s.io/*`, `otel`, `opa`, `bbolt`, `runc` — and no unimported module is a separate
direct choice. The number that governs the binary, CVE triage of linked code and
`go version -m` is **18**. The build list is already module-graph-pruned under the
`go 1.27.5` directive (≥ 1.17), and `go.sum` (185 lines) holds only modules that were
needed. The demo's 232 / 14 above is the same distinction for `demo/`: different
versions, same build-list size, and 14 = 13 external + the demo main module.

Artifact fidelity was verified from the packed image with `debugfs`, not from the source
tree: `/a/gone` absent after `.wh.gone`, `/b/stays` absent after an opaque directory,
hardlinked pair on one inode, sticky directory at 041777, FIFO at
010644, absolute and relative symlinks stored unresolved, and a `user.test` xattr
byte-identical. The only difference between the source tree and the image was
`mkfs`'s own `/lost+found`.

That observation covered `setuid` (`0104755`) and a revision-2 `security.capability`
blob byte-identical, because containerd's extraction applies both **verbatim**:
`archive.Apply` re-applies the mode after the `lchown` (`tar.go:428`) and writes
`SCHILY.xattr.security.*` records (`tar.go:406-425`), with `WithNoSameOwner` not set.
**That is now superseded by a deliberate hardening step, and the current `aiboxd`
pipeline does not produce that artifact.** What containerd extracts verbatim, ingest
then strips on the finished tree before packing (`aiboxd/internal/adapters/outbound/artifacts/ingest/build.go:66`, pack at `aiboxd/internal/adapters/outbound/artifacts/ingest/build.go:123`):
`setuid`/`setgid` are cleared, `security.capability` is removed (that attribute only —
not all of `security.*`, so the host renderer's `security.selinux` label survives), and
character or block device entries are **refused** outright with a typed
`ErrDeviceNodeInImage`, raised at the layer header before `mknod` can run. The reason is
that a hostile image must not be able to place privilege-gaining metadata on a rootfs
that is cached and shared by every sandbox from that image; with no container-level
user namespace, inode uid 0 is the guest's real root, so a `setuid`-root binary would be
a real escalation. Detail: `aiboxd/README.md`, "Ingest strips privileged metadata".

This closes the `setuid` vector **only**. Two gaps remain and are not mitigated by
anything above: the container runs with **no user namespace** (its OCI spec names
`mount`, `ipc` and `uts` only, `aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_spec.go:105`), and the **full Moby default
capability set, Ambient included, is still applied** to the container process and to
every exec (`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_process.go:37`). The exec uid/gid is likewise the image's resolved
`User` rather than a hardcoded root, which fixes the identity, not the privilege
boundary. Do not read any of this as "the sandbox is hardened".

Device nodes: the *library* behaviour was verified separately, as root, on two
independently produced images: `mkfs.ext4 -d` from a plain directory, and
`archive.Apply` then `mkfs.ext4 -d` from the applied tree. Both produced identical
inodes — `/dev/null` character `01:03` mode 0644, `/dev/ttyS0` character `04:64` mode
0644, `/dev/vdb` block `254:16` mode 0600, `/dev/loop0` block `07:00` mode 0660 — with
`uid/gid` 0/0 and the source modes preserved (`chmod 600` and `660` both survived, so
`mkfs` does not normalise device modes). This measures what `mke2fs -d` can carry, not
what `aiboxd` accepts: ingest refuses an image carrying a device entry, so this path
is reachable only by calling `mkfs.ext4 -d` directly. On this host no real device node
can even be created — `mknod` is `EPERM` under SELinux Enforcing with no `CAP_MKNOD` —
so the refusal is verified through the production decision function on a real
device mode, not against a real node.

Three findings that constrain the build, all from the demo:

- **`DestroySandbox` terminates the agent**, so it cannot be used as cleanup before
  reusing a sandbox; teardown is killing the VMM process.
- **`ExecProcess` requires a path-based pid namespace.** A pathless `pid` namespace makes
  `rustjail`'s `unshare(CLONE_NEWPID)` poison the exec fork (`EINVAL`, then `ENOMEM`);
  a pause container that registers `/proc/<pid>/ns/pid`, followed by
  `CreateContainer{SandboxPidns:true}`, gives exec a real fd to `setns` into. This costs
  one extra container per sandbox.
- **The OCI spec's capability list *is* the container's capability set.** `rustjail`'s
  `restrict_bounding_set` drops every capability the spec does not list. A hand-written
  list that omitted `CAP_NET_RAW` left `ping` unable to open `SOCK_RAW`; the failure was
  silent because only stdout was captured and `ping`'s reason went to stderr, so the
  guest looked unreachable rather than under-privileged. Replacing the hand-written list
  with Moby's `DefaultCapabilities` (which includes `CAP_NET_RAW`) fixed it.

**Scope of these measurements.** The demo runs one VM at a time, on one host, with no
real agent workload — the exec above is `hello-from-guest`, not a build or a test suite.
The daemon is not limited to one: on 2026-12-17 `make conformance-guest` created two
sandboxes in a single daemon run, both booted and answered commands, and they reported
different `boot_id`s. A different run that day reported a different pair
(`7d98fd15-…`, `97f5f861-…`). That retires the concern that the constant
`guest_cid = 3` (`aiboxd/internal/adapters/outbound/runtime/firecracker/config/config.go:174-176`) caps a host at one sandbox: a
second VM started beside the first, which a refused shared CID would have prevented.
The code comment's "a per-VM CID would be a new claim" still stands — the measurement
makes no such claim, only that the constant is not a one-sandbox ceiling. It is a
coexistence observation, not a density measurement: multi-VM concurrency at scale,
per-host VM ceilings, cross-host behaviour and workload-driven memory and CPU behaviour
are all unmeasured. The 256 MiB floor is a single-VM figure and
says nothing about how many VMs a host holds: guest pages are not reclaimed by the host
(§15), so the RAM-bound density row there is unaffected by it, and host RAM should not
be divided by 256 MiB to produce a VM count.

**Egress is a host routing and forwarding configuration, not a sandbox property.** The
guest is not cut off from the host's stack: it holds `10.0.0.2/30` on `tap0` with
`default via 10.0.0.1` (the route row above), and the host side of that TAP answers —
from inside a real guest, `ping -c1 -W2 10.0.0.1` returned exit 0 with
`64 bytes from 10.0.0.1: seq=0 ttl=64 time=0.295 ms`. What the demo installs is that
`/30` and nothing more: `ip netns add`, `ip tuntap add … mode tap user <uid>`,
`ip addr add 10.0.0.1/30 dev tap0`, `ip link set tap0 up`, `ip link set lo up`
(`demo/jailer-net/run.sh:485-505`), with **no** `iptables`/`nft`/`ebtables` rule, no
`MASQUERADE` and no `net.ipv4.ip_forward` anywhere in the demo. What lies beyond the
TAP is a host matter: whether a packet from the guest proceeds past it is decided by the
host's routing and forwarding rules — an operator setting rather than a guest property —
and no host rule is asserted anywhere in this tree. In this configuration no route
beyond the TAP exists, which is what the next paragraph measures.

**What was measured past the TAP.** In order, from inside the same guest: the route is
`default via 10.0.0.1 dev eth0` with `10.0.0.0/30 dev eth0 src 10.0.0.2`;
`ping -c1 -W2 10.0.0.1` exits 0 with
`64 bytes from 10.0.0.1: seq=0 ttl=64 time=0.295 ms`, so the guest reaches the host
side of the TAP; `ping -c1 -W2 1.1.1.1` exits 1 with `100% packet loss`, and the
operator states ICMP is not forwarded, so that result is not a measurement of the
guest's reach either way; there was no `/etc/resolv.conf`, so name resolution was
absent *in that demo guest* — `aiboxd` now supplies one (see §9); and
`wget -T 8 -O /tmp/out http://1.1.1.1/` returned:

```
Connecting to 1.1.1.1 (1.1.1.1:80)
wget: can't connect to remote host (1.1.1.1): Network unreachable
WGET=1
```

with empty stderr. That is **`ENETUNREACH`, "Network unreachable"** — not a timeout and
not `ECONNREFUSED`: the kernel returned no route immediately, so the `-T 8` timeout was
never reached. TCP beyond the TAP therefore does not succeed in this configuration, and
the failure is a **routing condition** — no route past the gateway — not a policy block,
not a filter rejecting packets, and not a property of the sandbox. The operator's
separate statement that ICMP is not forwarded is a host rule; the `wget` result shows
the kernel had no route at all, so the packet was never sent.

That describes what this host's routing produces. It is not a guarantee and not
enforcement: add a route or NAT and the result changes. The agent-loop demo did fetch a
URL, but the request was made host-side by `demo/agent-loop/main.mjs`, not inside the
guest; it is not guest egress and is not cited as such.

**The residual security point is about the boundary, not about egress.** The microVM
boundary does not cover whatever the host listens on: a guest that can reach `10.0.0.1`
can reach host services there, subject to the host's firewall rules, which are not
asserted anywhere in this tree. Nothing here supports "the guest is isolated from the
host network" in either direction — the guest can address the host stack, and the path
out is a host setting.

**The writable layer is mounted, not exercised.** The guest log proves the mount:
the agent echoes `driver: "mmioblk"`, `source: "/dev/vdb"`
(`assets/boot/agent-log-4.txt:168`), then `storage-type:"mmioblk"`,
`mount-destination:"/run/kata-containers/rootfs"`
(`agent-log-4.txt:171`), `baremount source="/dev/vdb"
dest="/run/kata-containers/rootfs" fs_type="ext4"` (`:172`), and the bind into the
bundle (`:174`). The rootfs is mountable read-write rather than read-only —
`Root.Path` is set and `Root.Readonly` never is (`aiboxd/internal/adapters/outbound/runtime/kata/payload/payload_spec.go:76-77`), and the guest
records `readonly: Some(false)` (`agent-log-4.txt:167`). What the demo does **not**
show is a write landing on `vdb` and surviving: M4 runs
`echo hello-from-guest; id; uname -a; cat /etc/alpine-release`
(`demo/agent-probe/main.go:151`) — every command a read — and no step in `run.sh`
writes a file to the artifact and re-reads it. `ALL CHECKS PASSED` (`demo/jailer-net/run.sh:157`)
therefore proves the mount and the rootfs selection, **not persistence**. A later
suite measured the contract-level half — a write readable by the next exec — and
nothing about where the bytes live; §16.10's last row states both.

### 16.10 Not verified

The demo now covers ingestion fidelity, the jailer path, boot, guest networking in
both directions, exec and the guest memory floor. These were **not** exercised by
the demo, and no claim elsewhere in this document should be read as resting on
them. The last row also carries one later measurement, made through
`-backend=real` rather than through the demo, and says exactly how far it reaches.

| Untested | What would test it |
|---|---|
| interactive stdio and backpressure | drive concurrent `stdin` + `stdout` + `stderr` through `WriteStdin`/`ReadStdout`/`ReadStderr` with a producer faster than the consumer — the demo's agent runs with `passfd_listener_port == 0`, so the passfd stream path is untested too. |
| sparse files | a genuinely sparse fixture, comparing `allocated_blocks` and `SEEK_HOLE` extents between the source tree and the packed image; none has been built. |
| snapshot resume | not exercised by the demo. The shipped `aiboxd` path is verified on a real guest by `make conformance-guest` (step 5 stop/resume, step 6 snapshot round-trip, PASS 32/32) and `aiboxd/cmd/resume-spike` (PASS): the preserved writable rootfs re-boots as a fresh VM (`boot_id` changes), the marker survives, and a snapshot copy behaves the same; see `conformance/FINDINGS.md` §8.3–§8.4. |
| writable-layer storage attribution | Where a file written to the container rootfs actually lives — the device, the filesystem type, an overlay or a tmpfs — is **not asserted, deliberately**: `aiboxd` supplies an ext4 built from the image as `vdb`, and what Kata mounts it as is Kata's layout, so a check on it would go red on a legitimate Kata change for a reason that is not a aiboxd defect. A `df -P /` device check was written, printed nothing while exiting 0 against a real guest, and was removed rather than fixed. The contract-level half **is** measured: a per-run token written to `/aiboxd-writable-probe` in one `runCommand` came back byte-identical in a **second, separate** `runCommand` in the same sandbox (2026-12-17), so a write survives the process that made it — which says nothing about location. Persistence across `stop` is now verified on a real guest (`make conformance-guest` step 5, §8.3), and the API is no longer stop-terminal: `stop` preserves the writable rootfs, a session route on a stopped sandbox answers `410 sandbox_stopped` (the SDK's resume signal), `GET ?resume=true` resumes it as a fresh VM, and explicit snapshots are served by the four snapshot routes plus create-from-snapshot (`aiboxd/internal/adapters/inbound/daemon/router_routes.go:53-127`). Neither of those is a product claim (§15). The mount is proven (§16.9). |

### 16.11 VM assets

The `-backend=real` asset defaults are consts at `aiboxd/internal/adapters/inbound/cli/options/assets/assetroot.go:44`
and `realAssets()` (`aiboxd/internal/adapters/inbound/cli/options/assets/assets.go:35-58`) `os.Stat`s them before anything is constructed. Four are
downloadable files, in two upstream releases:

- **Firecracker v1.17.0** — <https://github.com/firecracker-microvm/firecracker/releases/tag/v1.17.0>
  supplies `firecracker-v1.17.0-x86_64` (the VMM) and `jailer-v1.17.0-x86_64`.
- **kata-containers 4.4.0** — <https://github.com/kata-containers/kata-containers/releases/tag/4.4.0>
  supplies the guest kernel `vmlinux.container` (a symlink to `vmlinux-6.18.62-211`)
  and, per the next paragraph, not the rootfs.

`p1.erofs` is the shared read-only `vda` and is **download-only**: it is a prebuilt
kata guest OS that needs kata's osbuilder toolchain to build, and it is copied into
every jail rather than cloned. The writable `vdb` is **not** an asset — it is built
at runtime from the OCI image by `aiboxd/internal/adapters/outbound/artifacts/ingest/build.go:66-214`
and reflink-cloned per sandbox (`aiboxd/internal/adapters/outbound/artifacts/store.go:247-250`, `aiboxd/internal/adapters/outbound/artifacts/disk/sandbox_disk.go:91`). The three remaining entries
`realAssets()` checks are operator-created directories (`-chroot-base`,
`-cache-dir`, `-netns-dir`), and the OVMF/edk2 `.fd`, `System.map-*`, `vmlinuz-*`,
initrds and `kata-containers*.img` have no code reference: Firecracker boots with
`--no-api` and direct kernel boot (`aiboxd/internal/adapters/outbound/runtime/firecracker/boot/config/config.go:65-66`), so there is no firmware stage.

`assets/` is **gitignored** (`.gitignore:11`) and reproduced by `aiboxd assets
fetch` (which `make assets` wraps), not committed. That command is a verb of the
one `aiboxd` binary (`fetch` / `verify` / `status` / `clean`), not a shell recipe —
the erofs cannot be fetched from a URL. It pins `firecracker 1.17.0` and
`kata 4.4.0` and verifies every asset against a hash compiled into the program
(`aiboxd/internal/adapters/outbound/host/assets/fetch/model.go:27-30,52-56,111-121`), so the checksum and its enforcer cannot
drift. Firecracker's two binaries use hashes from the release's own `SHA256SUMS`.
**kata publishes no checksum file**, so its artifacts are **TOFU
(trust-on-first-use)**: the observed sha256 was pinned on 2026-12-18 with the date
recorded, rather than inventing one.

`p1.erofs` is **not** a member of `kata-static-4.4.0-amd64.tar.zst`: `tar --zstd -tf`
lists `kata-containers*.img` under `./opt/kata/` and no `.erofs` file at all
(`verified` 2026-12-18 against the tarball on disk). It is **carved** instead: the
image is an MBR disk whose partition 1 (type `0x83`, first LBA 6144, 190464
sectors = 97,517,568 bytes) is an erofs filesystem. The provisioner parses the MBR,
streams the partition out, and verifies the erofs magic `0xE0F5E1E2` at offset 1024
before installing; the carve is byte-identical to a known-good `p1.erofs`. This is
also why attaching the image whole fails (`:1024`): the superblock is not at
offset 1024 of the disk, only of the partition. `p1` is the partition number.

## 17. Market: why the incumbent cannot enter

This section is market and economics, not engineering. It does not restate,
support or weaken any §1–§16 finding; the engineering verdict (§2) stands
whether or not this section is right. It contains one falsifiable claim, the two
ways that claim can fail, and the result of testing both against primary sources
on **2026-12-17**. Every retrieval date below is 2026-12-17; page `last_updated`
values are quoted as the pages carry them.

### 17.1 The claim and its two falsifiers

> Vercel cannot occupy the self-hosted sandbox segment, so a self-hosted
> sandbox is not a market the incumbent will take from underneath this project.

The claim is false if either branch fires:

- **A** — Vercel exits metered sandbox compute.
- **B** — Vercel licenses a self-hosted sandbox below this project's operating
  cost.

Both were tested. **Neither fired.** §17.2 and §17.3 are the evidence, §17.4
removes a seam that reads like counter-evidence, §17.5 is the reason — inference,
not a quote — and §17.6–§17.8 state what the incumbent's price does and does not
constrain and what would overturn the answer. §17.9–§17.10 take the one response
left to the incumbent once building is excluded, and the licence decision that
follows from it; §17.11 is the seam that makes the cap bind.

### 17.2 Branch A — Vercel exits metered sandbox compute: did not fire

<https://vercel.com/docs/sandbox/pricing> carries `last_updated: 2026-12-16` —
one day before retrieval. Eight metered dimensions are priced across Hobby / Pro
/ Enterprise. Six rates were transcribed:

| Dimension | Rate |
|---|---|
| Active CPU | `$0.128/hour` |
| Provisioned Memory | `$0.0212/GB-hour` |
| Creations | `$0.60/1M` |
| Data Transfer | `$0.15/GB` |
| Snapshot Storage | `$0.08/GB-month` |
| Drive Storage | `$0.05/GB-month` |

No dimension carries sunset language.

<https://vercel.com/docs/sandbox/concepts/regions>, `last_updated: 2026-12-03`:
19 regions, `arm64` in public beta in `iad1`, and a failover-regions feature.
(The regions page says 19; the September changelog entry below records all 20
regions. The discrepancy is in the sources and is not resolved here.)

The changelog over the six months to 2026-12-17 is expansion only: GA January
2026, persistence GA May, managed images August, global regions August→September,
all 20 regions September, runtimes migrated to VMIs November, session lifecycle
webhooks 30 November. The single "deprecation" in that window is legacy runtimes
in favour of managed images — an upgrade path, not a product sunset.

**No evidence found** of a sunset notice, an EOL, a migration-away deadline, or
Sandbox being folded into another product. This is a null result from a targeted
search of the vendor's own documentation and changelog. It is not proof that no
such notice exists anywhere.

### 17.3 Branch B — Vercel licenses a self-hosted sandbox below our cost: did not fire

The decisive quote is from Vercel's own comparison page,
<https://vercel.com/kb/guide/vercel-sandbox-vs-e2b>:

> "Vercel Sandbox runs on Vercel's managed infrastructure in your selected region."

In that page's comparison table the row
*"Sandboxes in your own cloud account or on your own machine"* is satisfied by
**E2B only**. Vercel Sandbox does not satisfy it.

**BYOC is a Functions product, and Sandbox is not in it.**
<https://vercel.com/docs/networking/bring-your-own-cloud>
(`last_updated: 2026-11-08`):

> "lets you run the Vercel Functions behind your project as AWS Lambda functions in your own AWS account."

The unsupported types are listed as "Edge runtime, container runtime, Services".
Even where BYOC applies, Vercel still operates the control plane.

**Harness self-hosting is not sandbox self-hosting.**
<https://vercel.com/docs/agent-harnesses/self-hosting>:

> "Claude Code and Codex run only in a Vercel Sandbox, on your own server too: your server drives the turn and writes the session's log, and the CLI runs in a Sandbox."

**`defineSandboxProvider()` is an extension point, not a product.**
<https://eve.dev/docs/sandbox/custom-providers>: the built-in providers are
Vercel Sandbox (microVM), Docker (shared-kernel container), just-bash (pure JS,
no isolation) and Host (no isolation). The custom-provider interface requires the
adopter to build the backend. Vercel ships no provider that runs microVMs on
hardware you own.

**A resolved false positive.** A search snippet mentioning a sandbox named
`gemini-self-hosted` looks like a self-hosted Vercel Sandbox. It is not. On
<https://vercel.com/docs/sandbox/ecosystem/gemini-api>, the phrase
"a self-hosted environment points them at compute you control" refers to the
**Gemini API's** managed-agent concept; the sandbox in that integration is an
ordinary Vercel Sandbox. Recorded here because it is the kind of hit a reader
will find and misread.

### 17.4 The `baseUrl` seam is not a self-hosting path

The `baseUrl` option and `VERCEL_SANDBOX_API_URL` shipped in `@vercel/sandbox`
v5.4.0. The commit message describes the use case as "local sandbox daemons or
proxies", and the follow-up commit blocks ambient OIDC credential leakage to
custom endpoints.

That is weaker than a "the backend is replaceable" reading, and it is recorded
that way: a *proxy* still points at Vercel. The seam permits local daemons and
proxies; it is not evidence of a standards strategy and not evidence of a
self-hosted product.

This subsection is about the incumbent's intent. What the same seam does for a
substitute's adoption — the other half of the argument — is §17.11.

### 17.5 Why: self-substitution (inference)

A self-hosted Vercel Sandbox is a substitute for Vercel Sandbox revenue. eve's
provider slot is the proof of the rule rather than a counterexample to it: Docker
occupies that slot because Docker is not Vercel's product, so a Docker provider
cannibalizes nothing of Vercel's. Firecracker plus kata-agent *is* the product,
so shipping it would be self-substitution.

This is an **incentive argument, and it is inference** — no Vercel document
states it. Its weight comes from the §17.3 evidence, not from the reasoning.

### 17.6 The cost ceiling, and the two markets it does and does not bind

Provisioned memory at `$0.0212/GB-hour` held continuously for 30 days
(720 hours):

| provisioned memory | GB-hours | cost |
|---|---|---|
| 2 GB | 1,440 | $30.53 |
| 4 GB | 2,880 | $61.06 |
| 8 GB | 5,760 | $122.11 |
| 16 GB | 11,520 | $244.22 |

**This is a floor, not a bill.** It excludes active CPU above a nominal idle
rate, creations, egress, snapshot storage, drive storage, regional variation and
enterprise negotiated pricing. A real monthly bill is higher on every row.

**Two markets, not one.** The distinction is what makes the falsifier narrow:

- For a buyer whose constraint is "the workload cannot leave my
  infrastructure", Vercel's meter is **not** their alternative, because they
  cannot buy the sandbox at any price. Their alternative is DIY, E2B
  self-hosted, or gVisor on their own cluster. Vercel's price sets no ceiling
  here.
- For a buyer currently on Vercel who could leave, the meter **is** the ceiling,
  and the table above binds.

Branch B can only bind in the second market, because it requires a Vercel licence
to be purchasable at all.

### 17.7 The gap: no measured host cost

"Below our operating cost" cannot be evaluated from this repository. There is no
measured per-sandbox host cost anywhere in it. §16.9 measures boot time, latency,
artifact fidelity and a guest memory floor; none of those is a 30-day cost.

What would close it: an all-in measured 30-day cost for one sandbox-equivalent
microVM on owned hardware, including amortised hardware, power, storage, network
and operator time. That number does not exist here and is not invented here.

### 17.8 What would change this answer

- **A fires if** there is a sunset notice, the pricing page is removed,
  creations are discontinued, or a migration deadline is published.
- **B fires if** a self-hosted Sandbox runtime appears, or a BYOC offering that
  includes Sandbox, or an on-premises appliance, or a "Sandbox in your AWS
  account" product. The SDK `baseUrl` seam and eve's custom providers make that
  *technically* plausible (§17.4); neither is a product offering today.
- **The cost comparison becomes possible if** a measured per-sandbox host cost
  exists (§17.7). Until then, only the second market of §17.6 can be priced
  against the incumbent, and only as a floor.

### 17.9 What the incumbent does instead: buy it

**Inference throughout.** No Vercel document states anything in this
subsection. Its weight comes from the §17.3 evidence and the §17.5 incentive
structure, not from the reasoning alone.

§17.5 argues the incumbent cannot enter this segment by building, because a
self-hosted Sandbox would substitute its own metered revenue. That excludes one
response and leaves one:

> If the incumbent cannot enter by building, its cheapest available response to
> a second implementation of the same wire contract is to acquire it.

Stated in order:

1. **Acquisition is the cheaper entry.** Building is excluded by the §17.5
   incentive. Buying a second implementation enters nothing and defends
   something, which is the only remaining use for it.
2. **The asset at risk is the contract, not the segment's revenue.** Today
   `@vercel/sandbox` is a client for a product: it speaks only to Vercel, and
   that is a large part of why metered compute is sticky. The moment a second
   implementation of the same wire contract exists, the SDK is an *interface*,
   and an interface is not a moat. Two implementations convert a product into a
   standard, and standards do not have owners.
3. **The motive is therefore defensive** — not to enter the segment, but to
   prevent standardisation. That is the one premium in this analysis that is not
   a multiple adjustment: it is paid to stop something, not to get something.
4. **The premium paradox**, which constrains strategy rather than describing it:
   - *Early* — no adoption, therefore no urgency, therefore no acquisition.
   - *Late* — wide adoption and real urgency, but a fork is un-retractable, so
     acquiring the project does not remove the substitute and the defensive
     value collapses.
   - The premium therefore peaks in the middle: enough adoption to create fear,
     not enough for the code to outlive the acquisition.
5. **Forcing events** convert an option into urgency: a named enterprise buyer
   adopting the backend; or, more decisively, a competing sandbox vendor
   shipping wire compatibility on top of it. E2B, Daytona and Northflank are
   examples of that class, and §17.3 cites Vercel's own page comparing against
   E2B. The second event is the sharper one, because it converts this project
   from a reference implementation into a competitor's standard.
6. **Acquisition buys time on adoption and nothing on the cap**, and the cap is
   what this subsection is about. In order:
   - **The cap is created at publication, not at adoption.** Once working code is
     public, a buyer's alternative to a licensed self-host is to take the free
     implementation and maintain it, so the licence price is anchored to the cost
     of maintaining a fork, not to the cost of building from scratch. That anchor
     exists because the code is public. `make conformance` (`Makefile:138-186`) pushes
     it down: it lets a fork re-verify the compatibility claim without the author.
   - **Publication is irreversible.** Forks, vendored copies, published archives
     and mirrors outlive the canonical repository. Archiving removes the project —
     its name, its discovery surface, its contributor funnel — and leaves the
     artifact. Archiving is therefore effective against *adoption* and ineffective
     against *the cap*.
   - **Acquisition is cosmetic with respect to the market question.** It changes
     who holds the repository, not what a buyer will pay. That does not rescue the
     acquisition; it demotes it.
   - **Two responses remain, and both are self-harming.** Changing the wire
     contract breaks every user who set `baseUrl` — the seam the incumbent shipped
     to attract those users (§17.4). Out-operating the free implementation is not
     available when self-hosting is the buyer's constraint rather than a
     preference the incumbent can win back.
   - **The cap lands on the multiple, not the price.** A public reference
     implementation converts a platform business into a support-and-services
     business, and services do not carry platform multiples. That is the sharper
     form of the cap, not a softening of it.

   The premium analysis in items 4–5 is therefore downstream of a question that
   does not bind: acquisition buys time on adoption, and nothing on the cap.

**The falsifier.** The claim fails if the incumbent's observed response to a
second implementation is neither building nor buying — for instance a wire
contract change that strands compatible implementations, which defends the
product without paying anything. No acquisition, offer or discussion is claimed
here; none has been observed. §17.9 supplies a shape to watch for, not a
forecast, and it carries no date.

### 17.10 The licence is the acquisition instrument

**Strategy, not evidence.** This subsection is a recommendation derived from
§17.9. It asserts no outcome, only a trade-off.

Whether §17.9's paradox is survivable depends on one choice made before
publication:

- **Permissive (Apache-2.0 / MIT)** maximises adoption and simultaneously
  pre-pays for the acquisition: anyone may fork, so acquiring the project
  removes nothing defensively. It maximises the standardisation threat while
  destroying the defensive value that would motivate a purchase.
- **Open-core** — a permissive wire-compatibility layer plus a proprietary
  enterprise surface — keeps the standardisation threat alive while leaving
  something that *can* be bought and *cannot* be forked away. That is the shape
  that makes §17.9's paradox survivable.
- **AGPL does not help here.** Its network clause is not triggered by internal
  deployment, so it deters neither the self-hoster nor the acquirer. It is a
  restriction that binds the wrong party.

The trade-off, stated rather than resolved: permissive buys adoption at the cost
of the defensive option; open-core buys the defensive option at the cost of some
adoption; AGPL buys neither. Which of the first two is worth more depends on the
forcing events of §17.9, which are not observable at the time of writing.

The choice is effectively irreversible once published. That is why it belongs in
a document written before publication rather than after.

### 17.11 The seam is the substitute's distribution channel

**Inference and strategy, not evidence.** No Vercel document states anything in
this subsection, and nothing here forecasts an adoption number, a timeline or an
outcome.

§17.4 reads the `baseUrl` seam as a claim about intent, and that reading stands:
the seam is not evidence that Vercel wants to be self-hosted. But a seam has a
second face, and §17.9's cap argument depends on it. If the cost of a buyer
moving is one string, the cap is real; if moving means a rewrite, it is not. That
is what follows.

1. **The seam solves switching, which is the expensive half.** Anyone already
   writing `@vercel/sandbox` has paid the learning cost, the integration cost and
   the mental model. Repointing at another implementation is one string. The cost
   of moving is therefore not "adopt a new sandbox" but "change a URL". A
   competitor with a proprietary API has to build the product *and* the migration
   path; an implementation of the same wire contract only has to build the
   product.
2. **Awareness is the cheap half, and it is the only half the substitute has to
   buy.** State it plainly: the incumbent's documentation will never mention the
   alternative. So the substitute's problem is attention, not friction — and the
   exchange rate is extreme, because one unit of attention converts at near-zero
   friction. The SDK has already done the persuading; the substitute is not
   asking the buyer to accept a new interface, only a new address.
3. **The inversion: the incumbent's client is the substitute's regression suite.**
   `make conformance` (`Makefile:138-186`) drives the unmodified SDK against this
   implementation, and the SDK's own zod validators are the oracle (§2, §16.10:
   the schema is never transcribed, only checked). Every release the incumbent
   ships is therefore a compatibility test the substitute did not write and
   cannot drift from — the substitute inherits the incumbent's own quality gate
   rather than having to construct one.
4. **Documentation outlives code.** A published page that says "set `baseUrl`" is
   an advertisement for any implementation of the contract: indexed, mirrored,
   quoted. The page can be deleted; the copies cannot. This is the irreversibility
   argument of §17.9 item 6 turned on the documentation rather than the code, and
   it is the milder form — a doc page is easier to copy than a repository and
   harder to retract cleanly.
5. **The exposure, stated rather than omitted.** The substitute depends on the
   incumbent's contract, so a contract change breaks it. That is real and is not
   softened here. Three things make it survivable rather than fatal: detection is
   one command (`make conformance`); the fix lands on the substitute's
   maintainers, not on the user who only changed a URL; and §17.9 item 6 already
   concludes that a wire-contract change is self-harming for the incumbent
   because it strands every user who set `baseUrl`. The incumbent **can** still
   change the contract — §17.9's falsifier names that as the response that would
   defeat the acquisition analysis, and nothing here contradicts it. What is
   claimed is only that the change costs the incumbent more than it costs the
   substitute's maintainers, not that it is unavailable.
6. **The asymmetry, labelled as an estimate.** The code is small enough that
   maintaining it is **estimated** at under two hours per month. There is no
   measurement of this anywhere in the repository and none is implied. The
   project, by contrast, is a function of adoption: issues are unbounded, the
   artifact is not. That is the honest asymmetry, and it is the one thing that
   genuinely breaks the estimate — the maintenance number holds only while
   nobody is using it.

So the seam is not a favour from the incumbent and not a hint of intent. It is a
published interface, and a published interface is a distribution channel for
anyone who implements it. That is the ground §17.9's cap stands on: the price of
the licence is anchored to maintaining a fork precisely because the address is
swappable and the oracle is the incumbent's own client.
