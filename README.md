# aiboxd

A self-hosted control plane that runs AI agent code in Firecracker microVMs and
exposes it over an HTTP API that is **wire-compatible with
[`@vercel/sandbox`](https://www.npmjs.com/package/@vercel/sandbox)**. Point the
official Vercel Sandbox SDK at an `aiboxd` daemon instead of Vercel's API and the
same SDK code runs your agent commands inside your own Kata Containers guest, on
your own hardware. Each sandbox is a microVM, not a container.

Licensed **AGPL-3.0-only**. Copyright (C) 2026 VKR Foundation LLC. Author: Valentin Kostuykovskiy Ramanovich.

---

## Why this exists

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
`make conformance-fs` (13/13, `Sandbox.fs.writeFile`, `fs.readFile` and `fs.mkdir`
checked by guest commands), `make agent-demo` (4 steps, a real model wrote a
441-byte file into a real guest) and the `aiboxd/cmd/resume-spike` harness
(`PASS marker-persisted boot-id-changed exec-ok`) — see
[What has actually run on a real guest](#what-has-actually-run-on-a-real-guest).

## Quick start

Two backends. `-backend=real` is the tool: it wires Firecracker, the jailer,
netns/TAP, veth egress and the Kata agent, and runs each sandbox as a microVM.
`-backend=fake` (the default) is the zero-privilege path for hosts without root,
Firecracker or a network. See [Backends](#backends).

### Real backend (Firecracker/Kata)

`-backend=real` needs root, KVM and the VM assets installed, plus an
operator-created `-chroot-base` and `-cache-dir`. See
[Installation](#installation) for the prerequisites and the `run -backend=real`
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
[Status and limitations](#status-and-limitations)), so use the real backend when
you care what the command printed.

### Command set

The command set, from real `aiboxd --help` output:

```
COMMANDS
  assets     provision the VM assets -backend=real needs
  config     validate a config file and print its parsed values
  create     create a sandbox on the running daemon
  exec       run a command in a sandbox on the running daemon
  fs         read and write files on the running daemon
  get        show one sandbox on the running daemon
  install    install the binary, unit, config example and assets
  list       list the running daemon's sandboxes
  logs       print a command's logs from the running daemon
  run        run the daemon in the foreground
  sandbox    drive sandboxes in process, without a daemon
  sdk        report on the pinned @vercel/sandbox dependency
  start      resume a stopped sandbox on the running daemon
  status     report daemon state; exit 0 when healthy
  stdin      stream stdin into a command on the running daemon
  stop       stop a sandbox's session on the running daemon
  uninstall  remove exactly what install wrote
  version    print version, toolchain and pinned assets
  help       print this page, or one command's page
```

### Exit status

`exec` passes the guest's exit status through unchanged, which is the headline
contract. From `aiboxd exec --help`:

```
EXIT STATUS
  0-255  the command's own exit status, passed through unchanged
  1      aiboxd failed before the command could run; the reason is on stderr
```

## Installation

Prerequisites:

- **Go** — `aiboxd/go.mod` declares Go 1.27.5 (`aiboxd/go.mod:3`).
- **Node `>=22.19.0`** (verified on v26.5.0) and npm with public-registry access
  for the conformance suites and demos (`conformance/README.md:12-15`). The
  daemon itself does not need Node.
- **`-backend=fake`** needs nothing else: no root, no Firecracker and no network
  when you pass `-auth-token` / `AIBOXD_AUTH_TOKEN`; with neither, `run` generates
  `/var/lib/aiboxd/token`, which requires root (`aiboxd/README.md:7-9`, `:806`).
- **`-backend=real`** needs root (`aiboxd/README.md:14-19`) and a host with KVM
  and network namespaces — `/dev/kvm`, `/dev/net/tun` and netns support
  (`demo/jailer-net/README.md:319-323`) — plus Firecracker and the jailer. Two
  directories have no default: `-chroot-base` and `-cache-dir`, the latter on a
  reflink-capable filesystem (`aiboxd/README.md:817-818`). `sudo`
  is needed for privileged commands; asset paths resolve against
  `-assets-dir` (an absolute root), not the working directory, so privileged
  commands do not depend on the CWD (`aiboxd/README.md:910-912`).
- **`-backend=real` runtime tools.** The daemon invokes host tools at runtime:
  `ip` (`iproute2`) for netns, veth, TAP and route lookup; `iptables` and/or
  `nft` (`iptables`, `nftables`) for egress NAT — iptables is preferred and nft
  is the fallback; `sysctl` (`procps-ng` on Arch, `procps` on Debian) for
  forwarding and proxy-ARP; `cp --reflink=always` (`coreutils`) for per-sandbox
  disk reflinks; `mkfs.ext4` (`e2fsprogs >= 1.43.3`) for packing OCI layers into
  ext4 artifacts; and `systemd` for the unit.
- **Architecture.** The pinned VM assets support **amd64 / x86_64 only**:
  Firecracker ships x86_64 binaries and the Kata archive is amd64. `aiboxd
  assets` refuses any other host architecture with an error naming the observed
  and supported architectures
  (`aiboxd/internal/adapters/outbound/host/assets/fetch/model.go:29-46`).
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
downloadable files; `assets/` is gitignored (`aiboxd/README.md:905-919`).
From the repo root:

```sh
make assets          # wraps `aiboxd assets fetch` (via go run)
make assets-status   # read-only: present/absent, hash-match/mismatch
make assets-verify   # read-only: offline hash check, no network, no writes
```

`aiboxd assets fetch` verifies every asset against a hash pinned in the code
(`aiboxd/README.md:1025-1032`); the erofs rootfs is carved out of partition 1 of
`kata-containers.img` by the provisioner (`aiboxd/README.md:924-943`). Each
installed asset is written to a temp file, `fsync`'d, renamed into place, and
its destination directory is `fsync`'d — so an interrupted fetch cannot leave a
half-written file under a final name (`aiboxd/internal/adapters/outbound/host/assets/fetch/durability.go:86-115`).
`assets-status` and `assets-verify` are read-only (`Makefile:420-424`). See
[aiboxd/README.md](aiboxd/README.md#vm-assets) for the file table and provenance.

### Install the binary, unit and assets

```sh
# from the repo root, after `make assets` and `make assets-verify`.
# Pass an absolute GO because sudo's secure_path may not contain a user-installed go.
sudo make install GO="$(command -v go)"   # PREFIX=/usr/local, DESTDIR=, ASSETS_PREFIX=/usr/share/aiboxd/assets

# or build as yourself first (the step above), then install from the repo root
# (default -assets-dir assets is relative to CWD):
sudo ./aiboxd/aiboxd install
./aiboxd/aiboxd install -destdir /tmp/stage -prefix /usr
```

`make install` builds `aiboxd/aiboxd` and wraps `aiboxd install`; both use the
same flags (`-prefix`, `-destdir`, `-assets-prefix`, `-assets-dir`, `-unitdir`,
`-configdir`, `-binary`; `aiboxd/internal/adapters/inbound/cli/install/install.go:26-34`).
With no `-binary`, `aiboxd install` installs the executable that is running the
command; the systemd unit template is embedded in the binary, so neither needs a
checkout beside it. `-unitdir` defaults to `<prefix>/lib/systemd/system`, so a
`-prefix` install puts the unit under the same prefix as the binary. What it
installs (`aiboxd/README.md:979-984`):

| what | where |
|---|---|
| binary (0755) | `$(DESTDIR)$(PREFIX)/bin/aiboxd` |
| systemd unit | `$(DESTDIR)$(PREFIX)/lib/systemd/system/aiboxd.service`, generated from the embedded `aiboxd/contrib/aiboxd.service` (`aiboxd/contrib/embed.go`) with `<BINARY>`, `<CONFIG_PATH>` and `<ASSETS_DIR>` substituted with the live paths (`aiboxd/internal/adapters/outbound/host/install/install.go:152-178`) |
| config example (0644) | `$(DESTDIR)/etc/aiboxd/config.toml.example` |
| config file (0644) | `$(DESTDIR)/etc/aiboxd/config.toml`, written on first install only when absent and never overwritten; the unit reads this path (`aiboxd/internal/adapters/outbound/host/install/install.go:230-242`) |
| the five assets (~138 MB) | `$(DESTDIR)$(ASSETS_PREFIX)/` (default `/usr/share/aiboxd/assets`) |

`-assets-dir` is the source tree `install` copies from (default `assets`);
`-assets-prefix` is where the five files land. The daemon's own `-assets-dir`
defaults to `/usr/share/aiboxd/assets` (`aiboxd/README.md:820`, `:910`, `:986-990`).
`-chroot-base` and `-cache-dir` are daemon flags with no default and are
required only under `-backend=real`; the generated config example lists them
commented (`aiboxd/internal/adapters/outbound/host/install/uninstall.go:41-84`). `install` is idempotent and
fails loudly before writing anything if any of the five assets is absent
(`aiboxd/README.md:1008-1011`; `aiboxd/internal/adapters/outbound/host/install/install.go:129-150`), but it
only `Lstat`-checks presence — it does not hash-verify them. Run
`make assets-verify` (or `aiboxd assets verify`) first to refuse stale or
corrupted assets. `make uninstall` removes exactly the eight files `install`
wrote and keeps an existing `config.toml`, the state directory and the log
(`aiboxd/README.md:1018-1023`). Each file `install` writes goes through a temp
file in the destination directory, `fsync`, rename, then a destination-directory
`fsync`; a symlink is replaced atomically the same way
(`aiboxd/internal/adapters/outbound/host/install/install.go:255-340`; the
directory `fsync` ignores `EINVAL`/`ENOTSUP` at
`aiboxd/internal/adapters/outbound/host/install/fs.go:65-85`).

## Usage

### Run the daemon and set up the token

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

`-config` is the root flag and precedes the command:
`aiboxd -config /etc/aiboxd/config.toml run`. Precedence is flag >
environment > config file > default (`aiboxd/README.md:780-783`). `-http` is
the API listen address; empty runs the in-process demo instead
(`aiboxd/README.md:804`). The five assets are found under `-assets-dir`
(default `/usr/share/aiboxd/assets`; `aiboxd/README.md:820`).

**Auth token.** Every request must present `Authorization: Bearer <token>`;
there is no unauthenticated mode (`aiboxd/README.md:806`). Resolution order is
`-auth-token`, then `AIBOXD_AUTH_TOKEN`, then the config file, then the token
file (`aiboxd/internal/adapters/inbound/cli/options/auth/tokenfile.go:68-107`).
The token file path is configurable: `-token-file`, then `AIBOXD_TOKEN_FILE`,
then the config file's `token-file` key, defaulting to
`/var/lib/aiboxd/token`
(`aiboxd/internal/adapters/inbound/cli/options/auth/tokenfile.go:58-65`). If none supplies one, `run`
generates 32 random bytes, persists them `0600` at that path
(creating the file needs root), prints only the path, and reuses the file
byte-for-byte on later starts (`aiboxd/README.md:806`;
`aiboxd/internal/adapters/inbound/cli/options/auth/tokenfile.go:84-153`; `aiboxd/internal/adapters/inbound/cli/options/auth/tokenfile_disk.go:16-55`). The file ends with a newline. The
daemon never trims the credential and compares it verbatim, so clients must
send the exact value. If the path is moved off `/var/lib/aiboxd`, its directory
must exist and be root-owned (the unit's `StateDirectory=aiboxd` creates only
`/var/lib/aiboxd`).

**DNS and the systemd-resolved trap.** The guest resolver list comes from
`-dns` (repeatable and comma-separated), else `AIBOXD_DNS`, else
`/etc/resolv.conf` with every `127.0.0.0/8` entry skipped; loopback is refused
from all three sources with a named error (`aiboxd/README.md:807`;
`aiboxd/internal/adapters/inbound/cli/options/dns/dns.go:42-70,86-108`). On a systemd-resolved host
`/etc/resolv.conf` usually holds only `nameserver 127.0.0.53`, which is
unreachable from a sandbox netns, so set `-dns` or `AIBOXD_DNS` to a reachable
upstream address (the `192.0.2.53` above is the TEST-NET-1 placeholder the
Makefile uses for the fake conformance run, `Makefile:58-75`).

**systemd.** The installed unit is a template and is not enabled by the
installer (`aiboxd/contrib/aiboxd.service:19-23`). `install` writes
`/etc/aiboxd/config.toml` on first install when it is absent and never
overwrites an existing one (the example is always written beside it as
`config.toml.example`), so edit the config, then enable and start:

```sh
sudo "${EDITOR:-vi}" /etc/aiboxd/config.toml
sudo systemctl daemon-reload
sudo systemctl enable --now aiboxd
journalctl -u aiboxd -f
```

The unit runs `Type=simple`, `User=root`, `Restart=on-failure`,
`StateDirectory=aiboxd` (which is what makes `/var/lib/aiboxd/token` persist),
and `LimitNOFILE=65536`; its `ExecStart` is
`<BINARY> -config <CONFIG_PATH> run -assets-dir=<ASSETS_DIR>`
(`aiboxd/contrib/aiboxd.service:67-128`). To prove the unit and config first,
run `-backend=fake`, then switch the config's `backend = "real"`
(`aiboxd/contrib/aiboxd.service:63-65`).

### First sandbox from the CLI

The top-level `create`, `list`, `get`, `start`, `exec` and `stop` verbs, plus `stdin`,
`logs` and the `fs` group (`fs write`, `fs read`, `fs mkdir`), are **clients of
the running daemon** over `-http` / `AIBOXD_HTTP` / the config file's `http`,
defaulting to `127.0.0.1:8081` when none of them is given (not the in-process
`aiboxd sandbox` group, which is in-process and fake-backend only: `list`, `get`
and `help` wire nothing, while the live verbs (`create`, `exec`, `stop`) refuse
`-backend=real` with exit 2, because a real VM belongs to the running daemon and
its daemon-backed verbs — see `aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke/invocation.go:136-142`);
the credential is `-auth-token` / `AIBOXD_AUTH_TOKEN` /
the config file, falling back to the token file `run` generated (path set by
`-token-file` / `AIBOXD_TOKEN_FILE` / the config file's `token-file`, default
`/var/lib/aiboxd/token`; `aiboxd/README.md:829-882`). `NAME` is the sandbox name for `get`, `start`,
`exec`, `stop`, `stdin`, `logs` and the `fs` verbs; `stdin` and `logs` also take
the command id `CMDID` printed by `exec -detach`.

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

`create` prints the id alone on stdout (`aiboxd/README.md:848`); `exec` streams
output and exits with the command's own status (`aiboxd/README.md:851`); `stop`
prints confirmation on stderr and nothing on stdout (`aiboxd/README.md:852`).
`aiboxd fs -h` shows the group page. `stdin`, `logs`, `fs write`, `fs read` and
`fs mkdir` exit 0 on success, 1 on a daemon/IO failure and 2 on a usage or
config failure; `exec -detach` exits 0 started, 1 failure, 2 usage; a waiting
`exec` keeps the guest exit-status pass-through. Under `-backend=fake` the
command output is a scripted stub, and `stdin` and `fs write`/`read`/`mkdir`
answer `501 not_implemented` (so they exit 1) — use `-backend=real` for those
and whenever you care what the command printed. `create`, `list`, `get`,
`exec`, `stop`, `start`, `logs` and `exec -detach` work against `fake`. A full
real-backend transcript is in [Quick start](#quick-start).

### First sandbox from the SDK

The SDK needs a live `aiboxd`; `fs.writeFile` and `fs.readFile` require
`-backend=real` (they answer `501` under `fake`; see
[Status and limitations](#status-and-limitations)). Set the two environment
variables the examples and gates use:

```sh
export AIBOXD_URL=http://127.0.0.1:8081
# Use the value passed to -auth-token / AIBOXD_AUTH_TOKEN (e.g. `dev-token`
# above). If `run` generated the token instead, the file is root-owned 0600;
# read it as root — `$(...)` strips the file's trailing newline.
export AIBOXD_AUTH_TOKEN="$(sudo cat /var/lib/aiboxd/token)"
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

This matches `@vercel/sandbox` 5.4.0 as exercised by
`conformance/fs-write.mjs` and `conformance/guest.mjs`: `Sandbox.create` takes
`baseUrl`, `token`, `teamId`, `projectId`, `image` and `timeout`;
`runCommand` takes `{ cmd, args }` (`conformance/fs-write.mjs:124-128`);
`fs.writeFile(path, data)` resolves to `undefined`; `fs.readFile(path, "utf8")`
returns a string (`conformance/fs-write.mjs:169-240`). The token must match
byte-for-byte — no trimming; see
[Using it from the Vercel SDK](#using-it-from-the-vercel-sdk).
Install the SDK with `cd conformance && npm ci` (pins 5.4.0;
`conformance/README.md:17-24`) or in your own project.

### Gates

From the repo root:

| target | what it runs | needs |
|---|---|---|
| `make test` | `go test ./...` in `aiboxd/` | Go; no root, Firecracker or network (`Makefile`, target `test`; `aiboxd/README.md:631-638`) |
| `make test-demo` | `go test ./...` in each of the two demo modules, `demo/` and `demo/agent-probe/` | Go; no root (separate modules: `make test` cannot reach them) |
| `make check-protos` | fails if the two vendored kata protocol trees drift apart (import path and module-local files excepted); read-only | Go; `diff` |
| `make fmt` | fails if `gofmt -l .` prints anything (`Makefile`, target `fmt`) | Go/gofmt |
| `make conformance` | starts a fake daemon on an ephemeral port, runs the conformance unit suite (`npm test`), then `conformance/live.mjs` (8/8, including the resume and snapshot steps) | Node, `npm ci` in `conformance/`; no root or VM (`Makefile`, target `conformance`) |
| `make conformance-guest` | `conformance/guest.mjs` (32/32, including the stop/resume and snapshot round-trips) against a live real daemon | `AIBOXD_URL`, `AIBOXD_AUTH_TOKEN`, `-backend=real` (`Makefile`, target `conformance-guest`) |
| `make conformance-fs` | `conformance/fs-write.mjs` (13/13) against a live real daemon | same env, `-backend=real` (`Makefile`, target `conformance-fs`) |
| `make resume-spike` | builds the `aiboxd/cmd/resume-spike` proof harness (`Makefile`, target `resume-spike`); run the built binary with `-backend=real` (see [aiboxd/README.md](aiboxd/README.md)) | Go; `-backend=real` needs root, KVM, the VM assets, `-chroot-base` and `-cache-dir` |
| `make agent-demo` | LLM tool loop `demo/agent-loop/main.mjs` (`SCENARIO=lorem` default, or `SCENARIO=uname`) | same env plus `OPENAI_API_KEY` and `OPENAI_MODEL` (optional `OPENAI_BASE_URL`, default `https://api.openai.com/v1`), `npm ci` in `demo/agent-loop`; `-backend=real` (`Makefile`, target `agent-demo`; `demo/agent-loop/README.md:67-96`, `:185-195`) |

For the three live gates:

```sh
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> make conformance-guest
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> make conformance-fs
AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> OPENAI_API_KEY=<key> OPENAI_MODEL=<model> make agent-demo
```

They never start or build a server, and `AIBOXD_AUTH_TOKEN` is forwarded, never
defaulted (`Makefile:138-151`; `aiboxd/README.md:1060-1081`).

## Using it from the Vercel SDK

The seam is the SDK's `baseUrl` option. `capture.jsonl:1` in `conformance/` is
the first request the real SDK made in a recording run; `headers.host` is the
local listener, proving the switch:

```
method=POST  path=/v3/sandboxes  query=?teamId=team_dummy
headers.host=127.0.0.1:3999
headers.authorization=Bearer dummy-token-not-a-jwt
body={"projectId":"prj_dummy","ports":[3000],"timeout":60000,
      "image":"vercel/sandbox/universal:latest","env":{"FOO":"bar"}}
```

Minimal client:

```js
import { Sandbox } from "@vercel/sandbox";

const sandbox = await Sandbox.create({
  baseUrl: "http://127.0.0.1:8081", // aiboxd, not Vercel
  token: process.env.AIBOXD_AUTH_TOKEN,
  teamId: "team_dummy",   // required even with a custom baseUrl
  projectId: "prj_dummy", // required even with a custom baseUrl
  image: "alpine:3.20",
  timeout: 120_000,
});

const finished = await sandbox.runCommand({ cmd: "/bin/sh", args: ["-c", "uname -a"] });
console.log(finished.exitCode, await finished.stdout());

await sandbox.stop();
```

`baseUrl` / `token` / `teamId` / `projectId` are the same four values
`conformance/guest.mjs` and `demo/agent-loop/*.mjs` hand to `Sandbox.create`,
including the literal `team_dummy` / `prj_dummy` dummies.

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

The daemon requires `Authorization: Bearer <token>` on every route and refuses
to start without a token. The daemon never trims the credential: it compares the
presented header byte-for-byte against the configured token with a constant-time
compare, so a stray space after the token is a different string and is rejected
(`internal/adapters/inbound/daemon/httpx/auth.go:72-128`). The SDK's `token` must therefore
match exactly. The bundled CLI is laxer on its own side only: it trims trailing
whitespace off the token file it reads, so a file ending in a newline still
works.

## The HTTP surface

Route table, reproduced from the daemon (`internal/adapters/inbound/daemon/router_routes.go`),
with the quirks that matter for a client:

| method | path | purpose |
|---|---|---|
| `POST` | `/v3/sandboxes` | create a sandbox |
| `GET` | `/v2/sandboxes` | list; query key **`project`** |
| `GET` | `/v2/sandboxes/{name}` | get; query key **`projectId`**; `?resume=true` resumes a stopped sandbox (never `410`; `200` with `resumed:true/false`, `409`/`422` refusals, `404` unknown) |
| `POST` | `/v2/sandboxes/sessions/{sessionID}/cmd` | run a command; waiting form streams NDJSON, detached returns JSON |
| `POST` | `…/sessions/{sessionID}/cmd/{cmdID}/stdin` | stdin: offset probe / data write / close |
| `GET` | `…/sessions/{sessionID}/cmd/{cmdID}` | command finish marker; `?wait=true` on a running command is `409` |
| `GET` | `…/sessions/{sessionID}/cmd/{cmdID}/logs` | NDJSON replay of `{stream,data}` after a truncated stream |
| `POST` | `…/sessions/{sessionID}/fs/write` | gzip'd tar + `x-cwd` header |
| `POST` | `…/sessions/{sessionID}/fs/read` | read a file; raw bytes as `application/octet-stream`, `404` if missing |
| `POST` | `…/sessions/{sessionID}/fs/mkdir` | `mkdir -p`; success body `{}` |
| `POST` | `…/sessions/{sessionID}/stop` | stop the session; `200`, idempotent, **bodyless**; a `Failed` sandbox is a cleanup retry — `200` once the idempotent teardown finishes, `409 sandbox_not_ready` while a step still fails, and the sandbox stays `Failed` |
| `POST` | `…/sessions/{sessionID}/snapshot` | capture the session's disk as a snapshot and stop it; `{snapshot, session}` with `stopReason:"snapshot"` |
| `GET` | `/v2/sandboxes/snapshots` | list created snapshots; `{snapshots, pagination}` |
| `GET` | `/v2/sandboxes/snapshots/{id}` | one snapshot; `410 snapshot_not_found` if deleted or unknown |
| `DELETE` | `/v2/sandboxes/snapshots/{id}` | delete it; `200` with `status:"deleted"`; second delete `410` |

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

`fork` and `cmd/{id}/kill` are not registered and answer `404`. The full
snapshot status/code matrix — including which routes are resume-wrapped, so that
`410` means `sandbox_stopped` there rather than `snapshot_not_found` — is
`conformance/FINDINGS.md` §8.1.1.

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

### The proof, not the claim

`make conformance` builds the daemon, starts it, and drives the real, unmodified
`@vercel/sandbox` against it. The SDK's own zod validators are the oracle, so a
pass means the vendor's client accepted the responses — not that a transcribed
schema matched. Abridged output (timings elided; the tree also prints per-step
detail lines):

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

The exact transcript above is abridged; run `make conformance` for the
per-step detail on this tree.

The ordering rules above are not conventions the SDK tolerates. They are enforced
structurally, which is why they are worth reproducing exactly:

| violation | what the SDK does |
|---|---|
| finished line first | `REJECTED` — `path=[command,exitCode] expected number, received null` |
| log line first | `REJECTED` — `path=[command] expected object, received undefined` |
| final `exitCode` as string `"0"` | `REJECTED` — `expected number, received string` |
| content-type `application/json` | `REJECTED` — `Expected a stream of command data` |

Every claim in this subsection is cited to a captured line in
[`conformance/FINDINGS.md`](conformance/FINDINGS.md) — 13 request/response pairs
in `capture.jsonl`, plus deliberate violations in `negatives.jsonl` and staged
minimal bodies in `zod-demands.jsonl`. The wire contract was derived by running
the SDK, not by reading its docs: `FINDINGS.md` is the record, and it disagrees
with the vendor's published description in places.

## What has actually run on a real guest

`make conformance` runs on the `fake` backend on purpose: it proves the wire
layer, not that a guest booted. The real-guest evidence is four separate gates
against the real backend.

**`make conformance-guest` — 32/32 steps OK.** Every guest assertion is something
only a booted microVM can answer, and every one goes through `Sandbox.runCommand`
(the exec path). The suite now has 32 steps, including the stop/resume and snapshot
round-trips; an abridged excerpt from the 32/32 run recorded in
[`conformance/FINDINGS.md`](conformance/FINDINGS.md) §8.3:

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

**`aiboxd/cmd/resume-spike` — PASS.** The harness that first proved the
preserved writable rootfs re-boots as a fresh VM, re-runs the Provision RPC
sequence, and keeps the marker only with a bounded guest `/bin/sync` before the
VMM is killed. Built with `make resume-spike` (from the repo root) or
`go build ./cmd/resume-spike` in `aiboxd/`; `-backend=real` needs root, KVM, the
VM assets, `-chroot-base` and `-cache-dir`. It printed
`PASS marker-persisted boot-id-changed exec-ok` with byte-identical marker,
changed `boot_id`, `sync=ok`, `exec="ok"`, non-empty container rootfs and
identical `/etc/resolv.conf`; the full invocation and flags are in
[aiboxd/README.md](aiboxd/README.md#the-resume-spike).

**`make conformance-fs` — 13/13 OK.** This is the real-guest gate for the three
filesystem routes: every operation is the real SDK's (`Sandbox.fs.writeFile` →
`POST …/fs/write`, `Sandbox.fs.readFile` → `POST …/fs/read`, `Sandbox.fs.mkdir`
→ `POST …/fs/mkdir`), and the results are checked two ways: `fs.readFile`'s
returned string/Buffer is compared in-process against the expected content/md5
(`conformance/fs-write.mjs`), while guest `Sandbox.runCommand` checks the
on-disk file (`cat`, `md5sum`, `wc -c`, `test -d`). Real output from a
run on 2026-12-18 against a `-backend=real` daemon:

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
argv chunk (`guestfs.PayloadMax` = 85,992 bytes of content per chunk,
`internal/domain/guestfs/write_argv.go:135`), so it exercised the chunked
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

**`make agent-demo` — a real model wrote a real file inside a real microVM.** On
2026-12-18, against the same `-backend=real` daemon, the `lorem` scenario drove
a real model (`DeepSeek-V4.1-Flash-1214`) through an OpenAI-compatible endpoint
with `generateText` and three tools: `run_in_sandbox` (`Sandbox.runCommand`),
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
without a separate `mkdir`, creating the missing parent itself (`guestfs.FileWriteCommands`
runs `mkdir -p` before staging, `internal/domain/guestfs/write_argv.go:260-263`),
and the guest's `ls`/`cat`/`wc` confirmed the 441-byte, 7-line file. `fs/write`'s
delivery is also directly measured by `make conformance-fs` above.

It cannot be the doubles: `fs/write` answers `501` under `fake`, so there would
be no file to `cat` back, and the fake's command script is `hello\n`/exit 0
then exit 7, not the guest's `ls`/`cat`/`wc` output.

## Real use cases

- **Run an existing `@vercel/sandbox` app on your own hardware.** If you already
  build against the Vercel Sandbox SDK, changing `baseUrl`, `token`, `teamId` and
  `projectId` moves the workload to your machines with no rewrite of the command,
  file or stdin code.
- **CI and agent runners that need real exit codes.** The guest exit status is
  passed through unchanged, and `exec` exits `1` only when `aiboxd` itself failed
  to start the command. A tool that returns non-zero fails the step, as it should.
- **Self-hosted agent sandboxes where data must not leave your network.** The
  daemon, the microVMs and the OCI artifact cache are all on your host; the only
  outbound traffic is the OCI registry pull for the image you choose.

## Backends

`-backend` selects the adapters; it does not change the route table.

| `-backend` | runs | needs |
|---|---|---|
| `fake` (default) | in-memory doubles for every port | nothing: no root, no Firecracker, no network |
| `real` | Firecracker + jailer, per-sandbox netns/TAP, veth egress (NAT), the OCI artifact store and the Kata agent | root and the VM assets; `-chroot-base` and `-cache-dir` have no default |

`-backend=fake` is the default on purpose: it is what `make conformance` runs, so
the gate is reproducible on any host and proves the wire layer rather than
whether a guest happened to boot.

**The `501` behaviour.** Under `fake`, the four guest-touching routes —
`stdin`, `fs/write`, `fs/read`, `fs/mkdir` — answer HTTP `501 not_implemented`.
Every route is bound to a handler; the `501` comes from that handler finding its
guest dependency unwired. So a `501` from this daemon means **"this route needs a
guest and this backend has none"**, never "there is no handler". It is never a
`404`, so "we know this route and refuse it" cannot be misread as a bad URL.

## Configuration

Key flags for `aiboxd run`. `-config` is the root flag and precedes the command:
`aiboxd -config /etc/aiboxd/config.toml run`. Precedence, highest first:
command-line flags, then the environment, then the `-config` file, then built-in
defaults.

| flag | meaning |
|---|---|
| `-http` | listen address for the API, e.g. `127.0.0.1:8081`; empty runs the in-process demo instead. `AIBOXD_HTTP` is consulted when unset |
| `-auth-token` | the bearer token every request must present. `AIBOXD_AUTH_TOKEN` is consulted when the flag is unset; the flag wins if both are set. If nothing supplies one, `run` generates 32 random bytes and persists them `0600` at the token file (default `/var/lib/aiboxd/token`, see `-token-file`), printing only the path. There is no unauthenticated mode and no default token |
| `-token-file` | path of the token file `run` generates or reads and the daemon clients read. `AIBOXD_TOKEN_FILE` is consulted when the flag is unset, then the config file's `token-file` key; the flag wins over both. Default `/var/lib/aiboxd/token` |
| `-backend` | `fake` (default) or `real`; an unknown value fails startup |
| `-mem` | guest memory in MiB (default `256`, the measured guest floor) |
| `-vcpus` | guest vCPU count (default `1`) |
| `-image` | image reference to launch (default `alpine:3.20`) |
| `-chroot-base` | **`real` only, required, no default**: the jailer's chroot base, claimed exclusively for the process lifetime |
| `-cache-dir` | **`real` only, required, no default**: the OCI artifact cache, on a reflink-capable filesystem |

The static guest floor is **256 MiB**; smaller is rejected and the error names
the minimum. It is a floor on one guest, not a density ceiling. `-max-sandboxes`,
`-dns`, `-image-map`, `-jailer`, `-kernel`, `-rootfs` and the rest are documented
by the binary itself: `aiboxd help` and `aiboxd <command> -h` are rendered from
the same flag registrations the binary parses.

### Validate a config file without a daemon

`aiboxd config -config PATH [-json]` is offline and read-only: it needs no
daemon, applies no environment or run flags, and does not stat assets, open logs
or touch tokens. `-config` is required — there is no default path and
`AIBOXD_CONFIG` is not read. It parses the same strict TOML subset as `run` and
prints the values the file actually set, sorted:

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

## Project layout

```
aiboxd/        Go daemon: hexagonal ports & adapters (domain, adapters, composition, shared, tools)
               and the HTTP adapter for the @vercel/sandbox wire contract
conformance/   wire-contract proof: the real SDK run against this daemon
demo/          Firecracker/Kata experiments the daemon was extracted from
docs/          FEASIBILITY.md, the research document
packaging/     Debian and Arch packaging templates, pinned asset manifest and runtime-dependency list
```

The wire layer (`aiboxd/internal/adapters/inbound/daemon`) is what the SDK talks to. The
lifecycle domain and the four guest/host adapters (Kata agent over ttrpc,
Firecracker + jailer, netns/TAP + egress, OCI artifact store) sit behind ports.
Those five are the real adapters; `fake` is the sixth directory and holds
in-memory doubles for every port. The deep dive, including the seven constraints
the port contracts encode, is in [aiboxd/README.md](aiboxd/README.md).

## Status and limitations

Stated plainly, because the honest envelope matters more than the marketing:

- **`fake` is the default, and its command output is a scripted stub.** It emits
  `hello\n`/exit 0, then exit 7, and never reads the command. It proves the wire
  contract, not that a shell ran. (The script is shared across sandboxes and is
  exhausted after the first two commands, so the resume and snapshot steps assert
  that a command **returned**, not what it printed.)
- **Four routes answer `501` under `fake`** (`stdin`, `fs/write`, `fs/read`,
  `fs/mkdir`), because they need a guest.
- **`-backend=real` needs root and the VM assets** (`make assets` fetches and
  checksum-verifies them), plus an operator-created `-chroot-base` and
  `-cache-dir` on a reflink-capable filesystem.
- **`fs/write` is guest-verified by `make conformance-fs` (13/13).** Delivery
  runs the install as in-guest commands, chunked under the kernel argument
  limit, finished with `mv -f`; the same-mount rename is scoped to the measured
  image.

  The route used to compose a payload whose destination no container could
  read — a real defect, since deleted. It now delivers by running the install
  as commands *inside* the container, the same `Exec` path `fs/mkdir` and
  `fs/read` use, chunked to stay under the kernel's per-argument limit
  (`guestfs.PayloadMax` = 85,992 bytes per chunk) and finished with a single
  `mv -f` (`internal/domain/guestfs/write_argv.go:226-280`). On
  a live guest the 1040-byte write, the 200,000-byte write in 3 chunks (staging
  under `/tmp` then `mv -f`), `fs/read` (text and Buffer) and `fs/mkdir`
  (recursive) all matched the guest's own `md5sum`/`wc -c`/`cat`/`test -d`. In
  that image (`vercel/sandbox/universal:latest`, guest Alpine 3.20.10) the
  rootfs is one ext4 filesystem on `/dev/vdb`, shared by `/tmp`,
  `/vercel/sandbox` and every normal container path (`/home`, `/root`, `/var`,
  `/etc`, `/usr`, `/opt`, `/run`, ...), so the `/tmp` staging → `mv -f` rename
  is same-mount for those paths (measured 2026-12-19); the only separate mounts
  are the pseudo/tmpfs ones (`/proc`, `/sys`, `/dev`, `/dev/pts`, `/dev/shm`,
  `/dev/mqueue`), and a target on one of those (e.g. `/dev/shm`) would be
  cross-device from `/tmp` and is not covered. That is scoped to the measured
  image and layout, not every possible mount or path. Scope remains: entries
  over the 64 MiB `guestfs.MaxEntry` cap are refused `400`, the 256 MiB total
  bound still applies while decompressing, and nothing on the route bounds an
  entry path. See
  [What has actually run on a real guest](#what-has-actually-run-on-a-real-guest).
- **Resume and snapshots are filesystem-only and in-process.** A stopped
  sandbox resumes from its preserved writable rootfs, and an explicit snapshot
  captures that rootfs as an immutable copy other sandboxes can be created from.
  Neither restores the previous VM's **memory**: each resume and each
  create-from-snapshot boots a fresh VM (the guest `boot_id` changes), and the
  guest clock jumps to the new boot. Sync on stop and on capture is best-effort,
  so a crash between the last guest write and the bounded `sync` can lose that
  write. The snapshot **records** live in the in-process `snapshot.SnapshotRegistry`, so a daemon
  restart loses every sandbox and every snapshot record (the on-disk trees are
  collected by the startup sweep); there is no cross-restart durability. The
  backing store must be reflink-capable (XFS/btrfs); a store that cannot reflink
  reports it rather than silently doing a full copy. The wire contract for both
  is proven by `make conformance` (steps 7 and 8) on the `fake` backend, and the
  real-VM half by `make conformance-guest` — **PASS 32/32** (stop/resume: marker
  persists, `boot_id` changes, DNS survives; snapshot round-trip: marker persists
  on the copy, `boot_id` changes, delete is scoped) — and the
  `aiboxd/cmd/resume-spike` harness **PASS** (`marker-persisted boot-id-changed
  exec-ok`). Limits: a legacy stopped entry (stopped before resume existed, or
  without a preserved disk) answers `409 sandbox_not_resumable`; `persistent:true`
  is `400 unsupported_parameter`; there is no CLI snapshot subcommand (snapshots
  are SDK/HTTP only); the internal `meta.json` beside a snapshot's disk carries
  `sizeBytes:0` (the API record carries the true size); the snapshot store is a
  single-daemon cache, since records live in the in-process `snapshot.SnapshotRegistry` and a
  restart sweeps the trees. See
  [`conformance/FINDINGS.md`](conformance/FINDINGS.md) §8.1.1 and §9.1.
- **JSON request bodies are capped at 1 MiB; the `/fs/` routes own larger
  bounds.** `http.MaxBytesReader` wraps every non-`/fs/` request body after
  authorization and route resolution (`requestBodyMaxBytes`,
  `aiboxd/internal/adapters/inbound/daemon/router.go:61-76,136-140`); an over-cap
  body is `400 bad_request` (`request body exceeds 1048576 bytes`) and is
  refused while read, not buffered first. The three `/fs/` routes are exempt
  (`route.isFsRoute()`, `aiboxd/internal/adapters/inbound/daemon/router_routes.go:29-31`): `fs/read` and `fs/mkdir` cap their
  small JSON bodies at 64 KiB (`fsRequestMaxBytes`), `fs/write` caps its
  compressed gzip body at 256 MiB (`guestfs.MaxBody`) and bounds decompressed
  content at 256 MiB total / 64 MiB per entry (`guestfs.MaxTotal` / `guestfs.MaxEntry`).

None of these is hidden in a footnote. A compatibility layer that quietly reports
success is worse than one that documents exactly where its proof stops.

This is an early-version service. The wire contract is proven against
`@vercel/sandbox` `5.4.0` — the version the lockfile installs and the one every
capture in `conformance/` records. `conformance/package.json:14` pins the exact
`"5.4.0"` (not a caret range); later releases may drift and have not been
validated. `aiboxd sdk latest` reports the
pin, the lockfile version and the registry's latest side by side so the drift is
visible rather than discovered.

## Contributing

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
