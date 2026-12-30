<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/aiboxd-logo-light.svg">
    <img src="docs/assets/aiboxd-logo.svg" alt="aiboxd" width="320">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/VKR-Software-Foundation/aiboxd/releases"><img alt="Latest release" src="https://img.shields.io/github/v/tag/VKR-Software-Foundation/aiboxd?sort=semver"></a>
  <a href="LICENSE"><img alt="License: AGPL-3.0-only" src="https://img.shields.io/badge/license-AGPL--3.0--only-blue"></a>
  <a href="https://www.npmjs.com/package/ai"><img alt="AI SDK version on npm" src="https://img.shields.io/npm/v/ai?label=ai%20SDK"></a>
  <a href="https://www.npmjs.com/package/@vercel/sandbox"><img alt="@vercel/sandbox version on npm" src="https://img.shields.io/npm/v/@vercel/sandbox?label=%40vercel%2Fsandbox"></a>
  <a href="https://go.dev/dl/"><img alt="Go 1.27.5" src="https://img.shields.io/badge/Go-1.27.5-00ADD8"></a>
  <img alt="Platforms: amd64, arm64" src="https://img.shields.io/badge/platform-amd64%20%7C%20arm64-lightgrey">
  <a href="https://github.com/VKR-Software-Foundation/aiboxd/actions/workflows/sdk-drift.yml"><img alt="sdk-drift workflow status" src="https://github.com/VKR-Software-Foundation/aiboxd/actions/workflows/sdk-drift.yml/badge.svg"></a>
</p>

**The AI SDK's agent sandbox, running a microVM you own.**

`aiboxd` is a daemon that gives an **AI SDK agent** its execution backend. Your
`generateText` / `streamText` tool loop keeps calling tools; the tools call
`@vercel/sandbox`; and that SDK points at your daemon instead of Vercel's API.
Every agent command then runs inside a **Firecracker microVM with its own
kernel**, not a container sharing yours.

The AI SDK is unchanged, the model is unchanged, the tools are unchanged. Only
`baseUrl` moves. That is the whole idea: **keep your agent, keep your model, own
the machine it runs on.** A sandbox here is a microVM behind a jailer with its own
network namespace, TAP and veth egress.

`AGPL-3.0-only` · `Go 1.27.5` · `@vercel/sandbox 5.4.1` · `ai 7.1.12` ·
`amd64/x86_64` · `arm64/aarch64`. Licensed **AGPL-3.0-only**. Copyright (C)
2026 VKR Foundation LLC. Author: Valentin Kostuykovskiy Ramanovich. The current
release is whatever the badge above names; see
[the releases page](https://github.com/VKR-Software-Foundation/aiboxd/releases).

## Table of Contents

* [The claim](#the-claim)
* [60-second path (no privileges)](#60-second-path-no-privileges)
* [Live demo (real guest)](#live-demo-a-full-lifecycle-on-a-real-guest)
* [Your AI SDK agent, on a real microVM](#your-ai-sdk-agent-on-a-real-microvm)
* [Installation](#installation)
* [Authentication](#authentication)
* [Verification](#verification)
* [Scope and Limitations](#scope-and-limitations)
* [Licence](#licence)

## The claim

- **Wire-compatible.** The unmodified `@vercel/sandbox` `5.4.1` SDK points at
  `aiboxd` instead of Vercel. No SDK fork, no client change, no tool rewrite.
- **Measured, not asserted.** The conformance suite runs the real SDK's own zod
  validators as the oracle, over nine steps.
- **Guest exit status passes through.** `runCommand` returns the guest's real
  exit code. An agent tool that fails is a failing exit code, not an error
  swallowed into a log.

## 60-second path (no privileges)

No root, no Firecracker, no VM assets, no model key. This brings up the daemon
and the full HTTP and CLI surface against in-memory doubles, so you can see the
wire contract immediately:

```sh
cd aiboxd
go build -o aiboxd ./cmd/aiboxd
./aiboxd run -backend=fake -http 127.0.0.1:8081 -auth-token dev-token
```

In another shell, the CLI is a client of that daemon:

```sh
export AIBOXD_HTTP=127.0.0.1:8081 AIBOXD_AUTH_TOKEN=dev-token

id=$(aiboxd create -image alpine:3.20 2>/dev/null)   # the id alone on stdout;
                                                     # "created ..." goes to stderr
aiboxd exec "$id" -- echo hello
aiboxd stop "$id"
```

`$id` is the whole handle: every verb takes it. On a fresh daemon:

```console
$ aiboxd create -image alpine:3.20
sb-1
$ aiboxd exec sb-1 -- echo hello
hello
$ aiboxd exec sb-1 -- /bin/sh -c 'exit 7'; echo $?
7
```

Then prove the **SDK** rather than the CLI. The unmodified `@vercel/sandbox`
`5.4.1` runs against this daemon with its own zod validators as the oracle, and
the transcripts are in [docs/VERIFICATION.md](docs/VERIFICATION.md).

> **`fake` is a development stub, not the product.** Against it your commands
> never execute: output is a fixed script, `hello` and exit 0 on the first
> command, exit 7 on the second, argument-blind. Five routes answer `501`
> because each needs a guest (`fs/write`, `fs/read`, `fs/mkdir`, `stdin`,
> `cmd/{cmdID}/kill`), and an agent that writes files or reads output will
> refuse it outright. It proves the wire contract in a minute. For a real agent
> in a real guest, see
> [Your AI SDK agent, on a real microVM](#your-ai-sdk-agent-on-a-real-microvm).

## Live demo: a full lifecycle on a real guest

This is the same lifecycle against `-backend=real`: root, KVM and the VM
assets installed. Run it once installed, not on a first checkout.

```
$ aiboxd create -image alpine:3.20
sb-OYEOIFEW55B7ARRM
created sb-OYEOIFEW55B7ARRM: session=sess_sb-OYEOIFEW55B7ARRM status=running image=alpine:3.20

$ aiboxd exec sb-OYEOIFEW55B7ARRM -- /bin/sh -c 'uname -a'
Linux sb-OYEOIFEW55B7ARRM 6.18.62 #1 SMP Tue Nov 17 12:01:13 UTC 2026 x86_64 Linux

$ aiboxd exec sb-OYEOIFEW55B7ARRM -- /bin/sh -c 'exit 7'
$ echo $?
7

$ aiboxd stop sb-OYEOIFEW55B7ARRM
stopped sb-OYEOIFEW55B7ARRM: session=sess_sb-OYEOIFEW55B7ARRM status=stopped
```

The `uname -a` line is the guest's own kernel: `6.18.62` is the `-kernel`
image, and the sandbox id is sent as the guest's hostname. The `exit 7`
line is the exit-code passthrough above, from a real command that really failed.

Sandbox ids on `-backend=real` are random, not sequential: `sb-` followed by
sixteen base32 characters, generated by `crypto/rand` so a restarted daemon never
reuses a name a surviving artifact directory could collide with. Every run prints
a different id; substitute your own wherever this transcript says
`sb-OYEOIFEW55B7ARRM`. The `fake` backend is the one that hands out `sb-1`,
`sb-2`, … in order. The full lifecycle, with `list`/`get` and every step of a
real run, is in [docs/END_TO_END_RUN.md](docs/END_TO_END_RUN.md).

## Your AI SDK agent, on a real microVM

An agent is a model loop plus tools. The model decides, and the tool executes.
`aiboxd` is what the tool executes on, and it is a **microVM with its own
kernel**, not a shared-kernel container.

The three packages are related, and the relation is the whole story:

- **`ai`** is the loop: `generateText`, `streamText`, tools, `stopWhen`.
- **`@vercel/sandbox`** is the execution client a tool's `execute` body calls:
  `Sandbox.create`, `runCommand`, `fs`.
- **`@ai-sdk/sandbox-vercel`** is the AI SDK's sandbox integration. It *depends
  on* `@vercel/sandbox` (`^3.9.0 || ^4.0.0 || ^5.0.0`, so this repo's `5.4.1` is
  in range); there is no separate runtime behind it.

`aiboxd` implements the wire contract at the bottom of that stack. The AI SDK is
unchanged, the sandbox client is unchanged, the model is unchanged. One option
moves: `baseUrl`.

```js
import { generateText, jsonSchema, stepCountIs, tool } from "ai";
import { Sandbox } from "@vercel/sandbox";

const sandbox = await Sandbox.create({
  baseUrl: process.env.AIBOXD_URL,       // aiboxd, not Vercel
  token: process.env.AIBOXD_AUTH_TOKEN,
  teamId: "team_dummy",                  // required even with a custom baseUrl
  projectId: "prj_dummy",                // required even with a custom baseUrl
  image: "vercel/sandbox/universal:latest",
  timeout: 120_000,
});

const run = tool({
  description: "Run a shell command in the sandbox and return its exit code and stdout.",
  inputSchema: jsonSchema({              // `inputSchema`, not `parameters`
    type: "object",
    properties: { cmd: { type: "string" }, args: { type: "array", items: { type: "string" } } },
    required: ["cmd"],
  }),
  execute: async ({ cmd, args }) => {
    const finished = await sandbox.runCommand({ cmd, args: args ?? [], timeoutMs: 20_000 });
    return { exitCode: finished.exitCode, stdout: await finished.stdout() };
  },
});

const { text } = await generateText({
  model: yourModel,                      // any model; the demo uses an OpenAI-compatible one
  prompt: "Write a haiku about microVMs to /vercel/sandbox/haiku.txt, then check it.",
  tools: { run },
  stopWhen: stepCountIs(8),              // `stopWhen`, not `maxSteps`
});
```

Every `run` call executes inside the guest, and its exit status reaches your
tool unchanged; a failing agent command is a failing exit code, never an error
swallowed into a log.

**This is measured, not illustrated.** `demo/agent-loop` drives that exact loop
with a real model and has a real agent write a 441-byte file into a real guest.
It **refuses** `-backend=fake` by name, because against the stub a run only looks
like success. Transcripts: [docs/VERIFICATION.md](docs/VERIFICATION.md).

## Why aiboxd

An agent can plan, but it has to *run* somewhere. In the AI SDK that somewhere
is a tool, and the tool's body is a sandbox call: `Sandbox.create`,
`runCommand`, `fs.writeFile`, `fs.readFile`, stdin, stop. Those calls are good,
and the only thing you cannot do with them is choose the machine. `aiboxd`
keeps the calls and replaces the machine.

- The isolation is a real kernel boundary, not a shared one: the guest runs the
  Kata Containers agent inside a microVM behind a jailer.
- The guest's exit status reaches the caller unchanged; `exec` exits `1` only
  when `aiboxd` itself failed to start the command.
- The machine is yours end to end: no vendor account, no per-sandbox billing, and
  no command output leaving the host.

Beyond the wire suite, the real-guest half has run against a booted microVM:
the full sandbox lifecycle through `Sandbox.runCommand`, file writes and reads
through `Sandbox.fs`, and a resume that keeps its disk across a guest reboot. A
real model has also driven a real guest end to end. Full transcripts and evidence
are in [docs/VERIFICATION.md](docs/VERIFICATION.md); the recorded SDK traffic is
in [conformance/FINDINGS.md](conformance/FINDINGS.md).

Who it is for:

- **Existing `@vercel/sandbox` apps, pointed at a machine you control.** Change
  `baseUrl`, `token`, `teamId` and `projectId`; no rewrite of command, file or
  stdin code.
- **CI and agent runners that need real exit codes.** A failing command is a
  failing exit status the harness can branch on, not a `200` with bad news in a
  log line.
- **Self-hosted agent sandboxes where data must not leave your network.** The
  daemon, the microVMs and the OCI artifact cache are on your host; the only
  outbound traffic is the OCI registry pull for the image you choose.

## Relationship to Vercel Sandbox

`aiboxd` implements the wire contract spoken by `@vercel/sandbox` (the execution
client), not the Vercel REST API. The conformance suite proves this against the
unmodified SDK.

The route table covers what that SDK calls: create, get, list, delete, update,
fork, run command (streaming and detached), stdin with offset resume, command
kill, the command finish and log-recovery endpoints, `fs/write`, `fs/read`,
`fs/mkdir`, stop, session list, and the snapshot lifecycle. Two routes are
registered but **refuse by name**: `extend-timeout` and `network-policy` answer
a typed `400 unsupported_parameter`, because `aiboxd` has neither a session
timeout to extend nor a per-session network policy to set. They refuse rather
than `404`, so the reason is visible. `interactive` returns a real, dialable
WebSocket URL, but the PTY behind it is not implemented and the socket closes
with a truthful not-implemented message.

### A route is an address, not a served endpoint

Every declared port produces one entry in the sandbox's `routes` array, and
`sandbox.domain(3000)` returns the URL for one of them. That URL is an address
`aiboxd` computes from its own host and the declared port: it reports where the
port would be reachable, and that is all it does.

No traffic is proxied, forwarded or tunnelled to the guest port. Nothing
listens behind that URL, so `curl` against it fails rather than reaching a
process inside the sandbox. Serving those ports is outside what `aiboxd` does.
This is a deliberate boundary of the project, not a gap waiting to be filled.
It is stated here because the SDK's preview-URL idiom otherwise reads as a
promise.

**Technical clarification.**
[`@vercel/sandbox`](https://www.npmjs.com/package/@vercel/sandbox) is Vercel's
execution client (the Sandbox SDK in JS/TS, with a Python twin
`vercel-sandbox`), and it is what `aiboxd` implements. `@vercel/sdk` is a
generated REST client for the Vercel platform whose only dependency is `zod`:
no runtime, no execution engine. `vercel/ai` (the AI SDK) is model calling,
streaming and tool loops; its `@ai-sdk/sandbox-vercel` integration depends on
`@vercel/sandbox`, so there is no separate sandbox engine behind that package.

The compatibility claim is bounded to the `@vercel/sandbox` client: the Vercel
REST API is a larger surface than that client uses, and `aiboxd` does not claim
it.

`aiboxd` is not a Vercel product, is not affiliated with Vercel, and is not a
hosted service. It is a daemon you run and operate yourself.

## Where things live

The rest of this document is long because the wire contract is detailed. This is
the map.

| path | what is in it |
|---|---|
| `aiboxd/` | the Go daemon: hexagonal ports and adapters, and the HTTP adapter for the `@vercel/sandbox` wire contract |
| `conformance/` | the wire-contract proof: the real SDK run against this daemon, plus `FINDINGS.md` |
| `docs/` | `VERIFICATION.md` (evidence), `FEASIBILITY.md` (research), `OPERATIONS.md` (flags, install, startup) |
| `demo/` | the Firecracker/Kata experiments the daemon was extracted from |
| `packaging/` | Debian and Arch packaging templates and the pinned asset manifest |

| you want | read |
|---|---|
| a real microVM, as root | [Quick Start](#quick-start), then [Installation](#installation) |
| the wire contract, route by route | [docs/HTTP_API.md](docs/HTTP_API.md) |
| every flag, hardening, startup | [docs/OPERATIONS.md](docs/OPERATIONS.md) |
| the CLI verbs in full | [aiboxd/README.md](aiboxd/README.md#driving-a-running-daemon) |
| what is proven, and how | [Verification](#verification) |
| the honest envelope | [Scope and Limitations](#scope-and-limitations) |
| the architecture and its seven constraints | [aiboxd/README.md](aiboxd/README.md) |

## Quick Start

Two backends. Both are described here; the zero-privilege one comes first because
you can run it before deciding anything. `-backend=fake` (the default) wires
in-memory doubles and needs no root, Firecracker or network. `-backend=real` is
the tool: it wires Firecracker, the jailer, netns/TAP, veth egress and the Kata
agent, and runs each sandbox as a microVM.

### Fake backend (no privileges)

`-backend=fake` runs on any host with no root, no Firecracker and no network
when you pass `-auth-token` (or `AIBOXD_AUTH_TOKEN`); without a supplied token
`run` generates `/var/lib/aiboxd/token`, which needs root. It is what the
conformance gate uses. Build and run it:

```sh
cd aiboxd
go build -o aiboxd ./cmd/aiboxd

./aiboxd run -backend=fake -http 127.0.0.1:8081 -auth-token dev-token
# clients send AIBOXD_AUTH_TOKEN=dev-token; without a supplied token the daemon
# generates the root-owned 0600 file /var/lib/aiboxd/token
```

Under `-backend=fake` the command output is a scripted stub, not a shell (see
[Scope and Limitations](#scope-and-limitations)), so use the real backend when
you care what the command printed. For the client half of this path, see
[60-second path (no privileges)](#60-second-path-no-privileges) above.

### Real backend (Firecracker/Kata)

This is the half that needs root, KVM and the VM assets. `-backend=real` requires
all three, plus the required `-chroot-base` and `-cache-dir` (the installer
creates them under the state directory). See
[Installation](#installation) for prerequisites and the `run -backend=real`
command, and [aiboxd/README.md](aiboxd/README.md#vm-assets) for provisioning the
assets. Build the daemon:

```sh
cd aiboxd
go build -o aiboxd ./cmd/aiboxd
```

For the full lifecycle, see [the live demo](#live-demo-a-full-lifecycle-on-a-real-guest)
above.

## Installation

The [60-second path](#60-second-path-no-privileges) needs nothing but Go. What
follows is the real thing: a root-privileged Firecracker microVM serving the same
API.

**You need** root, `/dev/kvm`, `/dev/net/tun`, netns support, Firecracker and
the jailer; host tools `ip`, `nft` and/or `iptables`, `sysctl`,
`cp --reflink=always`, `mkfs.ext4` (>= 1.43.3) and `systemd`. Two directories
have **no default** (`-chroot-base` and `-cache-dir`), and `-cache-dir` wants
a reflink-capable filesystem (Btrfs, or XFS with `reflink=1`); ext4, overlayfs
and tmpfs cannot reflink, and startup warns then falls back to full copies.

Three commands take you from a checkout to a running service:

```sh
cd aiboxd
aiboxd assets fetch                       # five assets, ~138 MB, hash-verified
go build -o aiboxd ./cmd/aiboxd
sudo ./aiboxd install -assets-dir "$PWD/../assets" -binary "$PWD/aiboxd"
```

The `-assets-dir` operand is absolute on purpose: `sudo` runs from root's own
directory, so a relative default would look in the wrong tree and refuse. `$PWD`
is expanded by your shell *before* `sudo` runs. No build flags are needed: the
release version lives in one file the binary embeds, so `aiboxd version` reports
it from a plain `go build`.

`install` is idempotent, refuses invalid paths before writing anything, and ends
by enabling and restarting the unit. An existing `config.toml` is preserved
except for `assets-dir` (updated when it still holds a value an earlier install
recorded) and `backend` (written when you pass `-backend` explicitly). Every
other line and comment survives byte for byte. It creates the `aiboxd` group,
whose members can read the daemon's token and therefore hold a
**root-equivalent** credential, the same trust model as `docker`.

Then prove it on a real guest, end to end:

- **[docs/END_TO_END_RUN.md](docs/END_TO_END_RUN.md)**: thirteen steps on a live
  host: status, boot, list and get, exec, file transfer, egress, stop, resume,
  delete, and the two delete refusals.
- **[docs/OPERATIONS.md](docs/OPERATIONS.md)**: every flag, the install layout,
  hardening and capabilities, cgroups, startup and the chroot-base lock.
- **[packaging/README.md](packaging/README.md)**: Debian and Arch templates.
- Assets support **amd64/x86_64 and arm64/aarch64**, each with its own pinned
  hashes; `aiboxd assets` refuses any other, naming what it observed.

## Authentication

Every request must present `Authorization: Bearer <token>`; there is no
unauthenticated mode. Resolution order is `-auth-token`, then
`AIBOXD_AUTH_TOKEN`, then the config file, then the token file. The token file
path is configurable: `-token-file`, then `AIBOXD_TOKEN_FILE`, then the config
file's `token-file` key, defaulting to `/var/lib/aiboxd/token`. If none supplies
one, `run` generates 32 random bytes, persists them `0600` at that path
(creating the file needs root), prints only the path, and reuses the file
byte-for-byte on later starts. The file ends with a newline. The daemon never
trims the credential and compares it verbatim with a constant-time compare. It is
the *client* that strips surrounding whitespace when it reads the token file, so
the value on the wire carries no trailing newline; if you set the credential
yourself, send the exact bytes. A credential containing a space or tab is refused
as malformed rather than trimmed to match.
An explicitly empty token is an error, not "generate instead", and the value is
never logged. If the path is moved off
`/var/lib/aiboxd`, its directory must exist and be root-owned (the unit's
`StateDirectory=aiboxd` creates only `/var/lib/aiboxd`).

A live `aiboxd install` pre-creates `/var/lib/aiboxd/token` as `root:aiboxd`
mode `0640` (or fixes an existing token's owner and mode), so members of the
`aiboxd` group can run the client verbs without `sudo` or `AIBOXD_AUTH_TOKEN`;
the clients auto-discover `/etc/aiboxd/config.toml` and read the token file.
That convenience is privileged access: `aiboxd` group members can read the
token and therefore hold the daemon's full bearer credential, root-equivalent
API access, since the API creates and drives root-privileged sandboxes; treat
the group like `docker` and add only trusted users.
`sudo aiboxd ...` still works. `aiboxd status` is a read-only health check that
reports daemon state and exits 0 when it can confirm the daemon is healthy. It
probes the runtime lock file, and a lock left behind by a daemon that died
without releasing it makes it exit 1 rather than report a false OK, naming the
stale lock. A lock it can see but not open (the usual case for a non-root
caller outside the `aiboxd` group, where the lock is root-owned `0644`) is
reported as `held` with an unknown holder and still counts as healthy, because
an unreadable lock is not evidence that no daemon is running. Run it under
`sudo` or as a group member for an authoritative answer.

The SDK's `token` must therefore match exactly. The bundled CLI is laxer on its
own side only: it trims trailing whitespace off the token file it reads, so a
file ending in a newline still works.

### First sandbox from the SDK

The SDK needs a live `aiboxd`; `fs.writeFile` and `fs.readFile` require
`-backend=real` (they answer `501` under `fake`; see
[docs/HTTP_API.md](docs/HTTP_API.md#what-answers-501-and-why)). Set the two environment
variables the examples and gates use:

```sh
export AIBOXD_URL=http://127.0.0.1:8081
# Use the value passed to -auth-token / AIBOXD_AUTH_TOKEN (e.g. `dev-token`
# above). If the installer or `run` generated the token instead, read the file
# (root:aiboxd 0640 from a live install; `sudo cat` if you are not in the
# group. Group membership is privileged, see Authentication).
# `$(...)` strips the file's trailing newline.
export AIBOXD_AUTH_TOKEN="$(cat /var/lib/aiboxd/token)"
```

```js
import { Sandbox } from "@vercel/sandbox";

const sandbox = await Sandbox.create({
  baseUrl: process.env.AIBOXD_URL,       // aiboxd, not Vercel
  token: process.env.AIBOXD_AUTH_TOKEN,
  teamId: "team_dummy",                  // required even with a custom baseUrl
  projectId: "prj_dummy",                // required even with a custom baseUrl
  image: "vercel/sandbox/universal:latest",
  timeout: 120_000,
  ports: [3000],                         // declared ports get a route, see below
});

const finished = await sandbox.runCommand({
  cmd: "/bin/sh",
  args: ["-c", "uname -a"],
});
console.log(finished.exitCode, await finished.stdout());

await sandbox.fs.writeFile("/vercel/sandbox/hello.txt", "hello\n");
console.log(await sandbox.fs.readFile("/vercel/sandbox/hello.txt", "utf8"));

await sandbox.stop();
```

This matches `@vercel/sandbox` 5.4.1 as exercised by `conformance/fs-write.mjs`
and `conformance/guest.mjs`: `Sandbox.create` takes `baseUrl`, `token`,
`teamId`, `projectId`, `image` and `timeout`; `runCommand` takes
`{ cmd, args }`; `fs.writeFile(path, data)` resolves to `undefined`;
`fs.readFile(path, "utf8")` returns a string. The credential the SDK sends must
match the daemon's token byte-for-byte; the server trims nothing. The seam is
the SDK's `baseUrl` option; `VERCEL_SANDBOX_API_URL` also works as an env-var
seam without passing `baseUrl`, and without either the SDK really hits Vercel.
`teamId` and `projectId` are mandatory even with a custom `baseUrl` (the repo
uses literal dummies `team_dummy`, `prj_dummy`; the daemon checks the token, not
these ids). Install the SDK with `cd conformance && npm ci` (pins 5.4.1) or in
your own project.

## Usage

### Run the daemon

```sh
# fake backend (default): no root, no VM, no network.
aiboxd run -backend=fake -http 127.0.0.1:8081 -auth-token dev-token

# real backend: root, assets installed, both paths required
sudo aiboxd run -backend=real \
  -chroot-base=/var/lib/aiboxd/jail \
  -cache-dir=/var/lib/aiboxd/cache \
  -http 127.0.0.1:8081 \
  -dns 192.0.2.53   # replace with a reachable upstream resolver on your host
```

On a systemd-resolved host `/etc/resolv.conf` usually holds only
`nameserver 127.0.0.53`, which is unreachable from a sandbox netns; `aiboxd`
falls back to `/run/systemd/resolve/resolv.conf` and uses its non-loopback
upstreams. Loopback passed explicitly through `-dns`, `AIBOXD_DNS` or the config
is refused with a named error rather than silently upgraded.

### First sandbox from the CLI

A daemon-client verb takes the sandbox id and talks to the daemon over HTTP, so
new terminals and re-runs all see the same sandbox. The verbs, in order:

```sh
aiboxd create -image alpine:3.20                 # prints the id alone on stdout
aiboxd exec sb-1 -- /bin/sh -c 'uname -a'        # streams; exits with the guest's status
aiboxd fs write sb-1 /work/hello.txt < hello.txt # fs read/write/mkdir need -backend=real
aiboxd stop sb-1
aiboxd start sb-1                                # resume a stopped one; its disk is kept
aiboxd delete sb-1                               # -force for a running one
```

`aiboxd completion bash|zsh|fish` prints a completion script; it is not listed
in the sequence above because it talks to no daemon.

For what those verbs print on a live guest, see
[Live demo: a full lifecycle on a real guest](#live-demo-a-full-lifecycle-on-a-real-guest) above.

The address is `-http`, then `AIBOXD_HTTP`, then the config file, then
`127.0.0.1:8081`. The credential comes from `-auth-token`, then
`AIBOXD_AUTH_TOKEN`, then the config, then the token file. `list -q` prints bare
ids; `list -json` and `config set -json` print the daemon's own response. The
`-json` flag is per-verb, not global; `aiboxd <verb> -h` says whether a verb
accepts it. On failure the CLI prints the daemon's own code and message
(`FAILED: not_implemented: …`, `FAILED: sandbox_not_found: no sandbox named sb-9`)
rather than an HTTP status. The one thing it hides is router plumbing: a
request for a path that does not exist, or a method a path does not serve, is
reported as `daemon rejected the request`, so `no route for GET /v2/…` never
reaches you.

**[aiboxd/README.md](aiboxd/README.md#driving-a-running-daemon)** is the full
verb reference: detached commands with `-stdin`/`logs`, every `fs` flag, exit
codes, the `sandbox` group and its aliases, and shell completion for
bash/zsh/fish. The binary documents itself too: `aiboxd help`,
`aiboxd <command> -h`.

## Verification

Compatibility is measured, not asserted. The wire contract is proven against
`@vercel/sandbox` `5.4.1` (the exact pin in `conformance/package.json`, not a
caret range) with no changes to the SDK, and the real-guest half is proven by
separate gates against `-backend=real`: sandbox lifecycle, `runCommand`,
`fs.writeFile`/`fs.readFile`/`fs.mkdir`, and a resume that keeps its disk across
a guest reboot.

Transcripts, dates, negative-path assertions and caveats are in
[docs/VERIFICATION.md](docs/VERIFICATION.md); the wire-contract findings are in
[conformance/FINDINGS.md](conformance/FINDINGS.md).

## Scope and Limitations

Three limitations, stated up front. The full per-route scope is in
[docs/HTTP_API.md](docs/HTTP_API.md#scope-what-a-route-deliberately-does-not-do).

- **`fake` is the default, and its command output is a scripted stub.** It emits
  `hello\n`/exit 0, then exit 7, and never reads the command. It proves the wire
  contract, not that a shell ran.
- **`persistent:true` is `400 unsupported_parameter`.** A named refusal, not a
  hidden gap: `aiboxd` has no persistence to offer, and says so by name.
- **`interactive` returns a real WebSocket URL, but the PTY behind it is not
  implemented.** The socket upgrades and then closes with a truthful
  not-implemented message.

`-backend=real` needs root, KVM and the VM assets (`aiboxd assets fetch`);
`-chroot-base` and `-cache-dir` have no default. None of the limits above is
hidden in a footnote. A compatibility layer that quietly reports success is
worse than one that documents exactly where its proof stops.

## Development

### Maturity

The wire contract is proven against `@vercel/sandbox` `5.4.1`: the exact
version pinned in `conformance/package.json` (not a caret range), the version
the lockfile installs, and the one every capture in `conformance/` records.
Later SDK releases may drift and have not been validated. `aiboxd sdk latest`
reports the pin, the lockfile version and the registry's latest side by side,
so the drift is visible rather than discovered.

### Contributions

Issues and bug reports are welcome. They are read, and they are the reason the
limitations above are written down rather than discovered.

**Pull requests are not accepted**, and that is a licensing decision, not a
closed-door one. `aiboxd` is AGPL-3.0-only with a single copyright holder and no
CLA, which means every contribution would dilute the one thing that makes the
licence grant coherent: the Foundation able to state, without qualification,
what it owns and therefore what anyone else may do with it. The source is
complete and the operating terms are in the licence. Fork it, run it, modify it,
build on it. You need no permission for any of that.

## Licence

`aiboxd` is released under the **GNU Affero General Public License, version 3
only (AGPL-3.0-only)**. Copyright (C) 2026 VKR Foundation LLC. Author:
Valentin Kostuykovskiy Ramanovich. The full licence text is in [LICENSE](LICENSE);
third-party attributions, including the Apache-2.0 kata-agent bindings, are in
[NOTICE](NOTICE).
