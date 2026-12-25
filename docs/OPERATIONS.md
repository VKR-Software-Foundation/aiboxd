# Operations: flags, installation and startup

Operational detail moved out of the [aiboxd architecture deep dive](../aiboxd/README.md)
to keep that document readable: the full flag tables, what `install` writes and
why, and the startup lock and orphan sweep. Nothing here is a new claim; the
deep dive links to each section.

## Table of Contents

* [Flags](#flags)
  * [Either backend](#either-backend)
  * [Real backend only](#real-backend-only)
  * [Why `-backend` defaults to `fake`](#why--backend-defaults-to-fake)
  * [What `aiboxd dev conformance` proves](#what-aiboxd-dev-conformance-proves)
* [Installing](#installing)
  * [Hardening and writable paths](#hardening-and-writable-paths)
  * [Capabilities](#capabilities)
  * [Firewall choice and legacy iptables](#firewall-choice-and-legacy-iptables)
  * [Per-VM cgroups](#per-vm-cgroups)
  * [The five files, and what is deliberately not copied](#the-five-files-and-what-is-deliberately-not-copied)
  * [Checksums](#checksums)
* [Startup: the chroot-base lock and the orphan sweep](#startup-the-chroot-base-lock-and-the-orphan-sweep)
  * [Restarting the daemon](#restarting-the-daemon)
  * [The three verdicts](#the-three-verdicts)
  * [Failure rules and logs](#failure-rules-and-logs)

## Flags

`-config` may be written before or after the command:
`aiboxd -config /etc/aiboxd/config.toml run` and
`aiboxd run -config /etc/aiboxd/config.toml` are equivalent. Precedence, highest
first: command-line flags, then the environment, then the `-config` file, then
the built-in defaults. `run` and `config` have no default config path, and
`AIBOXD_CONFIG` is never read; the daemon-client verbs and `status`
auto-discover `/etc/aiboxd/config.toml` when it exists and no explicit `-config`
is given (an explicit flag wins).

`aiboxd config -config PATH [-json]` validates a config file **offline**: no
daemon, no environment, no run flags and no host reads. It does not stat the
assets, open the log file or touch the token file. `-config` is required and has
no default path (it does not auto-discover `/etc/aiboxd/config.toml`), and
`AIBOXD_CONFIG` is never read. It parses the same strict TOML subset as `run`
and prints the values the file actually set, sorted, with `auth-token` always
`(redacted)`. `-json` emits `{"config":…,"values":{…},"log":{…}}` and omits
`log` when there is no `[log]` table. Exit 0 valid, 1 file/config error, 2
usage.

The same command
[edits a setting in place](#the-config-verbs-reading-and-writing-the-file)
as well; when the first positional argument is one of `set`, `get`, `unset` or
`keys` that verb runs instead, and anything else falls through to this
validator, which takes only `-config` and `-json` and so rejects a stray
positional with exit 2. A running daemon can be told to pick up the change; see
[changing a setting on a running host](#changing-a-setting-on-a-running-host).

The daemon's own help is the manual page: `aiboxd help`, `aiboxd <command> -h`.
Each is rendered from the same flag registrations the binary parses, so an
option cannot be documented without existing. Bare `aiboxd` prints the full help
on stdout and exits 0; a bare group (`sandbox`, `sandbox-dev`, `fs`, `sdk`,
`assets`) prints its group page on stdout and exits 0; an unknown top-level
command prints a `Did you mean this?` suggestion block when one is close, then
the usage page, and exits 2; an unknown group verb (`sandbox foo`, `fs foo`,
`sandbox-dev foo`) or `help` argument prints the error and the group or usage
page without a suggestion block, and exits 2. Daemon-client command help pages
(and `status -h`, which adds `-quiet`) show only the connection flags (`-http`,
`-auth-token`, `-token-file`, `-config`) plus the command's own flags; `run -h`
shows the daemon's `RUN OPTIONS`, and the root page shows `GLOBAL OPTIONS` and
`RUN OPTIONS`. `(required)` markers appear only on the root page and `run -h`.

### Either backend

| flag | meaning |
|------|---------|
| `-backend` | `fake` (default) or `real`; selects every adapter the binary wires. An unknown value fails startup |
| `-image` | image reference to launch (default `alpine:3.20`) |
| `-mem` | guest memory in MiB (default `sandbox.MinMemoryMiB`, 256) |
| `-vcpus` | guest vCPU count (default 1) |
| `-exec` | command the demo runs in the guest (default `/bin/sh -c true`) |
| `-gid-policy` | `root` or `from-uid`, for an image whose `User` names only a uid; `AIBOXD_GID_POLICY` is consulted when the flag was not set explicitly; validated at startup and carried into the container spec and the artifact store |
| `-http` | listen address for the Vercel-compatible API (e.g. `127.0.0.1:8081`); empty runs the demo instead. The server serves only the API: the demo's sandbox is not created, so a list does not depend on whether the demo ran. `AIBOXD_HTTP` is consulted when the flag was not set explicitly. The daemon-client verbs (`create`, `list`, `get`, `exec`, `stop`, `start`, `stdin`, `logs`, `fs` and the `sandbox` group) read the same chain (`-http`, then `AIBOXD_HTTP`, then the config file's `http` (auto-discovering `/etc/aiboxd/config.toml` when present and no explicit `-config` is given)) and dial `127.0.0.1:8081` when none of them supplies an address, so `aiboxd list` works against the installed service with no environment |
| `-image-map` | path to an `imagemap.json` replacing the compiled-in table; the map is loaded before anything else so a bad table fails startup with the entry named |
| `-auth-token` | the shared bearer token every request must present as `Authorization: Bearer <token>`. `AIBOXD_AUTH_TOKEN` is consulted when the flag was not set explicitly; the flag wins if both are. **If none of flag, env or config supplies one, `run` generates 32 random bytes and persists them `0600` at the token file** (default `/var/lib/aiboxd/token`, see `-token-file`), printing only the path, so there is nothing to invent or paste. A live `aiboxd install` pre-creates that file as `root:aiboxd` mode `0640` (or fixes an existing token's owner and mode), so members of the `aiboxd` group can read it without `sudo`; the client verbs auto-discover the config and token file. Group membership is privileged: `aiboxd` members can read the token and therefore hold the daemon's full bearer credential: root-equivalent API access, since the API creates and drives root-privileged sandboxes; treat it like the `docker` group and add only trusted users. An existing file is reused byte-for-byte across restarts. A supplied token wins over the file. There is no unauthenticated mode and no default token; an explicitly empty value is an error, not "generate instead". The value is never logged |
| `-token-file` | path of the token file `run` generates or reads and the daemon clients read. Resolution order: `-token-file`, then `AIBOXD_TOKEN_FILE`, then the config file's `token-file` key, then `/var/lib/aiboxd/token`. Moving it off `/var/lib/aiboxd` means its directory must exist and be root-owned (the unit's `StateDirectory=aiboxd` only creates `/var/lib/aiboxd`) |
| `-dns` | the guest's resolver list. Repeatable and comma-separated (`-dns A,B -dns C` accumulates **in order**, because resolv.conf is tried front to back: a plain `StringVar` would keep only the last). Resolution order: `-dns` when set, else `AIBOXD_DNS`, else derived from `/etc/resolv.conf`, **skipping every `127.0.0.0/8` entry** as unreachable from a sandbox netns. When `/etc/resolv.conf` yields only loopback nameservers, the daemon falls back to `/run/systemd/resolve/resolv.conf` and uses its non-loopback nameservers; if that file is absent, unreadable or loopback-only, the previous startup error remains, naming `/etc/resolv.conf` and the `-dns`/`AIBOXD_DNS`/config remedy. A list that leaves nothing usable is a startup error naming the flag and the variable, not an empty resolver. Loopback is refused from `-dns`, `AIBOXD_DNS` and the config file's `dns` with the same named sentinel error (`ErrSystemdResolvedStub`) |

### Real backend only

These exist under `-backend=real` only. The two binaries and the guest images
default to the demo's, and every required path is checked before anything is
constructed:

| flag | meaning |
|------|---------|
| `-jailer`, `-firecracker` | the two binaries the runtime adapter execs; the firecracker basename names the jail and the pid file |
| `-kernel`, `-rootfs` | the guest kernel and the **kata guest rootfs** (`vda`), both booted read-only. Neither is the OCI image: the image is packed into the per-sandbox `vdb`; see [The three drives](../aiboxd/README.md#the-three-drives) |
| `-chroot-base` | **required, no default**: the jailer's `--chroot-base-dir`. `-backend=real` claims this directory **exclusively** for the process lifetime; see [Startup](#startup-the-chroot-base-lock-and-the-orphan-sweep) |
| `-cache-dir` | **required, no default**: the OCI artifact cache. Put it on a reflink-capable filesystem: Btrfs, or XFS with `reflink=1`; ext4, overlayfs and tmpfs do not support reflink. Startup probes this directory and warns when it cannot reflink; per-sandbox disks then fall back to full copies, and a read-only or unwritable cache directory still fails the probe with the underlying I/O error |
| `-netns-dir` | where `ip netns` keeps namespace handles (default `/var/run/netns`); created by `run` if absent and it can |
| `-assets-dir` | the root the four asset paths derive from (default `/usr/share/aiboxd/assets`). Absolute; a relative value is made absolute once against the CWD. A supplied `-jailer`/`-kernel`/etc. wins over the derived path |
| `-vmm-uid`, `-vmm-gid` | one pair, passed to the jailer **and** to the TAP owner, so they cannot drift |
| `-firewall-backend` | the host firewall frontend egress NAT is programmed through: `auto` (default), `iptables` or `nft`. `auto` probes the host: `iptables` when it is installed, else `nft` when it is, else Egress fails with `ErrNoFirewallTool` naming both. iptables wins when both exist; see [Firewall choice](#firewall-choice-and-legacy-iptables). An unknown value fails startup, and naming a frontend the host lacks also fails Egress with `ErrNoFirewallTool`. `aiboxd install` writes the detected value into `config.toml` |

### `-cache-dir` and reflink

Per-sandbox writable disks and snapshots are created with `cp --reflink=always`.
When the filesystem cannot reflink, the cloner removes the partial destination
and retries with `cp --reflink=never`, so a sandbox still runs on a full copy,
correct but multi-megabyte per clone instead of a metadata-cost clone.

Use Btrfs, or XFS with `reflink=1` (check an existing XFS mount with `xfs_info`).
ext4, overlayfs and tmpfs do not support reflink. At startup on `-backend=real`,
aiboxd probes the configured `-cache-dir` with a temporary clone. On an
unsupported filesystem it emits an advisory naming the directory and saying the
daemon will fall back to full copies, and it removes the temporary probe files.
A read-only or unwritable cache directory still fails the preflight with the
underlying I/O error instead of an advisory.

### ARM64 (aarch64) hosts

The real backend supports `amd64` and `arm64` hosts; any other host
architecture is refused at startup with the observed and supported
architectures named. Startup preflight also checks the `-kernel` format against
the host architecture, reading only the kernel header:

* On `amd64`, the kernel must be an x86_64 `bzImage` (the `0xAA55` boot
  signature with `HdrS`) or an ELF64 x86_64 `vmlinux`.
* On `arm64`, the kernel must be a **PE-format ARM64 Image**
  (`arch/arm64/boot/Image`, which the arm64 Kata guest assets ship as
  `vmlinux-*`). An ELF `vmlinux` is refused with
  `aarch64 Firecracker requires a PE-format ARM64 Image kernel, not an ELF vmlinux`.

The guest `boot_args` are unchanged on `amd64`. On `arm64` they prepend
`keep_bootcon` so early boot output survives until the console driver binds.
The serial console stays `console=ttyS0` on both architectures: Firecracker's
arm64 FDT describes the serial device as `ns16550a`, which Linux binds as
`ttyS0`.

Snapshots on `arm64` include the GIC (interrupt controller) state. Per the
[Firecracker v1.17.0 snapshotting documentation](https://github.com/firecracker-microvm/firecracker/blob/v1.17.0/docs/snapshotting/snapshot-support.md),
snapshotting works for both GICv2- and GICv3-enabled guests, but a snapshot can
be restored only on a host with the same GIC version (GICv2 or GICv3) as the
host that created it; restoring across differing GIC versions is not possible.

### Why `-backend` defaults to `fake`

The default is what `aiboxd dev conformance` exercises: it starts the daemon
with a `-config` file and no `-backend`, so the default must be the one that
needs no assets, no root and no jailer. A default of `real` would make the
conformance run a host-dependent test: it would pass only where the assets
happen to be installed, and fail with a missing-asset message that says nothing
about the wire layer being tested.

### What `aiboxd dev conformance` proves

> The conformance gate used to be `make conformance`. It is now
> `aiboxd dev conformance`, which runs the same steps. The other gates remain
> individual `make` targets.

It builds the binary, starts it on a temporary config, and drives the Vercel
Sandbox API end to end through 9 steps: create, the declared-ports route check
(`Sandbox.routes` + `domain(3000)`), get, list, runCommand (stdout
and a non-zero exit), stop, the stop/resume round-trip (`410 sandbox_stopped` →
SDK `withResume` → `GET ?resume=true` → retry once, new session epoch), and the
explicit-snapshot lifecycle (capture, get, list, create-from, delete with
`410 snapshot_not_found` and a scoped delete). It proves the HTTP surface and
the use cases behind it against the scripted `fake` adapters. It does **not**
prove a guest booted: that needs `-backend=real`, a jailer, a kernel and a Kata
rootfs, and is a separate, host-specific run.

The port route step checks the addresses aiboxd emits, not a listener: a route
exists for every declared port and `domain(port)` resolves it, but no traffic is
proxied or forwarded to that port, so nothing answers behind the URL. That
boundary is deliberate: aiboxd reports where a port would be reachable and
does not serve it.

## Installing

`aiboxd assets fetch` populates `assets/` at the repo root. The daemon does not
read that: its compiled-in default is `/usr/share/aiboxd/assets` (pinned by
`TestDefaultAssetsDirIsTheInstalledTree`), and `contrib/aiboxd.service` passes it
absolutely on `ExecStart`. `aiboxd install` is the step that puts it there.

```
aiboxd install                                  # -prefix /usr/local, no -destdir
aiboxd install -destdir /tmp/stage               # same tree under /tmp/stage
aiboxd install -prefix /usr -assets-prefix /srv/aiboxd/assets
aiboxd install -backend real                     # write backend = "real" into config
```

With no `-binary`, `aiboxd install` installs the executable that is running the
command; `-unitdir` defaults to `<prefix>/lib/systemd/system`, so a `-prefix`
install puts the unit under the same prefix as the binary. The systemd unit
template is embedded in the binary (`contrib/embed.go`), so an installed binary
needs no checkout beside it. Install it in two steps: build as yourself, then
run the finished binary as root:

```sh
cd aiboxd
go build -o aiboxd ./cmd/aiboxd
sudo ./aiboxd install -assets-dir "$PWD/../assets" -binary "$PWD/aiboxd"
```

`-assets-dir` defaults to `assets` **relative to the current working
directory**, and the privileged command does not keep your working directory
(it starts in root's), so it must be passed explicitly. `$PWD` is expanded by
your own shell before `sudo` runs, so the operand reaches the installer
absolute. No version `-ldflags` are needed: the release version lives in one file
the binary embeds (`internal/adapters/inbound/cli/versioncmd/VERSION`), so a plain
`go build` embeds it and `aiboxd version` reports it. Linker flags are then
unrelated to the version — a packaging build may still pass symbol-stripping ones
(the Arch template uses `-ldflags "-s -w"`), and they change nothing about what
`aiboxd version` prints.

The Makefile's `install` target used to orchestrate these two steps and is
being retired in favour of the binary installing itself. Nothing needs a build
system at install time, and the privileged step needs no access to the build
tree: a per-user `go` is not on root's `PATH`, so root cannot build, and the
elevated command starts in root's own directory rather than yours, so anything
given as a relative path breaks. Address the privileged step with absolute
paths and it needs nothing but the finished binary and the asset tree.

| what | where | how |
|---|---|---|
| the binary | `<destdir>/<prefix>/bin/aiboxd` | the build you pass with `-binary` (or the running executable), copied with mode 0755 |
| the unit | `<destdir>/<prefix>/lib/systemd/system/aiboxd.service` | generated from the embedded `contrib/aiboxd.service` with `<BINARY>`, `<CONFIG_PATH>` and `<ASSETS_DIR>` replaced by the install options, so a relocated install cannot produce a unit pointing elsewhere |
| a config example | `<destdir>/<configdir>/config.toml.example` (default `/etc/aiboxd`) | mode 0644, always written |
| the config | `<destdir>/<configdir>/config.toml` | mode 0644, created on first install when absent. On a later install it is preserved except for three keys: `assets-dir` (when the file still holds a value an earlier install recorded), `backend` (only when `-backend` is passed) and `firewall-backend` (only when the key is absent, never over an operator value). The installed unit reads this path |
| the assets | `<destdir><assets-prefix>/` | **five files only**, ~138 MB |
| the state directory | `<destdir><state-dir>/` | mode 0755, with `jail/` and `cache/` subdirectories; `<state-dir>` defaults to `/var/lib/aiboxd` |

`-assets-prefix` defaults to `/usr/share/aiboxd/assets`, the binary's own
default, deliberately not derived from `-prefix`. Deriving it would put the
assets at `/usr/local/share/aiboxd/assets` while the binary and the unit still
looked in `/usr/share`, which is exactly the defect this design avoids. Change
it only together with `assets-dir` in the config.

`-state-dir` (default `/var/lib/aiboxd`) and `-log-file` (default
`/var/log/aiboxd.log`) are written into the generated config example and, on
first install, `config.toml`. `[log] file` is always active; the generated
config also always emits active `token-file`, `chroot-base`, `cache-dir` and
`assets-dir` keys, plus `backend = "fake"` or `"real"` from `-backend` and
`firewall-backend` from the host probe (see below), so the daemon uses the
same paths `install` created and `uninstall -purge` removes.
All layout paths (`-prefix`, `-unitdir`, `-configdir`, `-assets-prefix`,
`-state-dir`, `-log-file`) must be absolute, clean, non-root paths with no `..`
segment and no quotes, backslashes or control characters, and must resolve
inside `-destdir` when set; invalid values are refused before any write.
`install` creates the state, jail and cache directories (0755) through its
filesystem seam and refuses a symlinked component under `-destdir`. An existing
`config.toml` is rewritten in place only where it must be: `assets-dir` is
updated when the file still carries a value an earlier install recorded, so a
relocated assets tree is not left stale, `backend` is written when `-backend`
was passed explicitly, and `firewall-backend` is inserted when the file has no
such key (an operator's value is never overwritten). Every other line, comment
and key is preserved byte for byte, including the line endings.

**`install` detects the host firewall backend.** The generated `config.toml` and
`config.toml.example` carry `firewall-backend` set to what the host offers:
`"iptables"` when `iptables` is installed, else `"nft"` when `nft` is, and
`"auto"` when neither is, so the daemon probes again at start rather than being
pinned to a frontend that is not there. The last case also prints a warning on
stderr (naming both tools) and never fails the install: `-backend=fake` needs no
firewall, and a host that will get `iptables` later must still be installable
now. The probe is the same one Egress runs for `auto`, so `install` and the
daemon cannot disagree about a host.

A live install (no `-destdir`) also creates the `aiboxd` group idempotently
(`groupadd --force`), pre-creates `<state-dir>/token` as `root:aiboxd` mode
`0640` (or fixes an existing token's owner and mode while preserving its
contents), prints a `sudo usermod -aG aiboxd <user>` instruction on every live
install (joining the group is the one-time step; then re-login or `newgrp
aiboxd`), and enables and restarts the service:
`systemctl enable <unit path>`, `systemctl daemon-reload`, then
`systemctl restart aiboxd.service`. A missing `groupadd` or `systemctl` warns
and continues; any other failure fails the install. **`aiboxd` group membership
is privileged:** members can read `/var/lib/aiboxd/token` and so hold the
daemon's full bearer credential: root-equivalent API access, since the API
creates and drives root-privileged sandboxes. Treat it like the `docker` group
and add only trusted users. A staged install (`-destdir`) makes no systemctl
calls and skips group and token work entirely, so it needs no root; a package
that wants group access must create the `aiboxd` group itself and set the token
`root:aiboxd` mode `0640`.

**Host runtime dependencies and packaging.** At runtime `-backend=real` invokes
these host tools: `ip` (`iproute2`) for netns, veth, TAP and route lookup;
`iptables` (`iptables`) for egress NAT, with `nft` (`nftables`) used only when
`iptables` is not installed (`-firewall-backend` overrides the probe);
`sysctl` (`procps-ng` on Arch, `procps` on
Debian) for forwarding and proxy-ARP; `cp --reflink=always` (`coreutils`) for
per-sandbox disk reflinks (falling back to `cp --reflink=never` full copies when
reflink is unsupported); `mkfs.ext4` (`e2fsprogs >= 1.43.3`) for packing OCI
layers into ext4 artifacts; and `systemd` for the unit. The Debian and Arch
templates in `../packaging/` (see [`../packaging/README.md`](../packaging/README.md))
list those dependencies. The Arch `PKGBUILD` hash-pins the Firecracker tarball
and Kata archive in `source`/`sha256sums` and stages them into `$srcdir/assets`,
so `aiboxd assets fetch` verifies and extracts offline; the Debian build fetches
the archives at build time (or uses pre-seeded archives). Neither has a
post-install network hook. The templates have not been run through `makepkg` or
`dpkg-buildpackage` in this environment; verify them against the target
distribution's tooling before shipping (see `packaging/README.md`).

### Hardening and writable paths

The installed unit runs the daemon under `ProtectSystem=strict`, so the whole
filesystem is read-only except `/dev`, `/proc`, `/sys`, the unit's own
`StateDirectory` (`/var/lib/aiboxd`) and `RuntimeDirectory` (`/run/netns`), and
the explicit `ReadWritePaths=` entries. The unit adds `/var/log` (the default
`[log] file`) and `-/run/xtables.lock` (optional; only legacy iptables uses it).
`ProtectHome=true`, `PrivateTmp=yes`, `NoNewPrivileges=yes`,
`ProtectKernelModules=yes`, `ProtectKernelLogs=yes`,
`ProtectControlGroups=no`, `ProtectClock=yes`, `ProtectHostname=yes`,
`LockPersonality=yes`, `RestrictRealtime=yes`, `SystemCallArchitectures=native`,
`RestrictNamespaces=net mnt`, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
AF_NETLINK`, and `DevicePolicy=closed` with only `/dev/char/10:232` (kvm),
`/dev/char/10:200` (tun) and `/dev/char/10:257` (userfaultfd) allowed are also
on; Firecracker 1.17's jailer mknods `/dev/userfaultfd` inside the jail, and
without that `DeviceAllow=` the mknod fails `EPERM`. `ProtectKernelTunables=no` is
deliberate: the daemon writes `/proc/sys/net/ipv4/ip_forward` and per-namespace
sysctls. `ProtectControlGroups=no`, `Delegate=yes`, and
`DelegateSubgroup=daemon` are deliberate too: `ProtectControlGroups=yes` mounts
`/sys/fs/cgroup` read-only, so the jailer cannot create per-VM cgroups in the
subtree `Delegate=yes` gives the unit, and `DelegateSubgroup=daemon` keeps the
unit's own cgroup process-free so controllers can be enabled for its children.
`ProtectProc`, `ProcSubset`, `PrivateDevices` and `RestrictSUIDSGID` are
deliberately omitted: the daemon must read `/proc/<pid>/root`,
`/proc/<pid>/exe` and `/proc/<pid>/ns/*` of the dropped-uid VMM, and must see
the KVM and TUN devices.

If you move a path the daemon writes outside those defaults, add it to a
systemd drop-in. This covers a custom `[log] file`, `chroot-base`, `cache-dir`,
`netns-dir`, or `token-file` (including the directory that holds the token):

```
sudo systemctl edit aiboxd
```

```
[Service]
ReadWritePaths=/srv/aiboxd/log /srv/aiboxd/jail /srv/aiboxd/cache /run/aiboxd-netns
```

Paths under `/home` are hidden by `ProtectHome=true`; move them elsewhere or
set `ProtectHome=false` in the drop-in with a clear reason. The installed unit
also creates `/run/netns` as `RuntimeDirectory=netns` with mode 0755 and does
not preserve it across stops; a custom `netns-dir` needs both the drop-in and
an existing directory.

### Capabilities

The unit runs as root and also pins both `AmbientCapabilities=` and
`CapabilityBoundingSet=`, so a host-wide systemd capability restriction cannot
silently remove one and surface as an `EPERM` from `ip` or `kill`.

| capability | sets | why |
|---|---|---|
| `CAP_NET_ADMIN` | ambient + bounding | create netns, veth pairs, TAP devices, and program nft rules |
| `CAP_SYS_ADMIN` | ambient + bounding | namespace and mount setup for the jailer's jail |
| `CAP_CHOWN` | ambient + bounding | give staged jail files to the VMM uid |
| `CAP_SETUID`, `CAP_SETGID` | ambient + bounding | the jailer's `--uid`/`--gid` privilege drop |
| `CAP_DAC_OVERRIDE` | ambient + bounding | write into jail trees whose files may be owned by the VMM uid |
| `CAP_SETFCAP` | ambient + bounding | strip the `security.capability` xattr from image files during ingest |
| `CAP_SYS_PTRACE` | ambient + bounding | read `/proc/<pid>/root`, `exe` and `ns/*` of the RunUID VMM for the confinement check and orphan ownership proof |
| `CAP_FOWNER` | ambient + bounding | `chmod` image-owned files during materialization and sanitising |
| `CAP_KILL` | bounding only | signal the cross-uid VMM on Stop and sweep; root inherits it from the bounding set, so it need not be ambient |
| `CAP_MKNOD` | bounding only | the jailer child creates device nodes; the daemon itself never calls `mknod(2)` |

Deliberately **not** granted: `CAP_NET_RAW` (the nft default uses
`CAP_NET_ADMIN`; a host that must use legacy iptables grants it in a drop-in
below), `CAP_SYS_RESOURCE`, `CAP_SYS_CHROOT` (the jailer uses `pivot_root(2)`),
`CAP_FSETID` and `CAP_NET_BIND_SERVICE`.

### Firewall choice and legacy iptables

Egress NAT is programmed through `iptables` when it is installed and through
`nft` only when `iptables` is absent; `-firewall-backend` names one explicitly
and skips the probe. A host with neither fails Egress with `ErrNoFirewallTool`
naming both. Both frontends present is the ordinary host, because
`iptables-nft` ships beside `nft`, and there `iptables` is the correct choice:
its `-I FORWARD 1` inserts at position 1 of `ip filter FORWARD`, ahead of that
chain's DROP policy and a container engine's jumps into it, while an `nft`
accept in a base chain cannot override a drop in another base chain at the
same hook (nft(8)). The `nft` path needs only `CAP_NET_ADMIN`.

Legacy iptables additionally needs `CAP_NET_RAW` and a writable
`/run/xtables.lock`. The unit does not grant `CAP_NET_RAW`; a host that must use
legacy iptables adds it in a drop-in and creates the lock file before start
with a tmpfiles entry, so the unit's optional `ReadWritePaths=-/run/xtables.lock`
takes effect:

```
# /etc/systemd/system/aiboxd.service.d/legacy-iptables.conf
[Service]
AmbientCapabilities=CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_RAW
```

```
# /etc/tmpfiles.d/aiboxd-xtables.conf
f /run/xtables.lock 0600 root root -
```

The leading `-` in `ReadWritePaths=-/run/xtables.lock` means systemd ignores the
path when it does not exist, which keeps nft-only hosts bootable. It is a no-op
until the file exists at service start; if the file is missing then, legacy
iptables cannot create it under `ProtectSystem=strict`. Create it first with the
tmpfiles entry (or `touch /run/xtables.lock`) before starting the unit.

**nft teardown is handle-based.** `nft delete rule` in nft 1.x takes a rule
HANDLE, not a rule body: `nft delete rule ip aiboxd forward ip saddr … accept`
is rejected with `Error: syntax error, unexpected ip, expecting handle`. Egress
teardown therefore lists the chain with `nft -a list chain ip aiboxd <chain>`,
reads the `# handle N` comment printed beside the matching rule, and deletes it
with `nft delete rule ip aiboxd <chain> handle <N>`, repeating (bounded) until
no matching handle remains. A chain that does not exist yet is the converged end
state. When removing rules by hand, use the handle form:

```
nft -a list chain ip aiboxd forward
nft delete rule ip aiboxd forward handle 3
```

### Per-VM cgroups

Every Firecracker VMM launched by `-backend=real` is placed by the jailer in its
own cgroup v2 leaf. The unit runs the daemon with `DelegateSubgroup=daemon`, so
`/proc/self/cgroup` shows `/system.slice/aiboxd.service/daemon`. The daemon
derives the parent cgroup from that v2 line: a trailing `daemon` subgroup is
stripped before appending the shared `aiboxd` parent, so the jailer creates
leaves under
`/sys/fs/cgroup/system.slice/aiboxd.service/aiboxd/<sandbox-id>`. A daemon
started outside the unit whose v2 path is `/system.slice/aiboxd.service` derives
the same parent. When `/proc/self/cgroup` has no non-root v2 path (for example a
cgroup v1 host or a container whose cgroup is the root), it falls back to the
default `/sys/fs/cgroup/aiboxd/<sandbox-id>`. The limits are
derived from the sandbox request: `memory.max` is the guest memory in bytes,
`cpu.max` is `<vcpus> * 100000 100000`, and `pids.max` defaults to 1024. Per-VM
cgroups are **on by default**. If the jailer cannot create the cgroup or write a
limit, the boot fails; there is no silent fallback. To opt out, the composition
root must set the firecracker adapter's `Cgroup.Disabled = true` (there is no
CLI flag or config-file key for it yet).

`Delegate=yes` gives the unit its own cgroup subtree so the jailer may create the
parent `aiboxd` cgroup, the per-VM leaf, and enable the controllers along the
chain; `ProtectControlGroups=no` keeps `/sys/fs/cgroup` writable for that.
`DelegateSubgroup=daemon` moves the daemon into a child cgroup and leaves
`aiboxd.service` process-free: a cgroup with processes cannot enable controllers
for its children (the kernel's no-internal-process rule), so without the
subgroup the jailer's write to `aiboxd.service/cgroup.subtree_control` fails
with `EBUSY`. The host must have cgroup v2 mounted at `/sys/fs/cgroup` with the
`cpu`, `memory` and `pids` controllers available; check
`cat /sys/fs/cgroup/cgroup.controllers`. A missing controller or a non-delegated
unit makes the jailer exit non-zero and the boot fail with its stderr quoted.
The legacy cgroup v1 hierarchy is available only by setting the adapter's
`Cgroup.Version = "1"` (with `memory`, `cpu` and `pids` mounted).

Cleanup: Stop removes the per-VM leaf after the VMM is gone and the jail tree is
removed. The startup orphan sweep removes the leaf of each dead jail it sweeps.
Only the leaf is ever removed; the shared `aiboxd` parent cgroup (under the
derived parent path) is never deleted. A cleanup failure is non-fatal: Stop
still succeeds and the sweep logs a warning naming the cgroup path.

### The five files, and what is deliberately not copied

The five copied files are the output of the installer's asset plan
(`planAssetsFor` in `internal/adapters/outbound/host/install/layout.go`, whose
public form is `PlanAssets`), and they are the five outputs of `fetch.Plan`,
which are also the daemon's four defaults plus the kernel symlink. The list is
also exposed as the `INSTALL_ASSETS` Makefile variable. Everything else in
`assets/` is an **input** to the provisioner, not something the daemon reads:

| in `assets/` | size | copied? |
|---|---|---|
| `kata/kata-static-4.4.0-amd64.tar.zst` or `kata/kata-static-4.4.0-arm64.tar.zst` | 999 MB (amd64) | **no**: an input (`InputArchives`); re-fetched, not installed |
| `kata/rootfs-extracted/` | 156 MB | **no**: scratch from an extraction |
| `boot/`, `firecracker/`, `rpm/` | small | **no**: scratch/local notes and scratch |
| the five `INSTALL_ASSETS` files | 138 MB | **yes** |

The whole of `assets/` is 1.3 GB; the installed tree is 138 MB.

`install` is idempotent (atomic temp-file writes replace an existing file) and
**fails loudly before writing anything** if any of the five is absent, because a
unit installed beside no assets is a `Restart=on-failure` loop. It only
`Lstat`-checks presence and does not hash-verify: run `aiboxd assets verify`
first. Each file is written to a temp file in the
destination directory, `fsync`'d, renamed into place, and the destination
directory is `fsync`'d; a symlink is replaced atomically the same way, so an
interrupted install cannot leave a half-written binary, unit or link (the
directory `fsync` ignores `EINVAL`/`ENOTSUP`). The config file is the exception:
an existing `config.toml` is edited in place rather than replaced, so `install`
updates `assets-dir` (when it still holds a value an earlier install recorded) and
`backend` (when `-backend` was passed) and preserves every other line, comment and
key byte for byte.

`make uninstall` on a live system first stops and disables `aiboxd.service`
(`systemctl stop aiboxd.service`, `systemctl disable aiboxd.service`), removes
the eight installed files it wrote (binary, unit, config example and five
assets), then runs `systemctl daemon-reload`; a `-destdir` uninstall makes no
systemctl calls. A missing `systemctl` warns and continues. It leaves empty
directories in place and never `rm -rf`s the asset root: that path may hold an
operator's own files, and deleting the wrong tree is worse than having no
uninstall. `/etc/aiboxd/config.toml`, `/var/lib/aiboxd` (the generated token,
the jail) and `/var/log/aiboxd.log` are kept for the same reason: they are
state or operator settings, not installation. The `aiboxd` group is
intentionally left in place.

`aiboxd uninstall --purge` (or `make uninstall-purge`) performs the same
eight-file removal and then additionally removes `<configdir>/config.toml`
(default `/etc/aiboxd/config.toml`), the state directory recursively (the
generated token, jail and cache) and the log file. Those two default to
`/var/lib/aiboxd` and `/var/log/aiboxd.log`; `uninstall -state-dir` and
`-log-file` override them for the purge, and the `make` wrapper uses the
defaults. The same path rules apply to every layout path: relative, root, `..`
and TOML-unsafe values are refused before anything is removed, and every
installed path and purge target must resolve inside `-destdir` when it is set
(a target that escapes it is refused before any removal). Symlinked components
under `-destdir` are refused during purge. Every removal honors `-destdir`, the asset root and parent
directories are kept, missing paths are ignored so a second purge is a no-op,
and symlinks are removed as links without traversal. `-config` is accepted but
ignored: purge uses `-configdir`, `-state-dir`, `-log-file` and the defaults and
does not discover custom log or state paths from a config file. The `aiboxd`
group is left in place even with `--purge`.

### Checksums

`aiboxd assets fetch` verifies every asset against a per-architecture hash
pinned in `internal/adapters/outbound/host/assets/fetch/pins.go`, never
against a Makefile variable, so the checksum and the code enforcing it cannot
drift apart. The Firecracker tarball is verified against the checksum published
in the release's `firecracker-v1.17.0-<arch>.tgz.sha256.txt` asset (`-x86_64`
or `-aarch64`) before extraction, and its two binaries against the hashes from
the release's own `SHA256SUMS` after extraction; both are pinned per
architecture in `fetch/pins.go`. **Kata publishes no checksum file**, so the
kata artifacts (tarball, vmlinux, p1.erofs) are **TOFU
(trust-on-first-use)**: the observed sha256 was pinned on 2026-12-18 for amd64
and 2026-12-22 for arm64, with the dates recorded. A pinned TOFU hash still
catches a corrupted download, which is the point, but it does not prove the
upstream artifact untampered.

**`p1.erofs` is not a member of the kata tarball.** Listing
`kata-static-4.4.0-amd64.tar.zst` with `tar --zstd -tf` shows no `.erofs`
member; it carries `kata-containers*.img` instead. That is not a gap in
`aiboxd assets fetch`: it is why the carve exists. The tarball supplies the
kernel and the disk image; the provisioner derives the rootfs from the image's
partition 1. `verified` 2026-12-18.

## Startup: the chroot-base lock and the orphan sweep

Shutdown does not stop sandboxes. `serveHTTP` stops accepting requests on
`ctx.Done()` and waits for in-flight handlers plus the tracked detached command
streams (detached commands and the drains of disconnected streams) to finish,
all bounded by one 10-second shutdown timeout; if that deadline passes it
returns a wrapped error naming the wait rather than hanging. It still walks no
`Repo` entry and signals no VMM. That is not an oversight in the request path;
it is a consequence of the spawn: `Boot` starts the jailer with
`SysProcAttr{Setsid: true}`, deliberately, so the VM does not share the daemon's
session. The sandbox and snapshot records are persisted across restarts (see
below), but a persisted record is bookkeeping, not a running process: it cannot
make the previous daemon's VMMs stop. The daemon therefore starts on top of
whatever a previous life had left behind (live VMMs and jail directories that
no code would ever remove), unless the startup sweeps below reclaim them.

`Pdeathsig` was considered for this and **rejected as insufficient**.
`PR_SET_PDEATHSIG` is cleared across `execve`, and the jailer `execv`s into the
VMM, so a death signal set on the jailer cannot reach the process that actually
orphans. It is not a fix and not a planned one. What replaces it is a startup
sweep, which is the only point where the host's own state can be reconciled:
the daemon is about to own the base again, and its record store is rebuilt from
the persisted manifests (or empty on a first start).

**Persisted state.** On `-backend=real`, sandbox and snapshot records survive a
restart as two single JSON manifests under `<cache-dir>/state`:
`sandboxes.json` and `snapshots.json`, each `{"version":1,"records":[...]}` in
camelCase. Every successful aggregate mutation rewrites the relevant manifest
atomically (a temp file in the same directory, `fsync`, `rename`, then an
`fsync` of the directory), and a save failure is logged (`persist state: ...`)
without stopping the daemon. Commands remain ephemeral and are not persisted.
`-backend=fake` stays ephemeral and never reads or writes the state directory.

At startup, before the artifact sweep and before a listener is bound, the real
backend loads both manifests. A missing manifest is an empty list; malformed
JSON, an unknown version, or a record with an invalid id, state, status or
attachment is a **startup failure** naming the manifest and record, so the
artifact sweep never runs on a partial or corrupt view and cannot delete disks a
live record still names. Loaded sandboxes are restored and reconciled: any
sandbox left in Pending, Booting, Ready, Stopping or Snapshotting becomes
Failed, its machine ref is cleared to 0 and its live network handles (namespace
and TAP) are dropped while the address metadata and snapshot fields are kept;
Stopped and Failed records keep their state, with any machine ref and live
handles cleared the same way. Loaded snapshot records,
including deleted ones, are restored into the registry. The artifact sweep then
receives the restored live sets (every stored sandbox id and every
created, unexpired snapshot id), so their directories are kept and only unnamed
transient directories are removed.

Three things happen before `net.Listen`, in this order, and the order is the
contract:

1. **The lock.** `-backend=real` takes `LOCK_EX|LOCK_NB` on
   `<ChrootBase>/.aiboxd.lock` and holds the descriptor for the process
   lifetime. **A second daemon pointed at the same base fails to start**, with
   the systemd-aware message when the holder is a service:
   `aiboxd is already running as a systemd service (pid N); use systemctl status aiboxd or systemctl restart aiboxd (lock: <path>)`
   (or the equivalent naming another unit), and
   `another aiboxd holds the chroot base lock: <path>` (`ErrLockHeld`) otherwise.
   It fails, it does not warn and it does not wait: `LOCK_NB` is deliberate,
   because a daemon blocking on a held lock under a service manager looks like a
   slow start with no error. `-backend=fake` takes no lock and creates no lock
   file at all. `aiboxd status` probes the lock read-only with a non-blocking
   shared lock; a root-owned 0644 lock probed by a non-root uid reports held
   with an unknown holder rather than "not running".
2. **The sweep**, under that lock. `Runtime.SweepOrphans` reads one level,
   `<ChrootBase>/<exec-base>/`, and never walks deeper: deeper would find a
   jail's own `root/` and treat a jail's contents as a jail. A missing jail level
   is "swept nothing", not an error; a stray non-directory at that level is left
   alone.
3. **The netns reconcile**, still under the same lock and AFTER the jail sweep.
   Sandbox ids restart at `sb-1` on every daemon process and `netnsName` is a
   pure function of the id, while `<NetNSDir>` (`/var/run/netns`) is outside
   `-chroot-base` and survives a restart; without this the first post-restart
   create collides `EEXIST` with the previous daemon's handle. A handle is
   deleted **only** when no process holds its nsfs inode: each `netns-*`
   handle's `(st_dev, st_ino)` is matched against every `/proc/<pid>/ns/net`.
   Inode matching is the only available proof of liveness: the handle is
   reachable only through the bind mount held by processes started with
   `--netns <NetNSDir>/<NetworkID>`, and `kill -0` cannot attribute a pid to a
   namespace. A handle that cannot be stat'd is **kept**, and an unreadable
   `/proc` aborts the reconcile rather than deleting everything. Delete-then-add
   and per-boot-unique names are both rejected: the first steals a live
   namespace, the second contradicts the id-derived name and hides surviving
   orphan VMMs from `ip netns list`. `Attach` applies the same rule at the point
   of use: it deletes a namespace only when its own `ip netns add` succeeded,
   so an `EEXIST` never runs `ip netns del` on somebody else's (possibly live)
   namespace.

### Changing a setting on a running host

`systemctl reload aiboxd` sends the daemon `SIGHUP`. The unit carries
`ExecReload=/bin/kill -HUP $MAINPID`, so the reload reaches the process rather
than re-reading unit files. `aiboxd config set KEY VALUE -reload` performs the
file edit and sends the same signal for you; without it, edit the file and run
`systemctl reload aiboxd`.

**A reload does not stop or restart sandboxes.** It changes daemon settings
only. Live VMMs keep the values they booted with, and the listener keeps
listening on the address it bound.

What a reload picks up, and what it cannot:

| class | keys | why |
|---|---|---|
| reload applies | `auth-token`, `dns`, `max-sandboxes`, `vmm-no-file`, `vmm-no-file-ceiling` | each is read per request or per new sandbox, so replacing it is a store update |
| restart required | `assets-dir`, `backend`, `cache-dir`, `chroot-base`, `firewall-backend`, `http`, `netns-dir`, `vmm-gid`, `vmm-uid` | baked into the listener, the jail root, the cache or asset tree, the egress frontend, or the VMM process identity at startup |

For a restart-required key the daemon logs `reload refused: <key> (restart
required)` and keeps serving. A `dns` reload affects sandboxes created after it,
not ones already running.

Two properties matter more than the key sets:

**Every key is validated before any is applied.** A reload parses and checks the
whole file first, so a rejected value cannot leave the daemon half-reloaded with
some keys updated and others still at their old values.

**A bad reload never takes the daemon down.** A malformed config is logged and
ignored, and the daemon keeps running on its previous values. The same holds for
a config file deleted since startup. The send is not confirmed by the caller, so
check `journalctl -u aiboxd` after a reload if the outcome matters. A daemon
that dies on a bad reload is worse than one with no reload at all, which is why
the failure mode is "ignore and log" rather than "exit and let `Restart=` bring
it back".

Before the handler existed the daemon caught only `SIGINT` and `SIGTERM`, so
`SIGHUP` took the default action and killed it; a `systemctl reload` would have
been an outage. Anything scripted against the older binary should not assume
either behaviour.

### The `config` verbs: reading and writing the file

Reading needs no privilege: the installed config is mode `0644` and owned by
root, so any local user can run `get` and `keys` directly. (The daemon's token is
different: that file is `root:aiboxd` mode `0640`, readable by the `aiboxd`
group. The config is not chowned to that group.) The two verbs that
write need root, because the file is owned by root. That is deliberate: the
config carries the daemon's bearer token path and listen address, so whoever can
rewrite it can redirect the daemon. The read/write split follows from the file's
own mode rather than from anything the verb decides. The verbs need write
permission on the file, not on its directory, and leave the file's mode and owner
untouched.

`set` prints one line classifying the change (`reload will apply` or
`restart required`), using the key sets in the table above. With `-reload` on a
restart-required key it sends nothing and names the reloadable keys instead:

```
aiboxd config set: http needs a restart; -reload not sent (reloadable keys: auth-token, dns, max-sandboxes, vmm-no-file, vmm-no-file-ceiling)
```

`set` rewrites the one line and preserves every other line, the quote style, CRLF
endings and the trailing newline, reusing the TOML handling the installer uses. A
value that would make the file invalid is refused by the same validator
`config <path>` runs, and the file is left untouched. The write goes to the
file's own inode (open, write, `fsync`, close), which keeps the mode and the
owner exactly as they were. It deliberately does *not* use a temp file and
rename: `rename(2)` needs write permission on the containing directory, which a
caller editing a root-owned file does not have. The accepted trade-off is that a
write interrupted mid-way can leave the file truncated; the guard is that the
candidate is validated before the call, so every refusal happens first.

Two things the verbs refuse rather than guess at. A path that does not exist is
not created: creating a config is `install`'s job, and a `set` that materialised
a one-key file would start a daemon on defaults with the intended value buried. A
key with no top-level line in the file is not added, because `set` rewrites an
existing line and does not append one:

```
FAILED: "max-sandboxes" is not set in /tmp/opencode/cfg.toml
```

`-json` emits the change as one object, including the previous value and the
reload class:

```json
{"changed":true,"key":"max-sandboxes","previous":"4","reload":"reload will apply","value":"8"}
```

To prove a config file without a daemon, `aiboxd config <path>` validates it and
exits non-zero on refusal.

### Restarting the daemon

**Stop sandboxes before restarting aiboxd.** Shutdown does not stop VMMs, and a
restarted daemon starts with fresh in-memory state: its startup sweep treats
proven orphan VMMs as litter to kill, and the netns reconcile removes handles no
process holds. The reconcile itself is inode-safe and never deletes a handle a
live process still holds, but a restart while sandboxes are expected to keep
running will still kill those VMMs through the sweep. Use `sandbox stop` (or the
equivalent API call) for every live sandbox first, then restart the service.

### The three verdicts

Per jail directory there are exactly three verdicts, decided in this order:

| state | verdict |
|---|---|
| no pid file, unparsable, or non-positive pid | remove the jail, no signal: the proof is not even consulted |
| pid not alive | remove, no signal |
| pid alive but a zombie | remove, no signal (only reaping is outstanding, and reaping belongs to whoever spawned it) |
| pid alive, ownership **proven** | `SIGKILL`, then the existing 2 s `awaitGone`, then remove |
| pid alive, ownership **not** proven | **keep the directory, log one line, never signal** |

**A pid is signalled only if ownership is proven by all three probes.** Anything
less is kept and logged. That rule is the reason this is safe to run as root: the
default outcome for a process whose ownership cannot be shown is no action at all.
The proof is in `sweep/ownership.go`:

1. `/proc/<pid>/root/fc.json` stats: the process is chrooted into a jail of this
   layout (`errProbeJailConfig`).
2. `/proc/<pid>/exe` reads back as `/<exec-base>`: the process runs the jail's
   own copy of this adapter's configured binary (`checkJailExec`,
   `errProbeExecFile`).
3. `/proc/<pid>/root/serial.log` stats: this adapter's `launch()` created it, so
   this adapter booted this jail (`errProbeConsole`).

Each failure has its own named error, so the kept-jail line says *which* probe
failed. The proof reads `/proc` only; it never signals and never mutates. A kill
that cannot be confirmed gone keeps the tree for the same reason `Stop` does:
the tree is the evidence, and unlinking it under a live VMM is worse than
leaving it. The signal is a single pid, never a process group.

The safety rule in this table is why constraint 2 in the deep dive is
load-bearing here too: the proof is reachability and identity through the
process's own root and its own executable, **not** a string compare of
`readlink /proc/<pid>/root` against the jail path. `sweep/ownership.go` states
that rejection and cites `ports/runtime.go` and the demo's confinement section,
which prints that readlink string for the record only and asserts reachability
instead (see constraint 2).

### Failure rules and logs

Failure rules differ, and deliberately so:

- **A sweep error is logged and startup continues**
  (`"startup sweep failed (continuing): %v"`). An untidied base is recoverable;
  a control plane that refuses to serve is not.
- **A lock error fails startup**. Two owners of one chroot base would sweep each
  other's live jails.
- **A corrupt persisted manifest fails startup** before the artifact sweep runs,
  naming the manifest and the reason; a sweep on a partial view could delete
  disks a live record still names.

On success the log is one summary line per step (format exactly
`startup sweep: %d jail(s) removed, %d orphan(s) killed, %d kept` for the jails
and `startup netns reconcile: %d netns handle(s) removed, %d kept` for the
namespaces). Under `-backend=fake` none of this runs and there is no summary
line.

The VMM's behaviour on daemon death at the kernel level (whether a `SIGKILL`ed
daemon's `Setsid` VMM genuinely survives) is **not established here**. It is
unverified pending a probe. The sweep does not depend on the answer: it also
clears the dead-directory case, and it is correct whether or not the VMM
survived.
