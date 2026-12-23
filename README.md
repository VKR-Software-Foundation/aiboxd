# aiboxd

A self-hosted control plane that runs AI agent code in Firecracker microVMs and
exposes it over an HTTP API that is **wire-compatible with
[`@vercel/sandbox`](https://www.npmjs.com/package/@vercel/sandbox)**. Point the
official Vercel Sandbox SDK at an `aiboxd` daemon instead of Vercel's API and the
same SDK code runs your agent commands inside your own Kata Containers guest, on
your own hardware. Each sandbox is a microVM, not a container.

`AGPL-3.0-only` · `Go 1.27.5` · `@vercel/sandbox 5.4.1` · `amd64/x86_64` · `arm64/aarch64` —
Licensed **AGPL-3.0-only**. Copyright (C) 2026 VKR Foundation LLC. Author:
Valentin Kostuykovskiy Ramanovich.

## Table of Contents

* [Why aiboxd](#why-aiboxd)
* [Relationship to Vercel Sandbox](#relationship-to-vercel-sandbox)
* [60-second path (no privileges)](#60-second-path-no-privileges)
* [Where things live](#where-things-live)
* [Quick Start](#quick-start)
  * [Fake backend (no privileges)](#fake-backend-no-privileges)
  * [Real backend (Firecracker/Kata)](#real-backend-firecrackerkata)
* [Installation](#installation)
  * [Requirements](#requirements)
  * [VM assets](#vm-assets)
  * [Install the binary, unit and assets](#install-the-binary-unit-and-assets)
* [Authentication](#authentication)
* [Usage](#usage)
  * [Run the daemon](#run-the-daemon)
  * [First sandbox from the CLI](#first-sandbox-from-the-cli)
  * [Shell completion](#shell-completion)
  * [First sandbox from the SDK](#first-sandbox-from-the-sdk)
  * [Gates](#gates)
* [HTTP API](#http-api)
* [Configuration](#configuration)
  * [Flags](#flags)
  * [Validate a config file without a daemon](#validate-a-config-file-without-a-daemon)
  * [Change a config value without hand-editing TOML](#change-a-config-value-without-hand-editing-toml)
* [Verification](#verification)
* [Project Layout](#project-layout)
* [Status and Limitations](#status-and-limitations)
* [Development](#development)
  * [Maturity](#maturity)
  * [Contributions](#contributions)
* [Licence](#licence)

## Why aiboxd

`@vercel/sandbox` is a good client SDK: `Sandbox.create`, `runCommand`,
`writeFiles`, `fs.readFile`, stdin, stop. The only thing you cannot do with it is
choose where the code runs. `aiboxd` keeps the SDK and replaces the server.

- The wire contract is the SDK's, not a redesign of it. The same `Sandbox` calls
  marshal, validate and stream against a local daemon.
- Each sandbox is a Firecracker microVM behind a jailer, with its own network
  namespace, TAP and veth egress, running the Kata Containers guest agent.
- The guest's exit status reaches the caller unchanged. A failing agent command
  is a failing exit status, not an error rendered into a log.

The compatibility is not asserted here, it is measured. `conformance/` runs the
real, unmodified SDK against this daemon and its zod validators are the oracle;
see [conformance/FINDINGS.md](conformance/FINDINGS.md). It has also run against a
booted microVM: `make conformance-guest` (32/32 steps, including the stop/resume
and snapshot round-trips, every guest assertion through `Sandbox.runCommand`),
`make conformance-fs` (13/13, `Sandbox.fs.writeFile`, `fs.readFile` and
`fs.mkdir` checked by guest commands), `make agent-demo` (4 steps, a real model
wrote a 441-byte file into a real guest) and the `aiboxd/cmd/resume-spike`
harness (`PASS marker-persisted boot-id-changed exec-ok`). Full transcripts and
evidence are in [docs/VERIFICATION.md](docs/VERIFICATION.md). These gate names
are still invoked through `make`; they move to `aiboxd dev` when the Makefile is
retired.

Who it is for:

- **Existing `@vercel/sandbox` apps on your own hardware.** Change `baseUrl`,
  `token`, `teamId` and `projectId`; no rewrite of command, file or stdin code.
- **CI and agent runners that need real exit codes.** The guest exit status is
  passed through unchanged; `exec` exits `1` only when `aiboxd` itself failed to
  start the command.
- **Self-hosted agent sandboxes where data must not leave your network.** The
  daemon, the microVMs and the OCI artifact cache are on your host; the only
  outbound traffic is the OCI registry pull for the image you choose.

## Relationship to Vercel Sandbox

Three Vercel packages are routinely confused because their names rhyme. They are
unrelated pieces of software, and only one of them contains a sandbox runtime.

- **[`@vercel/sandbox`](https://www.npmjs.com/package/@vercel/sandbox) is that
  one, and it is what `aiboxd` implements.** It is Vercel's own Sandbox SDK in
  JS/TS (there is a Python twin, `vercel-sandbox`): it creates sandboxes, runs
  commands, moves files, and ships the client that drives a sandbox runtime.
- **`@vercel/sdk` is a different thing wearing a similar name.** It is a
  generated REST client for the Vercel platform whose only dependency is `zod`;
  it carries no runtime and no execution engine. It reaches a sandbox over the
  Vercel REST API rather than through the `@vercel/sandbox` client.
- **`vercel/ai` (the AI SDK) is model calling, streaming and tool loops.** Its
  `@ai-sdk/sandbox-vercel` package *depends on* `@vercel/sandbox` and wraps a
  native `Sandbox` so agent tools can execute inside it; the runtime is not in
  the AI SDK.

`aiboxd` implements the wire contract `@vercel/sandbox` speaks, so the official
SDK points at an `aiboxd` daemon instead of Vercel's API. That much is measured:
`conformance/` runs the real, unmodified `@vercel/sandbox` `5.4.1` against this
daemon and treats its zod validators as the oracle.

The route table covers what that SDK calls — create, get, list, delete, update,
fork, run command (streaming and detached), stdin with offset resume, command
kill, the command finish and log-recovery endpoints, `fs/write`, `fs/read`,
`fs/mkdir`, stop, session list, and the snapshot lifecycle. Two routes are
registered but **refuse by name**: `extend-timeout` and `network-policy` answer a
typed `400 unsupported_parameter`, because `aiboxd` has neither a session timeout
to extend nor a per-session network policy to set. They refuse rather than
`404`, so the reason is visible. `interactive` returns a real, dialable WebSocket
URL, but the PTY behind it is not implemented and the socket closes with a
truthful not-implemented message.

The compatibility claim is bounded to the `@vercel/sandbox` client. The Vercel
REST API is a larger surface than that client uses, and `aiboxd` does not claim
it.

### A route is an address, not a served endpoint

Every declared port produces one entry in the sandbox's `routes` array, and
`sandbox.domain(3000)` returns the URL for one of them. That URL is an address
`aiboxd` computes from its own host and the declared port: it reports where the
port would be reachable, and that is all it does.

No traffic is proxied, forwarded or tunnelled to the guest port. Nothing
listens behind that URL, so `curl` against it fails rather than reaching a
process inside the sandbox. Serving those ports is outside what `aiboxd` does —
this is a deliberate boundary of the project, not a gap waiting to be filled.
It is stated here because the SDK's preview-URL idiom otherwise reads as a
promise.

`aiboxd` is not a Vercel product, is not affiliated with Vercel, and is not a
hosted service. It is a self-hosted daemon you run on your own hardware.

## 60-second path (no privileges)

No root, no Firecracker, no VM assets. Two commands start a daemon and one drives
the CLI against it; the real SDK follows below. `-backend=fake` proves the wire
contract with in-memory doubles. Its command output is a scripted stub, not a
shell — exactly right for deciding whether this project is interesting, not
useful for learning what a command printed.

```sh
cd aiboxd
go build -o aiboxd ./cmd/aiboxd
./aiboxd run -backend=fake -http 127.0.0.1:8081 -auth-token dev-token
```

In another shell, the CLI is a client of that daemon:

```sh
export AIBOXD_AUTH_TOKEN=dev-token

id=$(aiboxd create -image alpine:3.20)   # prints the sandbox id alone on stdout
aiboxd exec "$id" -- /bin/sh -c 'uname -a'
aiboxd stop "$id"
```

To prove the *SDK* rather than the CLI, run the conformance gate, which pins
`@vercel/sandbox` `5.4.1` and runs the unmodified package against a fake daemon
on an ephemeral port. It needs Node (`>=22.19.0`) and `npm ci` in
`conformance/`:

```sh
aiboxd dev conformance
```

It prints nine `OK` lines (`Sandbox.create`, `routes`/`domain(3000)`, get, list,
`runCommand` twice, stop, the stopped/resume matrix, the snapshot round-trip)
and ends `9/9 steps OK`. To drive the SDK from your own code instead, see
[First sandbox from the SDK](#first-sandbox-from-the-sdk).

Five routes answer `501` under `fake` because they each need a guest — the
`/fs/` trio, `stdin` and `cmd/{cmdID}/kill`. The reason is in
[Status and Limitations](#status-and-limitations); running a real microVM is
the next section.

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
| the wire contract, route by route | [HTTP API](#http-api) |
| what is proven, and how | [Verification](#verification) |
| the honest envelope | [Status and Limitations](#status-and-limitations) |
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
[Status and Limitations](#status-and-limitations)), so use the real backend when
you care what the command printed. For the client half of this path, see
[60-second path (no privileges)](#60-second-path-no-privileges) above.

### Real backend (Firecracker/Kata)

This is the half that needs root, KVM and the VM assets. `-backend=real` requires
all three, plus the required `-chroot-base` and `-cache-dir` (the installer
creates them under the state directory). See
[Installation](#installation) for prerequisites and the `run -backend=real`
command, and [VM assets](#vm-assets) for provisioning the assets. Build the
daemon:

```sh
cd aiboxd
go build -o aiboxd ./cmd/aiboxd
```

A full lifecycle against a **real Firecracker/Kata VM** (`-backend=real`, as
root with the VM assets installed):

```
$ aiboxd list
NAME  STATUS   SESSION
sb-1  stopped  sess_sb-1
sb-2  stopped  sess_sb-2

$ aiboxd create -image alpine:3.20
sb-3
created sb-3: session=sess_sb-3 status=running image=alpine:3.20

$ aiboxd exec sb-3 -- /bin/sh -c 'uname -a'
Linux sb-3 6.18.62 #1 SMP Tue Nov 17 12:01:13 UTC 2026 x86_64 Linux

$ aiboxd exec sb-3 -- /bin/sh -c 'exit 7'
$ echo $?
7

$ aiboxd get sb-3
NAME        sb-3
STATUS      running
SESSION     sess_sb-3
PERSISTENT  false
CREATED     1797631167236
UPDATED     1797631167236

$ aiboxd stop sb-3
stopped sb-3: session=sess_sb-3 status=stopped
```

## Installation

### Requirements

- **Go** — `aiboxd/go.mod` declares Go 1.27.5.
- **Node `>=22.19.0`** (verified on v26.5.0) and npm with public-registry access
  for the conformance suites and demos. The daemon itself does not need Node.
- **`-backend=fake`** needs nothing else: no root, no Firecracker and no network
  when you pass `-auth-token` / `AIBOXD_AUTH_TOKEN`; with neither, `run` generates
  `/var/lib/aiboxd/token`, which requires root.
- **`-backend=real`** needs root and a host with KVM and network namespaces —
  `/dev/kvm`, `/dev/net/tun` and netns support — plus Firecracker and the
  jailer. Two directories have no default: `-chroot-base` and `-cache-dir`.
  Put `-cache-dir` on a reflink-capable filesystem — Btrfs, or XFS with
  `reflink=1`; ext4, overlayfs and tmpfs do not support reflink. Startup probes
  the cache directory and warns when it cannot reflink; per-sandbox disks then
  fall back to full copies. A read-only or unwritable cache directory still
  fails the probe with the underlying I/O error. `sudo` is needed for privileged
  commands; asset paths resolve against `-assets-dir` (an absolute root), not the
  working directory, so privileged commands do not depend on the CWD.
- **`-backend=real` runtime tools.** The daemon invokes host tools at runtime:
  `ip` (`iproute2`) for netns, veth, TAP and route lookup; `nft` and/or
  `iptables` (`nftables`, `iptables`) for egress NAT — nft is preferred and
  iptables is the fallback; `sysctl` (`procps-ng` on Arch, `procps` on Debian) for
  forwarding and proxy-ARP; `cp --reflink=always` (`coreutils`) for per-sandbox
  disk reflinks (falling back to `cp --reflink=never` full copies when reflink is
  unsupported); `mkfs.ext4` (`e2fsprogs >= 1.43.3`) for packing OCI layers into
  ext4 artifacts; and `systemd` for the unit.
- **Architecture.** The pinned VM assets support **amd64 / x86_64 and
  arm64 / aarch64**: Firecracker ships x86_64 or aarch64 binaries and the Kata
  archive is amd64 or arm64, each with its own pinned hashes. `aiboxd assets`
  selects the release spelling and hashes for the host architecture and refuses
  any other with an error naming the observed and supported architectures.
  Packaging metadata, CI and real arm64 bring-up remain separate follow-ups.
- **Packaging templates.** `packaging/` holds Debian (`packaging/debian/`) and
  Arch (`packaging/arch/PKGBUILD`) templates with a pinned asset manifest
  (`packaging/assets.sha256`) and a runtime-dependency list; see
  [packaging/README.md](packaging/README.md). They are templates, not a tested
  package build, and stage assets at build time (no post-install network).

Build the daemon:

```sh
cd aiboxd
go build -o aiboxd ./cmd/aiboxd
```

### VM assets

`-backend=real` needs five installed assets (~138 MB) produced from four
downloadable files; `assets/` is gitignored. From the repo root:

```sh
aiboxd assets fetch    # download, verify, extract and carve every asset
aiboxd assets status   # read-only: present/absent, hash-match/mismatch
aiboxd assets verify   # read-only: offline hash check, no network, no writes
```

`-dir` names the tree to work on and defaults to `assets` relative to the
working directory, so run these from the repo root or pass
`aiboxd assets -dir /path/to/assets status`. `fetch` is the only verb that
writes or needs the network; `verify` is strictly offline, and `clean` removes
what `fetch` produced.

`aiboxd assets fetch` verifies every asset against a hash pinned in the code
for the host architecture (amd64/x86_64 or arm64/aarch64); the installed layout
is the same on both. The erofs rootfs is carved out of partition 1 of
`kata-containers.img` by the provisioner. Each installed asset is written to a temp file, `fsync`'d, renamed
into place, and its destination directory is `fsync`'d — so an interrupted fetch
cannot leave a half-written file under a final name. `aiboxd assets status` and
`aiboxd assets verify` are read-only. See
[aiboxd/README.md](aiboxd/README.md#vm-assets) for the file table and provenance.

### Install the binary, unit and assets

The binary is self-contained and installs itself; no build system is needed
once it exists. Build as yourself first, then install as root, passing the
built binary explicitly:

```sh
# 1. build, as yourself
cd aiboxd
go build -ldflags "-X aiboxd/internal/adapters/inbound/cli/versioncmd.Version=0.1.0" -o aiboxd ./cmd/aiboxd

# 2. install, as root, passing absolute paths
sudo ./aiboxd install -assets-dir "$PWD/../assets" -binary "$PWD/aiboxd"
```

Two things make the long form necessary rather than fussy:

- **The elevated command does not keep your working directory.** `sudo` and
  `pkexec` start the command in root's own directory, so a relative path
  resolves somewhere you are not looking. `-assets-dir` defaults to `assets`,
  and left at the default the installer looks under root's directory, finds
  nothing and refuses with `the asset tree assets/ is incomplete` — even when
  the tree is present in the directory you are standing in. The `$PWD` in the
  command above is expanded by *your* shell before `sudo` runs, so both
  operands arrive absolute. Absolute paths are the fix; permission is not the
  problem here, and root can usually read the checkout fine.
- **`-X ...versioncmd.Version` is what stamps the release.** `aiboxd version`
  prints the version compiled into the binary, and without the flag that is the
  development default rather than the version you intended to ship. `make` used
  to inject this for you; the invariant that every build of `cmd/aiboxd` passes
  LDFLAGS still holds, so keep the `-ldflags` when you build.

Building as yourself and handing root a finished binary is still the right
split, for two independent reasons: a `go` installed for one user is not on
root's `PATH`, so root cannot build; and it keeps the privileged step to
copying files rather than running a toolchain.

To stage a tree without touching the host (packaging, inspection), add
`-destdir`:

```sh
sudo ./aiboxd install -destdir /tmp/stage -prefix /usr -assets-dir "$PWD/../assets" -binary "$PWD/aiboxd"
```

A live install (no `-destdir`) ends by enabling and restarting the service.

`aiboxd install` takes the layout flags (`-prefix`, `-destdir`,
`-assets-prefix`, `-assets-dir`, `-unitdir`, `-configdir`, `-binary`) and also
accepts `-state-dir`, `-log-file` and `-backend` (`fake` default, or `real`;
any other value is refused). Its defaults are the layout `make install` used:
`-prefix /usr/local`, `-unitdir <prefix>/lib/systemd/system`,
`-configdir /etc/aiboxd`, `-assets-prefix /usr/share/aiboxd/assets`,
`-assets-dir assets`. With no `-binary`, `aiboxd install` installs the
executable that is running the command; the systemd unit template is embedded in
the binary, so neither needs a checkout beside it. Because `-unitdir` is derived
from `-prefix`, a `-prefix` install puts the unit under the same prefix as the
binary. It does not fetch assets: run `aiboxd assets fetch` and
`aiboxd assets verify` first. What it installs:

| what | where |
|---|---|
| binary (0755) | `<destdir>/<prefix>/bin/aiboxd` |
| systemd unit | `<destdir>/<prefix>/lib/systemd/system/aiboxd.service`, generated from the embedded `aiboxd/contrib/aiboxd.service` (`aiboxd/contrib/embed.go`) with `<BINARY>`, `<CONFIG_PATH>` and `<ASSETS_DIR>` substituted with the live paths |
| config example (0644) | `<destdir>/<configdir>/config.toml.example` (default `/etc/aiboxd`) |
| config file (0644) | `<destdir>/<configdir>/config.toml`, written on first install only when absent and never overwritten; the unit reads this path |
| the five assets (~138 MB) | `<destdir><assets-prefix>/` (default `/usr/share/aiboxd/assets`) |
| state directory (0755) | `<destdir><state-dir>/` with `jail/` and `cache/` subdirectories (`<state-dir>` defaults to `/var/lib/aiboxd`) |

`-assets-dir` is the source tree `install` copies from (default `assets`);
`-assets-prefix` is where the five files land. The daemon's own `-assets-dir`
defaults to `/usr/share/aiboxd/assets`. `-chroot-base` and `-cache-dir` are
daemon flags with no default; `install` creates `<state-dir>/jail` and
`<state-dir>/cache` and writes active `token-file`, `chroot-base`, `cache-dir`,
`assets-dir` and `[log] file` keys into the generated config, along with
`backend = "fake"` or `"real"` from `-backend`. `install` is idempotent and fails
loudly before writing anything if any of the five assets is absent, but it only
`Lstat`-checks presence — it does not hash-verify them. Run
`aiboxd assets verify` first to refuse stale or corrupted assets.
`-state-dir` (default `/var/lib/aiboxd`) and `-log-file` (default
`/var/log/aiboxd.log`) set those paths. All layout paths (`-prefix`, `-unitdir`,
`-configdir`, `-assets-prefix`, `-state-dir`, `-log-file`) must be absolute,
clean, non-root paths without `..` segments or quotes, backslashes and control
characters, and must resolve inside `-destdir` when it is set; invalid values
are refused before any write. `install` creates the state, jail and cache
directories (0755) through its filesystem seam, refusing a symlinked component
under `-destdir`. An existing `config.toml` is never overwritten, so these flags
only affect the first install's file and the always-written example.

A live install (no `-destdir`) also creates the `aiboxd` group (idempotently,
with `groupadd --force`), pre-creates `<state-dir>/token` as `root:aiboxd` mode
`0640` (or fixes an existing file's owner and mode while preserving its
contents), prints a `sudo usermod -aG aiboxd <user>` instruction on every live
install (joining the group is the one-time step; then re-login or `newgrp
aiboxd`), and enables and restarts the service:
`systemctl enable <unit path>`, `systemctl daemon-reload`, then
`systemctl restart aiboxd.service`. A missing `groupadd` or `systemctl` warns
and continues; any other failure fails the install. **`aiboxd` group membership
is privileged:** members can read `/var/lib/aiboxd/token` and so hold the
daemon's full bearer credential — root-equivalent API access, since the API
creates and drives root-privileged sandboxes. Treat it like the `docker` group
and add only trusted users. `-destdir` skips all of these live steps — no
systemd, group or token work, and no root required — so packaging stages files
only; a package that wants group access must create the `aiboxd` group itself
and set the token `root:aiboxd` mode `0640`.

`make uninstall` stops and disables `aiboxd.service` first on a live system,
removes the eight installed files (the binary, unit, config example and five
assets), then runs `systemctl daemon-reload`; a `-destdir` uninstall makes no
systemctl calls. It keeps an existing `config.toml`, the state directory and
the log, and the `aiboxd` group is intentionally left in place.
`aiboxd install` and `aiboxd uninstall` are the same steps the `make` targets
wrap, and both take the layout flags directly.

Why the install is split into an unprivileged build and a privileged install:
a build system cannot be what installs a self-contained binary. A `go`
installed for one user is not on root's `PATH`, so root cannot build; and the
elevated command does not inherit your working directory, so a spec written as
relative paths breaks the moment it is elevated. A privileged step that reaches
into the build tree therefore fails on exactly the hosts you most want to
install on. Building as yourself and handing root a finished binary, addressed
by absolute paths, means the privileged half needs nothing but the binary and
the asset tree.
`aiboxd uninstall --purge` (or `make uninstall-purge`)
additionally removes `<configdir>/config.toml` (default
`/etc/aiboxd/config.toml`), the state directory recursively (token, jail,
cache) and the log file; the state directory and log file default to
`/var/lib/aiboxd` and `/var/log/aiboxd.log`, and `uninstall -state-dir` /
`-log-file` override them (the `make` wrapper uses the defaults). Relative,
root, `..` and TOML-unsafe paths are refused before any removal, and every
installed path and purge target must resolve inside `-destdir` when it is set.
Symlinked components under `-destdir` are refused during purge. Every removal
honors `-destdir`, the asset root and parent directories are kept, missing
paths are ignored, and symlinks are removed as links without traversal.
`-config` is accepted but ignored, so purge uses `-configdir`, `-state-dir`,
`-log-file` and the defaults and does not discover custom log or state paths
from a config file. The `aiboxd` group is left in place even with `--purge`.
Each file `install`
writes goes through a temp file in the destination directory, `fsync`, rename,
then a destination-directory `fsync`; a symlink is replaced atomically the same
way (the directory `fsync` ignores `EINVAL`/`ENOTSUP`).

## Authentication

Every request must present `Authorization: Bearer <token>`; there is no
unauthenticated mode. Resolution order is `-auth-token`, then
`AIBOXD_AUTH_TOKEN`, then the config file, then the token file. The token file
path is configurable: `-token-file`, then `AIBOXD_TOKEN_FILE`, then the config
file's `token-file` key, defaulting to `/var/lib/aiboxd/token`. If none supplies
one, `run` generates 32 random bytes, persists them `0600` at that path
(creating the file needs root), prints only the path, and reuses the file
byte-for-byte on later starts. The file ends with a newline. The daemon never
trims the credential and compares it verbatim with a constant-time compare, so
clients must send the exact value; a credential containing a space or tab is
refused as malformed rather than trimmed to match, so a trailing newline read
from the token file must be stripped by the client, not trusted to the server.
An explicitly empty token is an error, not "generate instead", and the value is
never logged. If the path is moved off
`/var/lib/aiboxd`, its directory must exist and be root-owned (the unit's
`StateDirectory=aiboxd` creates only `/var/lib/aiboxd`).

A live `aiboxd install` pre-creates `/var/lib/aiboxd/token` as `root:aiboxd`
mode `0640` (or fixes an existing token's owner and mode), so members of the
`aiboxd` group can run the client verbs without `sudo` or `AIBOXD_AUTH_TOKEN`;
the clients auto-discover `/etc/aiboxd/config.toml` and read the token file.
That convenience is privileged access: `aiboxd` group members can read the
token and therefore hold the daemon's full bearer credential — root-equivalent
API access, since the API creates and drives root-privileged sandboxes; treat
the group like `docker` and add only trusted users.
`sudo aiboxd ...` still works. `aiboxd status` is a read-only health check that
reports daemon state and exits 0 when healthy.

The SDK's `token` must therefore match exactly. The bundled CLI is laxer on its
own side only: it trims trailing whitespace off the token file it reads, so a
file ending in a newline still works.

## Usage

### Run the daemon

```sh
# fake backend (default): no root, no VM, no network.
# -auth-token keeps it runnable as a normal user; without one, `run` generates
# /var/lib/aiboxd/token, which requires root.
aiboxd run -backend=fake -http 127.0.0.1:8081 -auth-token dev-token

# real backend: root, assets installed, both paths required
sudo aiboxd run -backend=real \
  -chroot-base=/var/lib/aiboxd/jail \
  -cache-dir=/var/lib/aiboxd/cache \
  -http 127.0.0.1:8081 \
  -dns 192.0.2.53   # replace with a reachable upstream resolver on your host
```

`-config` may be written before or after the command:
`aiboxd -config /etc/aiboxd/config.toml run` and
`aiboxd run -config /etc/aiboxd/config.toml` are equivalent. Precedence is
flag > environment > config file > default. `run` and `config` have no default
config path, and `AIBOXD_CONFIG` is never read; the daemon-client verbs and
`status` auto-discover `/etc/aiboxd/config.toml` when it exists and no explicit
`-config` is given (an explicit flag wins). `-http` is the API listen address;
empty runs the in-process demo instead. The five assets are found under
`-assets-dir` (default `/usr/share/aiboxd/assets`).

**DNS and the systemd-resolved trap.** The guest resolver list comes from
`-dns` (repeatable and comma-separated), else `AIBOXD_DNS`, else
`/etc/resolv.conf` with every `127.0.0.0/8` entry skipped; loopback is refused
from `-dns`, `AIBOXD_DNS` and the config file's `dns` with a named error
(`ErrSystemdResolvedStub`). On a systemd-resolved host `/etc/resolv.conf`
usually holds only `nameserver 127.0.0.53`, which is unreachable from a sandbox
netns; when `/etc/resolv.conf` yields only loopback nameservers, `aiboxd` falls
back to `/run/systemd/resolve/resolv.conf` and uses its non-loopback upstream
nameservers. If the fallback file is absent, unreadable or loopback-only,
startup fails with the existing error naming `/etc/resolv.conf` and the
`-dns`/`AIBOXD_DNS`/config remedy. Explicitly setting loopback through `-dns`,
`AIBOXD_DNS` or the config is still refused (the `192.0.2.53` above is the
TEST-NET-1 placeholder the Makefile uses for the fake conformance run).

**systemd.** A live `aiboxd install` writes the unit, enables it
(`systemctl enable <unit path>`), runs `systemctl daemon-reload` and
`systemctl restart aiboxd.service`; a staged `-destdir` install makes no
systemctl calls, and a missing `systemctl` warns and skips activation. `install`
writes `/etc/aiboxd/config.toml` on first install when it is absent and never
overwrites an existing one (the example is always written beside it as
`config.toml.example`). To change a setting, prefer `aiboxd config set` with
`-reload` for the keys the daemon can pick up without coming down:

```sh
sudo aiboxd config set max-sandboxes 8 -reload
```

`-reload` sends the daemon the same `SIGHUP` that `systemctl reload aiboxd`
sends, so running the two is redundant — either one applies the change. Keys
baked into the listener, the jail root or the asset tree at startup still need a
restart, so edit the file and restart:

```sh
sudo vi /etc/aiboxd/config.toml
sudo systemctl restart aiboxd
journalctl -u aiboxd -f
```

[Change a config value without hand-editing TOML](#change-a-config-value-without-hand-editing-toml)
names the two key sets and what `set` writes.

The unit runs `Type=simple`, `User=root`, `Restart=on-failure`,
`StateDirectory=aiboxd` (which is what makes `/var/lib/aiboxd/token` persist),
and `LimitNOFILE=65536`; its `ExecStart` is
`<BINARY> -config <CONFIG_PATH> run -assets-dir=<ASSETS_DIR>`. The generated
config uses `-backend` (`fake` by default; pass `-backend real` to install or
edit the config to switch). To prove the unit and config first, run
`-backend=fake`, then switch the config's `backend = "real"`.

### First sandbox from the CLI

The top-level `create`, `list`, `get`, `start`, `exec`, `stop`, `stdin` and
`logs` verbs, the `fs` group (`fs write`, `fs read`, `fs mkdir`) and the
`sandbox` group (`aiboxd sandbox create|ls|inspect|exec|logs|start|stop|delete|stdin|help`;
aliases `list`/`ps` → `ls`, `get` → `inspect`, and `delete` takes `-force` for a
running sandbox and `-orphan-snapshots` to remove its snapshots with it) are **clients of the running
daemon** over `-http` / `AIBOXD_HTTP` / the config file's `http`, defaulting to
`127.0.0.1:8081` when none of them is given. The top-level verbs are shortcuts
to the same daemon verbs; `ps` (→ `list`) and `inspect` (→ `get`) are hidden
top-level aliases. They are not the in-process `aiboxd sandbox-dev` group, which
is fake-backend only: `list`, `get` and `help` wire nothing, while the live verbs
(`create`, `exec`, `stop`) refuse `-backend=real` with exit 2, because a real VM
belongs to the running daemon and its daemon-backed verbs. The config file is
`/etc/aiboxd/config.toml` when it exists and no explicit `-config` is given. The
credential is `-auth-token` / `AIBOXD_AUTH_TOKEN` / the config file, falling back
to the token file `run` generated (path set by `-token-file` /
`AIBOXD_TOKEN_FILE` / the config file's `token-file`, default
`/var/lib/aiboxd/token`). A live install pre-creates that file as `root:aiboxd`
mode `0640`, so members of the `aiboxd` group need neither `sudo` nor
`AIBOXD_AUTH_TOKEN` for client verbs (re-login or `newgrp aiboxd` after
joining; group membership is privileged — see
[Authentication](#authentication)). The token is sent to whatever
listens at the resolved address, the default included: on a shared host treat
`127.0.0.1:8081` as daemon-owned, since a local process that binds it while the
daemon is stopped receives the credential. `NAME` is the sandbox name for `get`,
`start`, `exec`, `stop`, `stdin`, `logs` and the `fs` verbs; `stdin` and `logs`
also take the command id `CMDID` printed by `exec -detach`.

```sh
# The verbs dial 127.0.0.1:8081 when no address is given, so against the daemon
# above only the credential needs setting; -http X or AIBOXD_HTTP=X otherwise.
export AIBOXD_AUTH_TOKEN=dev-token        # matches the fake-backend -auth-token above

id=$(aiboxd create -image alpine:3.20)   # prints the sandbox id alone on stdout
aiboxd list                              # NAME / STATUS / SESSION table
aiboxd exec "$id" -- /bin/sh -c 'uname -a'
aiboxd stop "$id"
aiboxd start "$id"                       # resume a stopped sandbox; prints the new session id

# create from an explicit snapshot instead of an image (-image and
# -source-snapshot are alternatives, not both):
#   aiboxd create -source-snapshot snap_7

# detached exec: the command id alone on stdout, confirmation on stderr.
# -stdin attaches stdin metadata (data is written later with `aiboxd stdin`);
# -json prints the command object. Both require -detach.
cmd=$(aiboxd exec -detach -stdin "$id" -- /bin/sh -c 'read line; echo "$line"')
printf 'hello\n' | aiboxd stdin "$id" "$cmd"   # -no-close leaves stdin open; -json prints {command,bytesWritten}
aiboxd logs "$id" "$cmd"                       # stdout/stderr records split back; -json raw NDJSON

# fs: -source defaults to - (stdin); a relative PATH requires an absolute -cwd;
# -mode is octal (default 0644)
printf 'hello\n' | aiboxd fs write "$id" /vercel/sandbox/hello.txt
aiboxd fs read "$id" /vercel/sandbox/hello.txt # raw bytes, no added newline
aiboxd fs mkdir "$id" /vercel/sandbox/sub
```

`create` prints the id alone on stdout; `exec` streams output and exits with the
command's own status; `stop` prints confirmation on stderr and nothing on
stdout. `aiboxd fs -h` shows the group page. `list -q` prints one id per line
and nothing else, `-json` prints the daemon's own response, and a refusal prints
the daemon's code — `sandbox_not_found: …`, `sandbox_capacity_exhausted: …` —
rather than an HTTP status. `stdin`, `logs`, `fs write`, `fs read` and
`fs mkdir` exit 0 on success, 1 on a daemon/IO failure and 2 on a usage or
config failure; `exec -detach` exits 0 started, 1 failure, 2 usage; a waiting
`exec` keeps the guest exit-status pass-through. Under `-backend=fake` the
command output is a scripted stub, and `stdin` and `fs write`/`read`/`mkdir`
answer `501 not_implemented` (so they exit 1) — use `-backend=real` for those
and whenever you care what the command printed. `create`, `list`, `get`,
`exec`, `stop`, `start`, `logs` and `exec -detach` work against `fake`. A full
real-backend transcript is in [Quick Start](#quick-start).

<details>
<summary>CLI command set (from <code>aiboxd --help</code>)</summary>

```
COMMANDS
  assets       provision the VM assets -backend=real needs
  completion   print a shell completion script for bash, zsh or fish
  config       validate a config file, or edit one key
  create       create a sandbox on the running daemon
  delete       delete a sandbox record from the running daemon
  dev          run the repository's local gates
  exec         run a command in a sandbox on the running daemon
  fs           read and write files on the running daemon
  get          show one sandbox on the running daemon
  install      install the binary, unit, config example and assets
  list         list the running daemon's sandboxes
  logs         print a command's logs from the running daemon
  run          run the daemon in the foreground
  sandbox      manage sandboxes on the running daemon
  sandbox-dev  drive sandboxes in process, without a daemon [fake, in-process]
  sdk          report on the pinned @vercel/sandbox dependency
  start        resume a stopped sandbox on the running daemon
  status       report daemon state; exit 0 when healthy
  stdin        stream stdin into a command on the running daemon
  stop         stop a sandbox's session on the running daemon
  uninstall    remove exactly what install wrote
  version      print version, toolchain and pinned assets
  help         print this page, or one command's page
```

`exec` passes the guest's exit status through unchanged, which is the headline
contract. From `aiboxd exec --help`:

```
EXIT STATUS
  0-255  the command's own exit status, passed through unchanged
  1      aiboxd failed before the command could run; the reason is on stderr
```

</details>

The root page's DESCRIPTION warns that `sandbox-dev` is an in-process fake
backend and is not the daemon path; use `aiboxd sandbox` or the top-level daemon
verbs for a real daemon. Bare `aiboxd` prints the full help on stdout and exits
0; a bare group (`sandbox`, `sandbox-dev`, `fs`, `sdk`, `assets`) prints its
group page on stdout and exits 0. An unknown top-level command prints a
`Did you mean this?` suggestion block when one is close enough, then the usage
page, and exits 2; an unknown group verb (`sandbox foo`, `fs foo`,
`sandbox-dev foo`) or `help` argument prints the error and the group or usage
page without a suggestion block, and exits 2. Daemon-client command help pages
(and `status -h`, which adds `-quiet`) show only the connection flags (`-http`,
`-auth-token`, `-token-file`, `-config`) plus the command's own flags; `run -h`
shows the daemon's `RUN OPTIONS`, and the root page shows `GLOBAL OPTIONS` and
`RUN OPTIONS`. `(required)` markers appear only on the root page and `run -h`.

### Shell completion

`aiboxd completion bash|zsh|fish` prints a completion script that wraps the
hidden `aiboxd __complete` helper. Commands, group verbs, aliases, flags and
closed value lists come from the same tables the binary parses; sandbox names
are queried lazily from the running daemon for the verbs that take one. If the
daemon is unreachable or no token is available, `__complete` returns no
candidates and exits 0.

```sh
source <(aiboxd completion bash)
source <(aiboxd completion zsh)     # or write it to $fpath as _aiboxd
aiboxd completion fish | source
```

A missing or invalid shell exits 2. `aiboxd install` and packaging do not
install completion files.

### First sandbox from the SDK

The SDK needs a live `aiboxd`; `fs.writeFile` and `fs.readFile` require
`-backend=real` (they answer `501` under `fake`; see
[Status and Limitations](#status-and-limitations)). Set the two environment
variables the examples and gates use:

```sh
export AIBOXD_URL=http://127.0.0.1:8081
# Use the value passed to -auth-token / AIBOXD_AUTH_TOKEN (e.g. `dev-token`
# above). If the installer or `run` generated the token instead, read the file
# (root:aiboxd 0640 from a live install; `sudo cat` if you are not in the
# group — group membership is privileged, see Authentication).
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
`teamId`, `projectId`, `image` and `timeout`; `runCommand` takes `{ cmd, args }`;
`fs.writeFile(path, data)` resolves to `undefined`; `fs.readFile(path, "utf8")`
returns a string. The token must match byte-for-byte — no trimming. The seam is
the SDK's `baseUrl` option; `VERCEL_SANDBOX_API_URL` also works as an env-var
seam without passing `baseUrl`, and without either the SDK really hits Vercel.
`teamId` and `projectId` are mandatory even with a custom `baseUrl` (the repo
uses literal dummies `team_dummy`, `prj_dummy`; the daemon checks the token, not
these ids). Install the SDK with `cd conformance && npm ci` (pins 5.4.1) or in
your own project.

#### Routes

See [Relationship to Vercel Sandbox](#relationship-to-vercel-sandbox) for what
a route is and is not. No traffic is proxied, forwarded or tunnelled to a
declared guest port, and nothing listens behind the URL `domain(port)` returns.

### Gates

From the repo root:

> Most of these gates are still run with `make` today, as individual targets.
> The two aggregates are not: `make check` and `make conformance` have been
> replaced by `aiboxd dev check` and `aiboxd dev conformance`, which run the same
> steps from the binary. Use those two commands; the individual targets below
> stay as they were.

| target | what it runs | needs |
|---|---|---|
| `make test` | `go test -count=1 ./...` in `aiboxd/` | Go; no root, Firecracker or network |
| `make test-demo` | `go test ./...` in each of the two demo modules, `demo/` and `demo/agent-probe/` | Go; no root (separate modules: `make test` cannot reach them) |
| `make check-protos` | fails if the two vendored kata protocol trees drift apart (import path and module-local files excepted); read-only | Go; `diff` |
| `make fmt` | fails if `gofmt -l .` prints anything | Go/gofmt |
| `make vet` | `go vet ./...` in `aiboxd/` and both demo modules | Go |
| `make layout-guard` | repo-wide layout tests (`aiboxd/internal/tools/layout/tests`) | Go |
| `make cover` | aggregate statement coverage over production packages (`-coverpkg`, generated kata protocols excluded), failing below `COVER_FLOOR` (82.0%; measured 82.3%) | Go |
| `make race` | `CGO_ENABLED=1 go test -count=1 -race ./...` across every package | Go, gcc/CGO |
| `make test-userns` | `go test -count=1 ./...` in `aiboxd/` inside `unshare -r` | Go, `unshare` with unprivileged user namespaces |
| `aiboxd dev check` | `fmt vet test test-demo check-protos layout-guard cover` | Go, gofmt, `diff` |
| `make check-full` | `fmt vet test test-demo check-protos layout-guard cover race test-userns` | Go, gofmt, `diff`, gcc/CGO, `unshare` |
| `aiboxd dev conformance` | starts a fake daemon on an ephemeral port, runs the conformance unit suite (`npm test`), then `conformance/live.mjs` (9/9: create, the declared-ports route check, get, list, `runCommand` twice, stop, the stopped/resume matrix, and the snapshot round-trip) | Node, `npm ci` in `conformance/`; no root or VM |
| `make conformance-guest` | `conformance/guest.mjs` (32/32, including the stop/resume and snapshot round-trips) against a live real daemon | `AIBOXD_URL`, `AIBOXD_AUTH_TOKEN`, `-backend=real` |
| `make conformance-fs` | `conformance/fs-write.mjs` (13/13) against a live real daemon | same env, `-backend=real` |
| `make resume-spike` | builds the `aiboxd/cmd/resume-spike` proof harness; run the built binary with `-backend=real` (see [aiboxd/README.md](aiboxd/README.md#the-resume-spike)) | Go; `-backend=real` needs root, KVM, the VM assets, `-chroot-base` and `-cache-dir` |
| `make agent-demo` | LLM tool loop `demo/agent-loop/main.mjs` (`SCENARIO=lorem` default, or `SCENARIO=uname`) | same env plus `OPENAI_API_KEY` and `OPENAI_MODEL` (optional `OPENAI_BASE_URL`, default `https://api.openai.com/v1`), `npm ci` in `demo/agent-loop`; `-backend=real` |

For the three live gates:

```sh
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> make conformance-guest
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> make conformance-fs
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> OPENAI_API_KEY=<key> OPENAI_MODEL=<model> make agent-demo
```

They never start or build a server, and `AIBOXD_AUTH_TOKEN` is forwarded, never
defaulted.

## HTTP API

Route table, reproduced from the daemon, with the quirks that matter for a
client:

<details>
<summary>Routes</summary>

| method | path | purpose |
|---|---|---|
| `POST` | `/v3/sandboxes` | create a sandbox |
| `GET` | `/v2/sandboxes` | list; query key **`project`** |
| `GET` | `/v2/sandboxes/{name}` | get; query key **`projectId`**; `?resume=true` resumes a stopped sandbox (never `410`; `200` with `resumed:true/false`, `409`/`422` refusals, `404` unknown) |
| `PATCH` | `/v2/sandboxes/{name}` | update; no field changes a running sandbox — unsupported fields are refused by name, an empty body returns the current sandbox |
| `DELETE` | `/v2/sandboxes/{name}` | delete; optional `?deleteOrphanSnapshots=true` |
| `POST` | `/v2/sandboxes/{name}/fork` | fork; the source is the path segment, **`projectId` is a required query key** (`teamId` optional), and the body is the create body without source/architecture/credentials — a `projectId` in the body is an unknown field and is refused |
| `GET` | `/v2/sandboxes/sessions` | session history list |
| `POST` | `/v2/sandboxes/sessions/{sessionID}/cmd` | run a command; waiting form streams NDJSON, detached returns JSON |
| `POST` | `…/sessions/{sessionID}/cmd/{cmdID}/stdin` | stdin: offset probe / data write / close |
| `POST` | `…/sessions/{sessionID}/cmd/{cmdID}/kill` | explicit signal, body `{signal?}`, default `SIGTERM` |
| `GET` | `…/sessions/{sessionID}/cmd/{cmdID}` | command finish marker; `?wait=true` on a running command is `409` |
| `GET` | `…/sessions/{sessionID}/cmd/{cmdID}/logs` | NDJSON replay of `{stream,data}` after a truncated stream |
| `POST` | `…/sessions/{sessionID}/fs/write` | gzip'd tar + `x-cwd` header |
| `POST` | `…/sessions/{sessionID}/fs/read` | read a file; raw bytes as `application/octet-stream`, `404` if missing |
| `POST` | `…/sessions/{sessionID}/fs/mkdir` | `mkdir -p`; success body `{}` |
| `POST` | `…/sessions/{sessionID}/stop` | stop the session; `200`, idempotent, **bodyless**; a `Failed` sandbox is a cleanup retry — `200` once the idempotent teardown finishes, `409 sandbox_not_ready` while a step still fails, and the sandbox stays `Failed` |
| `POST` | `…/sessions/{sessionID}/snapshot` | capture the session's disk as a snapshot and stop it; `{snapshot, session}` with `stopReason:"snapshot"` |
| `POST` | `…/sessions/{sessionID}/extend-timeout` | **refused**: `400 unsupported_parameter` — there is no session timeout to extend |
| `POST` | `…/sessions/{sessionID}/network-policy` | **refused**: `400 unsupported_parameter` — there is no per-session network policy |
| `POST` | `…/sessions/{sessionID}/interactive` | `{url, token}` naming a real, dialable WebSocket |
| `GET` | `…/sessions/{sessionID}/interactive/ws` | the WebSocket itself: a real upgrade, then a truthful not-implemented close (no PTY yet) |
| `GET` | `/v2/sandboxes/snapshots` | list created snapshots; `{snapshots, pagination}` |
| `GET` | `/v2/sandboxes/snapshots/{id}` | one snapshot; `410 snapshot_not_found` if deleted or unknown |
| `DELETE` | `/v2/sandboxes/snapshots/{id}` | delete it; `200` with `status:"deleted"`; second delete `410` |

</details>

Create-from-snapshot is the same `POST /v3/sandboxes` with
`source:{type:"snapshot",snapshotId}` and **no** `image`; a source that is
deleted or unknown is `410 snapshot_not_found`.

A session route on a **stopped-with-preserved** sandbox answers
`410 sandbox_stopped` — the SDK's resume signal — and `withResume` calls
`GET /v2/sandboxes/{name}?resume=true` and retries once. A stopped-without-preserved
or failed sandbox answers `409 sandbox_not_resumable`; stopping/snapshotting
answer `422`; a stopped sandbox is still readable as `stopped` by a plain `GET`.
`GET ?resume=true` never answers `410` because the request *is* the resume.
A `Failed` sandbox is terminal for resume (`409 sandbox_not_resumable`) but not
for cleanup: `POST …/stop` on it retries the idempotent teardown steps (stop a
surviving machine, detach the remaining attachment, preserve the disk) and never
discards the disk.

`fork` and `cmd/{id}/kill` are registered and served. `kill` takes an optional
`{signal}` body and defaults to `SIGTERM`; an unknown command is
`404 command_not_found`, and a command whose guest process is not bound yet
refuses rather than signalling an empty exec id. The full snapshot status/code
matrix — including which routes are resume-wrapped, so that `410` means
`sandbox_stopped` there rather than `snapshot_not_found` — is
[conformance/FINDINGS.md](conformance/FINDINGS.md) §8.1.1.

Quirks, stated because they are real and deliberate:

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

## Configuration

Key flags for `aiboxd run`. `-config` may be written before or after the
command: `aiboxd -config /etc/aiboxd/config.toml run` and
`aiboxd run -config /etc/aiboxd/config.toml` are equivalent. Precedence, highest
first: command-line flags, then the environment, then the `-config` file, then
built-in defaults. `run` and `config` have no default config path, and
`AIBOXD_CONFIG` is never read; the daemon-client verbs and `status`
auto-discover `/etc/aiboxd/config.toml` when it exists and no explicit `-config`
is given (an explicit flag wins).

### Flags

| flag | meaning |
|---|---|
| `-http` | listen address for the API, e.g. `127.0.0.1:8081`; empty runs the in-process demo instead. `AIBOXD_HTTP` is consulted when unset |
| `-auth-token` | the bearer token every request must present. `AIBOXD_AUTH_TOKEN` is consulted when the flag is unset; the flag wins if both are set. If nothing supplies one, `run` generates 32 random bytes and persists them `0600` at the token file (default `/var/lib/aiboxd/token`, see `-token-file`), printing only the path; a live install pre-creates that file as `root:aiboxd` 0640. There is no unauthenticated mode and no default token |
| `-token-file` | path of the token file `run` generates or reads and the daemon clients read. `AIBOXD_TOKEN_FILE` is consulted when the flag is unset, then the config file's `token-file` key; the flag wins over both. Default `/var/lib/aiboxd/token` |
| `-backend` | `fake` (default) or `real`; an unknown value fails startup |
| `-mem` | guest memory in MiB (default `256`, the measured guest floor) |
| `-vcpus` | guest vCPU count (default `1`) |
| `-image` | image reference to launch (default `alpine:3.20`) |
| `-chroot-base` | **`real` only, required, no default**: the jailer's chroot base, claimed exclusively for the process lifetime |
| `-cache-dir` | **`real` only, required, no default**: the OCI artifact cache. Put it on Btrfs or XFS with `reflink=1`; ext4, overlayfs and tmpfs do not support reflink. Startup warns when the cache directory cannot reflink and per-sandbox disks fall back to full copies; a read-only or unwritable cache directory still fails startup |

The static guest floor is **256 MiB**; smaller is rejected and the error names
the minimum. It is a floor on one guest, not a density ceiling. `-max-sandboxes`,
`-dns`, `-image-map`, `-jailer`, `-kernel`, `-rootfs` and the rest are documented
by the binary itself: `aiboxd help` and `aiboxd <command> -h` are rendered from
the same flag registrations the binary parses. The full flag tables, including
the `real`-only paths and capacity controls, are in
[aiboxd/README.md](aiboxd/README.md#running).

### Validate a config file without a daemon

`aiboxd config -config PATH [-json]` is offline and read-only: it needs no
daemon, applies no environment or run flags, and does not stat assets, open logs
or touch tokens. `-config` is required — `config` has no default path (unlike
the daemon-client verbs and `status`, it does not auto-discover
`/etc/aiboxd/config.toml`), and `AIBOXD_CONFIG` is never read. It parses the
same strict TOML subset as `run` and prints the values the file actually set,
sorted:

```
config: /etc/aiboxd/config.toml
auth-token: (redacted)
backend: "real"
dns: ["192.0.2.53"]
mem: 512
log.file: "/var/log/aiboxd.log"
```

`auth-token` is always `(redacted)`. An empty `[log]` table prints `log: {}`.
`-json` emits `{"config":…,"values":{…},"log":{…}}`, omitting `log` when the
file has no `[log]` table. Exit 0 when valid, 1 on a file or config error
(`FAILED: …` on stderr, stdout empty), 2 on usage (missing `-config`, run flags
or stray arguments).

### Change a config value without hand-editing TOML

`aiboxd config` takes four verbs that edit one key of an existing file:
`get`, `set`, `unset` and `keys`. The verb is the first positional argument;
anything else falls through to the read-only validator described above, which
takes no positional and so rejects it with exit 2. `-config PATH` and `-json`
work before or after the verb.

```sh
sudo aiboxd config set max-sandboxes 8 -config /etc/aiboxd/config.toml -reload
sudo aiboxd config set http 127.0.0.1:9099 -config /etc/aiboxd/config.toml
aiboxd config get http -config /etc/aiboxd/config.toml
aiboxd config keys -config /etc/aiboxd/config.toml
sudo aiboxd config unset dns -config /etc/aiboxd/config.toml
```

Reading needs no privilege — the installed config is `root:aiboxd` mode `0644`,
so an `aiboxd` group member can run `get` and `keys` directly. The two verbs that
write need root, because the file is owned by root: `set` and `unset` rewrite it
in place, and the mode it keeps is the restrictive one. That is deliberate. The
config carries the daemon's bearer token path and listen address, so whoever can
rewrite it can redirect the daemon; the read/write split follows from the file's
own mode rather than from anything the verb decides.

The verbs only need write permission on the file, not on its directory, and they
leave the file's mode and owner untouched.

`set` prints one line classifying the change:

```
reload will apply
restart required
```

The split is the point of the command. These five keys are consumed per request
or per new sandbox, so the running daemon picks them up on `SIGHUP`:

`auth-token`, `dns`, `max-sandboxes`, `vmm-no-file`, `vmm-no-file-ceiling`

These eight are baked into the listener, the jail root, the cache or asset tree,
or the VMM process identity at startup, so changing them needs a restart:
`assets-dir`, `backend`, `cache-dir`, `chroot-base`, `http`, `netns-dir`,
`vmm-gid`, `vmm-uid`.

`-reload` signals the daemon with `systemctl kill -HUP aiboxd.service`, which
matches the unit's `ExecReload=/bin/kill -HUP $MAINPID`. It is sent only for a
reloadable key; on a restart-required key the command sends nothing and names
the reloadable keys instead:

```
aiboxd config set: http needs a restart; -reload not sent (reloadable keys: auth-token, dns, max-sandboxes, vmm-no-file, vmm-no-file-ceiling)
```

It is deliberately not `systemctl daemon-reload`, which re-reads unit files and
never reaches the process: using it would report a reload that did not happen.
`systemctl reload aiboxd` on its own also works for reloadable keys.

`set` rewrites the one line and preserves every other line, the quote style,
CRLF endings and the trailing newline, reusing the TOML handling the installer
uses. A value that would make the file invalid is refused by the same validator
`config <path>` runs, and the file is left untouched:

```
FAILED: refused "max-sandboxes": /tmp/opencode/.config-validate-2586553758:11: "notanumber" is not a value this file supports: quote it as a string, or write a decimal integer
```

The write is atomic: a temp file in the same directory, fsync, rename, with the
original mode preserved. Two things the verbs refuse rather than guess at. A
path that does not exist is not created — creating a config is `install`'s job,
and a `set` that materialised a one-key file would start a daemon on defaults
with the intended value buried. A key with no top-level line in the file is not
added, because `set` rewrites an existing line and does not append one:

```
FAILED: "max-sandboxes" is not set in /tmp/opencode/cfg.toml
```

`-json` emits the change as one object, including the previous value and the
reload class:

```json
{"changed":true,"key":"max-sandboxes","previous":"4","reload":"reload will apply","value":"8"}
```

## Verification

Compatibility is measured, not asserted. The wire contract is proven against
`@vercel/sandbox` `5.4.1` (the exact pin in `conformance/package.json`, not a
caret range; later releases may drift and have not been validated), and the
real-guest half is proven by separate gates against `-backend=real`. Two of the
gates below are now `aiboxd dev` verbs rather than `make` targets; the rest keep
their target names:

| gate | result |
|---|---|
| `aiboxd dev conformance` (fake backend, real unmodified SDK) | 9/9 steps OK |
| `make conformance-guest` (real guest, `Sandbox.runCommand`) | 32/32 steps OK |
| `make conformance-fs` (real guest, `fs.writeFile`/`fs.readFile`/`fs.mkdir`) | 13/13 steps OK |
| `make agent-demo` (real model, real microVM) | 4 steps, 441-byte file |
| `aiboxd/cmd/resume-spike` (real guest) | `PASS marker-persisted boot-id-changed exec-ok` |
| privileged real-backend conformance run (2026-12-17) | 7/7 steps OK, create 4,661 ms vs 24 ms on doubles |

Full transcripts, dates, measured values, negative-path assertions and caveats
are in [docs/VERIFICATION.md](docs/VERIFICATION.md); the recorded SDK traffic
and the wire-contract findings are in
[conformance/FINDINGS.md](conformance/FINDINGS.md).

The conformance suite on the fake backend, run directly:

```
OK   Sandbox.create (28ms)
OK   Sandbox.routes + domain(3000) (0ms)
OK   Sandbox.get (3ms)
OK   Sandbox.list (2ms)
OK   runCommand (stdout + exit 0) (7ms)
OK   runCommand (exit 7, not thrown) (3ms)
OK   stop (4ms)
OK   stopped: get stays stopped, runCommand resumes once, get ?resume=true runs (16ms)
OK   snapshot: capture, get, list, create-from, delete (410 snapshot_not_found, source stays resumable) (25ms)

9/9 steps OK
```

## Project Layout

```
aiboxd/        Go daemon: hexagonal ports & adapters (domain, adapters, composition, shared, tools)
               and the HTTP adapter for the @vercel/sandbox wire contract
conformance/   wire-contract proof: the real SDK run against this daemon
demo/          Firecracker/Kata experiments the daemon was extracted from
docs/          FEASIBILITY.md (research), VERIFICATION.md (evidence), OPERATIONS.md (flags, install, startup)
packaging/     Debian and Arch packaging templates, pinned asset manifest and runtime-dependency list
```

The wire layer (`aiboxd/internal/adapters/inbound/daemon`) is what the SDK talks
to. The lifecycle domain and the four guest/host adapters (Kata agent over
ttrpc, Firecracker + jailer, netns/TAP + egress, OCI artifact store) sit behind
ports. Those five are the real adapters; `fake` is the sixth directory and holds
in-memory doubles for every port. The deep dive, including the seven constraints
the port contracts encode, is in [aiboxd/README.md](aiboxd/README.md).

## Status and Limitations

Stated plainly, because the honest envelope matters more than the marketing:

- **`fake` is the default, and its command output is a scripted stub.** It emits
  `hello\n`/exit 0, then exit 7, and never reads the command. It proves the wire
  contract, not that a shell ran. (The script is shared across sandboxes and is
  exhausted after the first two commands, so the resume and snapshot steps assert
  that a command **returned**, not what it printed.)
- **Five routes answer `501` under `fake`** (`fs/write`, `fs/read`, `fs/mkdir`,
  `stdin`, and `cmd/{cmdID}/kill`), because each needs a guest and `fake` has
  none. Every route is bound to a handler; the `501` comes from that handler
  finding its guest dependency unwired, so it means "this route needs a guest
  and this backend has none", never "there is no handler" and never a `404`.
  The snapshot routes are *not* in this set: the snapshot store is wired under
  `fake`, so a snapshot request is served.
- **`-backend=real` needs root and the VM assets** (`aiboxd assets fetch` fetches
  and checksum-verifies them), plus the required `-chroot-base` and `-cache-dir`
  (a live install creates them under the state directory). Put `-cache-dir` on
  a reflink-capable filesystem for cheap clones; otherwise it falls back to full
  copies.
- **`fs/write` is guest-verified by `make conformance-fs` (13/13), and its
  coverage is scoped to a measured image.** Delivery runs the install as
  in-guest commands, chunked under the kernel argument limit, finished with
  `mv -f`. On a live guest the 1040-byte write, the 200,000-byte write in 3
  chunks, `fs/read` (text and Buffer) and `fs/mkdir` (recursive) all matched the
  guest's own `md5sum`/`wc -c`/`cat`/`test -d`. The `/tmp` staging → `mv -f`
  rename is same-mount only because that image
  (`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) keeps its rootfs on
  one ext4 filesystem on `/dev/vdb`; a target on a separate mount such as
  `/dev/shm` would be cross-device and is **not covered**. Scope remains: entries
  over the 64 MiB `guestfs.MaxEntry` cap are refused `400`, the 256 MiB total
  bound still applies while decompressing, and nothing on the route bounds an
  entry path. Full mount analysis, the dated measurement and the history of the
  deleted compose-the-payload defect are in
  [docs/VERIFICATION.md](docs/VERIFICATION.md#fswrite-history-and-scope); the
  architecture and the route's own contract are in
  [aiboxd/README.md](aiboxd/README.md).
- **Resume and snapshots are filesystem-only; records persist locally on the
  real backend.** A stopped sandbox resumes from its preserved writable rootfs,
  and an explicit snapshot captures that rootfs as an immutable copy other
  sandboxes can be created from. **Neither restores the previous VM's memory**:
  each resume and each create-from-snapshot boots a fresh VM (the guest `boot_id`
  changes) and the guest clock jumps. On `-backend=real`, sandbox and snapshot
  records are two atomic versioned JSON manifests under `<cache-dir>/state/`,
  loaded before the startup artifact sweep, with non-settled sandboxes
  reconciled to `Failed` on restart; a corrupt manifest fails startup.
  `-backend=fake` stays ephemeral, command logs/ledger stay ephemeral, and sync
  on stop and capture is best-effort, so a crash between the last guest write and
  the bounded `sync` can lose that write. Because the store lives under
  `-cache-dir`, reflink support is whatever that filesystem has: Btrfs, or XFS with
  `reflink=1`, gives cheap clones, and the startup preflight warns and falls back
  to full copies otherwise. Persistence, manifest layout and reflink analysis are
  in [docs/VERIFICATION.md](docs/VERIFICATION.md) and
  [aiboxd/README.md](aiboxd/README.md). Limits: a legacy stopped entry
  answers `409 sandbox_not_resumable`; `persistent:true` is
  `400 unsupported_parameter`; there is no CLI snapshot subcommand (SDK/HTTP
  only); the internal `meta.json` beside a snapshot's disk carries `sizeBytes:0`
  while the API record carries the true size; and the snapshot store is a
  single-daemon local cache, not shared storage. See
  [`conformance/FINDINGS.md`](conformance/FINDINGS.md) §8.1.1 and §9.1.
- **JSON request bodies are capped at 1 MiB; the `/fs/` routes own larger
  bounds.** `http.MaxBytesReader` wraps every non-`/fs/` request body after
  authorization and route resolution; an over-cap body is `400 bad_request`
  (`request body exceeds 1048576 bytes`) and is refused while read, not buffered
  first. The three `/fs/` routes are exempt: `fs/read` and `fs/mkdir` cap their
  small JSON bodies at 64 KiB; `fs/write` caps its compressed gzip body at
  256 MiB (`guestfs.MaxBody`) and bounds decompressed content at 256 MiB total /
  64 MiB per entry (`guestfs.MaxTotal` / `guestfs.MaxEntry`).

None of these is hidden in a footnote. A compatibility layer that quietly reports
success is worse than one that documents exactly where its proof stops. Deeper
caveats — `stdin` unverified against a live guest, the image map's placeholder
targets, the region/cwd defaults, the 500 ms exit drain, and the security gaps in
ingest — are in [aiboxd/README.md](aiboxd/README.md) and
[docs/VERIFICATION.md](docs/VERIFICATION.md).

## Development

### Maturity

This is an early-version service. The wire contract is proven against
`@vercel/sandbox` `5.4.1` — the version the lockfile installs and the one every
capture in `conformance/` records. `conformance/package.json` pins the exact
`"5.4.1"` (not a caret range); later releases may drift and have not been
validated. `aiboxd sdk latest` reports the pin, the lockfile version and the
registry's latest side by side so the drift is visible rather than discovered.

### Contributions

Issues and bug reports are welcome — they are read, and they are the reason the
limitations above are written down rather than discovered.

**Pull requests are not accepted**, and that is a licensing decision, not a
closed-door one. `aiboxd` is AGPL-3.0-only with a single copyright holder and no
CLA, which means every contribution would dilute the one thing that makes the
licence grant coherent: the Foundation able to state, without qualification,
what it owns and therefore what anyone else may do with it. The source is
complete and the operating terms are in the licence. Fork it, run it, modify it,
build on it — you need no permission for any of that.

## Licence

`aiboxd` is released under the **GNU Affero General Public License, version 3
only (AGPL-3.0-only)**. Copyright (C) 2026 VKR Foundation LLC. Author:
Valentin Kostuykovskiy Ramanovich. The full licence text is in [LICENSE](LICENSE);
third-party attributions, including the Apache-2.0 kata-agent bindings, are in
[NOTICE](NOTICE).
