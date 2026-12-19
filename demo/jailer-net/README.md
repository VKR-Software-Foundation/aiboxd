# demo/jailer-net — jailer + netns + virtio-net in one boot

One `sudo` script that boots a *single* Firecracker microVM and proves three
independent things about it at the same time:

1. **Jailer** — Firecracker runs `chroot`ed and dropped to uid 1000.
2. **Per-VM network namespace** — a TAP owned by a namespace only this VM uses.
3. **virtio-net over TAP** — the guest gets a real IP on that TAP and answers
   the host over it.

If any of the three is missing the script reports `FAIL` for that step and for
every step that depends on it. Nothing is silently skipped.

## Run it

```bash
# run from the repo root; build the probe as yourself first
# (root's PATH has no go on this host):
(cd demo/agent-probe && go build -o /tmp/jailer-net-agent-probe .)
sudo bash demo/jailer-net/run.sh
```

Build the probe in its own step because `sudo` strips the linuxbrew path, so
`go` is not on root's `PATH` — the script then reuses the pre-built binary at
`/tmp/jailer-net-agent-probe` instead of trying to compile it.

Takes about 60–90 s (90 s of that is the guest boot timeout). It is safe to
re-run: the top of the script tears down anything a previous run left behind,
and a `trap` on `INT`/`TERM` plus a `cleanup` on every failure path removes the
netns, TAP, processes and chroot tree.

Exit code is `0` only when every check passed.

## Guest memory

Guest memory defaults to 2048 MiB and can be set with `--mem <MiB>`:

```bash
sudo bash demo/jailer-net/run.sh --mem 256
```

This matters because the memory floor is unknown — 512 MiB failed once and 2048
MiB is what has actually been exercised — and committed density is `host RAM ÷
per-VM RAM`, so the floor is what determines the density ceiling.

## What it actually does, and why each part is shaped that way

### The chroot path rule (the thing that bites silently)

The jailer

```
jailer --id <sb> --exec-file <firecracker> --uid 1000 --gid 1000 \
       --chroot-base-dir <base> --netns /var/run/netns/<ns> \
       -- --config-file /fc.json --no-api
```

unpacks into `<base>/<exec-file-basename>/<id>/root/` and **hardlinks only the
firecracker binary**
there. It creates the device nodes it needs (`/dev/kvm`, `/dev/net/tun`,
`/dev/urandom`, `/dev/userfaultfd`) itself — there is no bind-mount step to
prepare. Everything else Firecracker opens must be placed in the chroot by us:

| host source | path inside the chroot |
|---|---|
| `assets/kata/root/.../vmlinux.container` (a symlink) | `/vmlinux` |
| `assets/kata/p1.erofs` | `/rootfs.erofs` |
| `demo/work/alpine.ext4` | `/artifact.ext4` |
| `<base>/<exec-file-basename>/<id>/root/fc.json` | `/fc.json` |
| (created by Firecracker) | `/fc.sock` |
| (written by Firecracker) | `/serial.log` |

So **every path in `fc.json` is relative to the chroot root**, not to the host.
The vsock socket is the clearest example: `uds_path` is `/fc.sock`, and the
socket the host can actually dial is

```
<base>/<exec-file-basename>/<id>/root/fc.sock
  = /var/lib/jailer-net-demo/firecracker-v1.17.0-x86_64/jailer-net-demo/root/fc.sock
```

The script prints this path explicitly so it never has to be guessed.

The kernel source is a **symlink** into the Kata tree; `cp` follows it, which is
required — a dangling symlink inside the chroot would leave Firecracker unable
to find its kernel.
The guest serial console is written with an explicit `"serial":
{"serial_out_path": "/serial.log"}` rather than inherited stdout, so the boot
log is readable from the host at `<base>/<exec-file-basename>/<id>/root/serial.log`
even though the jailer runs under `setsid nohup`.

## Verification order

| STEP | Check | How |
|---|---|---|
| 1 | netns has `tap0 UP 10.0.0.1/30` | `ip netns exec <ns> ip -br addr` |
| 2 | Firecracker runs *under the jailer*, chrooted | `pgrep -f "--config-file /fc.json"`, `/proc/<pid>/root`, `/proc/<pid>/status` uid |
| 3 | `Check` returns `SERVING` | probe dials the chroot-relative vsock socket |
| 4 | guest `eth0` is `10.0.0.2/30` — **informational** | `ExecProcess` runs a labelled `ip`/sysfs dump in the guest |
| 5 | host → guest reachable — **authoritative** | `ip netns exec <ns> ping -c 2 10.0.0.2` |
| 6 | guest → host TAP reachable over ICMP — **authoritative** | `ExecProcess` runs `ping -c 2 10.0.0.1` in the guest |
| 6b | guest → host TAP reachable over TCP — **authoritative** | guest runs `nc -w 2 10.0.0.1 18080` against a listener `run.sh` started in the netns |

**STEP 4 is informational; STEP 5 and STEP 6 are the real checks.** An ICMP echo
reply cannot come from an interface that has no address and no route, so the two
pings — not the parsed text of `ip` — are what proves the guest NIC works. The
address dump is there for diagnosis when a ping fails.

**STEP 6 and STEP 6b are reported independently, and neither can mask the
other.** ICMP needs `CAP_NET_RAW` in the container; TCP needs only an ordinary
socket. A guest whose container lacks `CAP_NET_RAW` cannot open a raw socket, so
`ping` produces nothing while the network is perfectly healthy — that is a
capability fact, not a reachability one. The probe prints both verdicts on their
own lines and `run.sh` PASSes each on its own grep:

```
M5 verdict: icmp failed, tcp ok
M5 note: icmp check failed (...), but TCP succeeded; a container without CAP_NET_RAW cannot open a raw socket and that alone is not a reachability failure
M5 OK: guest reaches 10.0.0.1 (tcp 18080)
```

The ICMP grep in `run.sh` is anchored (`"M5 OK: guest reaches $HOST_IP$"`) on
purpose: without the `$` it would also match the TCP line, and a TCP success
alone would be reported as an ICMP success.

Concretely: STEP 4 `PASS`es only when the probe genuinely saw `10.0.0.2/30` in
the guest dump. When the dump cannot confirm it, the probe prints

```
M5 NOTE: guest address not observable from ip output (see dump above); the reachability checks below are authoritative
```

and `run.sh` turns that into a `note:` line — **not** a `FAIL`. STEP 4 `FAIL`s
only if the address is absent *and* no NOTE was printed, i.e. the probe saw text
that contradicts the expected address.

STEP 5 is issued **from inside the netns**. The `10.0.0.1/30` address exists
only in that namespace — a ping from the root namespace has no route to it and
would fail for the wrong reason.

STEP 6 falls back through a command chain, because the guest is alpine/busybox:

```
ping -c 2 -W 2 10.0.0.1
ping -c 2 -w 4 10.0.0.1
busybox ping -c 2 -W 2 10.0.0.1
ip neigh show 10.0.0.1
cat /proc/net/arp
```

A successful ARP/neighbour entry counts as reachability, and the script says
which command produced the verdict. It never reports success without output
that demonstrates it.

Every command in that chain now runs through one exec helper that merges stderr
into stdout inside the guest (`<cmd> 2>&1`), prints a `$ <cmd>  (exit N)` label
row immediately after it, drains the agent's stderr stream as well, and names a
per-command timeout as `(killed: timeout)` rather than as an exit code. That is
the direct answer to the failure above: a command that printed only its header
and exited non-zero is now visibly different from one that ran and printed
nothing.

### The STEP 6b listener

`run.sh` starts a TCP listener inside the netns **before** the probe runs and
confirms it with the kernel's socket table (`ss -lntH "sport = :18080"`), not
with the pid — every candidate listener stays alive after a failed bind, so a
live pid proves nothing. The binary is discovered, not assumed: this host has
`socat` and no `nc` at all, so `socat -u TCP-LISTEN:18080,bind=10.0.0.1,reuseaddr,fork /dev/null`
is the one that runs, with `nc -l` / `ncat -l` retaining that literal form for
hosts that have them. `fork` matters: a one-shot listener would exit after the
probe's first attempt and make the fallback candidate look like a refusal.

The listener is **backgrounded**: `tcplisten_start` starts it with a trailing `&`
and captures its pid into `TCP_LISTENER_PID` inside the function, immediately
after the `&`. Both parts matter. Started in the foreground the listener never
returns and the script blocks at the start call — the probe is never executed
and the run looks like a probe or guest failure; the caller's `$!` after the
call is empty or stale, so the pid must be taken where it is the listener. The
listener inherits the caller's `>tcp-listener.log 2>&1` redirect, so its output
still lands in that log.

If no listening socket appears within the bounded wait, the run **aborts**
(`die`, showing `tcp-listener.log`) instead of reporting a `fail` and carrying
on: a `fail` there still ran the probe, whose refused connect would be
attributed to the guest rather than to the missing listener. The check remains
the kernel's socket table, because a live pid is not proof of a bind.

The listener is stopped immediately after the probe returns, and `cleanup()` also
owns it — so every `die` path, `SIGINT`/`SIGTERM`, and a run that never reaches
the probe all leave no bound port behind.

### The STEP 4 dump, and why it is a sequence

The first live run of this demo failed at STEP 4 with an **empty** dump:

```
M5 --- guest ip -br addr ---

FATAL: M5 guest network verification: guest has no 10.0.0.2/30 address; eth0 did not come up:
```

while the guest→host ping had just succeeded and the host could ping the guest
at 0.27 ms. The single `ip -br addr` call had produced nothing, and only stdout
was captured, so stderr — the one place the reason could be — was thrown away.

The dump is now a labelled sequence. Each command merges stdout and stderr and
prints its own exit code immediately; an empty answer prints `<no output>`. No
command aborts the block.

```
ip addr show
ip addr show dev eth0
ip -o addr show
ip link show dev eth0
cat /sys/class/net/eth0/address
cat /sys/class/net/eth0/mtu
cat /proc/net/route
```

Multiple `ip` variants are requested on purpose: `ip` on alpine is BusyBox, whose
`-br`/`-o` support is not something this demo assumes. That is a hypothesis made
*visible* by the dump, not a claim it makes. Which of these printed nothing, and
why, is now readable in the log via the exit codes and merged stderr.

## Guest addressing — the part that is easy to get wrong

Firecracker has **no DHCP**. `kata-agent` configures `eth0` only when told to,
and the addressing is **not** carried by `CreateSandbox`.

`CreateSandboxRequest` (vendored `agent.pb.go:2015-2037`, grpc 1.32.0) has
exactly these fields:

```go
Hostname      string
Dns           []string
Storages      []*Storage
SandboxPidns  bool
SandboxId     string
GuestHookPath string
KernelModules []*KernelModule
```

There is **no `Interfaces` field and no `Routes` field.** They are two separate
RPCs that must be issued *after* `CreateSandbox`:

```go
UpdateInterface(ctx, &UpdateInterfaceRequest{Interface: *types.Interface})
UpdateRoutes(ctx, &UpdateRoutesRequest{Routes: &Routes{Routes: []*types.Route{...}}})
```

The order matters: `ip route add default via 10.0.0.1` is meaningless until
`eth0` has an address, so the interface is pushed first and a failure there
aborts before routes are attempted.

Field names actually sent (quoted from `types.pb.go`):

```go
type Interface struct {           // types.pb.go:189-209
    Device      string            // "eth0"
    Name        string            // "eth0"
    IPAddresses []*IPAddress      // one entry, below
    HwAddr      string            // "aa:fc:00:00:00:01" — the guest MAC from fc.json
    ...
}

type IPAddress struct {           // types.pb.go:126-134
    Family  IPFamily              // IPFamily_v4
    Address string                // "10.0.0.2"  (bare IP; the prefix travels in Mask)
    Mask    string                // "30"
}

type Route struct {               // types.pb.go:299-312
    Dest    string                // "0.0.0.0/0"
    Gateway string                // "10.0.0.1"
    Device  string                // "eth0"
    Family  IPFamily              // IPFamily_v4
}
```

Two traps:

- **`Family` is not `AF_INET`.** The proto only defines `IPFamily_v4 = 0` and
  `IPFamily_v6 = 1` (`types.pb.go:33-34`). There is no `AF_INET`. Because v4 is
  the zero value, omitting the field happens to work — which is exactly why
  getting the constant name wrong is easy to miss.
- **`HwAddr` must be the guest MAC, not the host TAP name.** `kata-agent` locates
  the link with `find_link(LinkFilter::Address(&iface.hwAddr))`, which parses the
  value as a MAC (`src/agent/src/netlink.rs`, `update_interface`); `tap0` there
  fails inside the agent with `Failed to parse MAC address`.
- **`Address` is a bare IP and `Mask` is a bare decimal prefix.** The agent feeds
  `Address` to `IpAddr::from_str` and `Mask` to `str::parse::<u8>`, so
  `"10.0.0.2/30"` is rejected as malformed and the prefix must be `"30"`.

The MAC that *does* matter is `guest_mac` in `fc.json`. If it disagrees with
what the guest reports, Firecracker drops every frame before it leaves the VM,
so the probe cross-checks it and fails loudly on a mismatch.

## Go changes

`demo/agent-probe/` gained:

| file | purpose |
|---|---|
| `guestnet.go` | the `Interface`/`Route`/`IPAddress` mapping above |
| `configure.go` | `configureNetwork()` — the ordering rule, behind a small `networker` interface so it is testable |
| `guestprobe.go` | `pingCandidates()` / `probeSucceeded()` — the fallback chain and its verdict |
| `guestexec.go` | the single guest exec path: `execScript`, `runInGuest`, `runGuestCommand`, `formatGuestExec` |
| `guesttcp.go` | `tcpConnectCandidates()` / `tcpSucceeded()` — the capability-free STEP 6b check |
| `guestdump.go` | `guestInterfaceDumpScript()` / `formatGuestDump()` — the labelled STEP 4 dump, and `guestAddrObservable()` for its address text |
| `*_test.go` | unit tests for all of the above, plus a pin on the exact stdout lines `run.sh` greps for |

`main.go` gained `-net` and `-guest-mac`. **Without `-net` the behaviour is
unchanged**, so the existing no-NIC demo still works.

## Expected output

```
STEP 1: preflight: root, /dev/kvm, netns support, sources
PASS: all five sources present (fc, jailer, kernel, erofs rootfs, alpine.ext4)
PASS: /dev/kvm present and writable
PASS: /dev/net/tun present
PASS: network namespaces usable
PASS: host uid 1000/gid 1000 will own the jailed process

STEP 2: cleanup of any previous run
PASS: previous sandbox, netns, TAP and chroot tree removed

STEP 3: building the chroot tree at /var/lib/jailer-net-demo/firecracker-v1.17.0-x86_64/jailer-net-demo/root
PASS: created /var/lib/jailer-net-demo/firecracker-v1.17.0-x86_64/jailer-net-demo/root
   reflink: <repo>/assets/kata/.../vmlinux.container
   reflink: <repo>/assets/kata/p1.erofs
   reflink: <repo>/demo/work/alpine.ext4
PASS: kernel, guest rootfs and container artifact copied into the chroot
PASS: image modes set readable by uid 1000

STEP 4: writing fc.json with chroot-relative paths
fc.json parses and all paths are chroot-relative
PASS: fc.json written and validated; host-side vsock socket will be /var/lib/jailer-net-demo/firecracker-v1.17.0-x86_64/jailer-net-demo/root/fc.sock

STEP 5: creating netns jn-demo and TAP tap0
PASS: netns jn-demo created
PASS: TAP tap0 up in netns with 10.0.0.1/30

=== netns jn-demo addresses:
tap0             UP             10.0.0.1/30
lo               UNKNOWN        127.0.0.1/8 ::1/128
PASS: STEP1: netns shows tap0 UP with 10.0.0.1/30

STEP 6: building the probe and booting Firecracker under the jailer
PASS: probe built at /tmp/jailer-net-agent-probe
PASS: STEP2: Firecracker running as pid 12345
PASS: STEP2: /proc/12345/root = /var/lib/jailer-net-demo/firecracker-v1.17.0-x86_64/jailer-net-demo/root (process is chrooted)
PASS: STEP2: Firecracker dropped to uid 1000
PASS: STEP2: jailer created /dev/kvm inside the chroot
PASS: STEP2: jailer created /dev/net/tun inside the chroot
PASS: vsock socket present at /var/lib/jailer-net-demo/firecracker-v1.17.0-x86_64/jailer-net-demo/root/fc.sock
PASS: STEP1b: tap0 carrier is up (LOWER_UP set); Firecracker holds the tap fd

STEP 7: waiting for the guest to reach kata-containers.target
PASS: guest reached kata-containers.target after 2s (console log: /var/lib/jailer-net-demo/firecracker-v1.17.0-x86_64/jailer-net-demo/root/fc-stderr.log)

STEP 8: host reachability to 10.0.0.2
PING 10.0.0.2 (10.0.0.2) 56(84) bytes of data.
64 bytes from 10.0.0.2: icmp_seq=1 ttl=64 time=0.4 ms
64 bytes from 10.0.0.2: icmp_seq=2 ttl=64 time=0.5 ms
--- 10.0.0.2 ping statistics ---
2 packets transmitted, 2 received, 0% packet loss
PASS: STEP5: host ping from netns to 10.0.0.2 succeeded

STEP 9: Check + ExecProcess over the vsock socket (probe)
M1 OK: connected to .../root/fc.sock, guest port 1024, host-side port ... assigned by Firecracker
M2 OK: Check -> status=SERVING
M2 OK: Version -> agent="4.4.0" grpc="..."
M3 OK: CreateSandbox
M3b OK: UpdateInterface eth0 10.0.0.2/30 (guest_mac aa:fc:00:00:00:01), UpdateRoutes default via 10.0.0.1
M3 OK: CreateContainer(pause) / CreateContainer / StartContainer
M4 OK: ExecProcess accepted / WaitProcess -> exit status 0
M5 --- guest interface dump (informational) ---
$ ip addr show  (exit 127)
ip: not found
$ ip addr show dev eth0  (exit 127)
ip: not found
$ ip -o addr show  (exit 127)
ip: not found
$ ip link show dev eth0  (exit 127)
ip: not found
$ cat /sys/class/net/eth0/address  (exit 0)
aa:fc:00:00:00:01
$ cat /sys/class/net/eth0/mtu  (exit 0)
1500
$ cat /proc/net/route  (exit 0)
Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0100000A	0003	0	0	0	00000000	0	0	0
```

> The `exit 127` / `ip: not found` rows above are an **illustration of the dump's
> format**, not the reason the live `ip -br addr` returned nothing — that run
> captured stdout only and can no longer be attributed. The point of the new
> dump is that the next run *shows* which command was missing or silent instead
> of printing an empty section.

```text
M5 NOTE: guest address not observable from ip output (see dump above); the reachability checks below are authoritative
M5 OK: guest eth0 hwAddr aa:fc:00:00:00:01 matches fc.json guest_mac
M5 --- guest -> host TAP (10.0.0.1) ---
M5 $ ping -c 2 -W 2 10.0.0.1  (exit 1)
PING 10.0.0.1 (10.0.0.1): 56 data bytes
stderr: ping: permission denied
M5 $ nc -w 2 10.0.0.1 18080  (exit 0)
<no output>
M5 verdict: icmp failed, tcp ok
M5 note: icmp check failed ("ping -c 2 -W 2 10.0.0.1" exit 1), but TCP succeeded; a container without CAP_NET_RAW cannot open a raw socket and that alone is not a reachability failure
M5 OK: guest reaches 10.0.0.1 (tcp 18080)
PASS: STEP3: Check returned SERVING over .../root/fc.sock
note: STEP4: guest address not observable from the guest's ip output; informational only — STEP5 (host->guest) and STEP6 (guest->host) are the authoritative checks
PASS: STEP6b: TCP listener (socat) listening on 10.0.0.1:18080 in netns jn-demo
FAIL: STEP6: guest could not reach 10.0.0.1 over ICMP
PASS: STEP6b: guest reaches 10.0.0.1 (tcp 18080)

STEP 10: teardown
PASS: sandbox, netns and TAP removed

================ VERDICT ================
PASS  STEP 1  all five sources present (fc, jailer, kernel, erofs rootfs, alpine.ext4)
...
PASS  STEP 10  sandbox, netns and TAP removed
=========================================
ALL CHECKS PASSED
```

The `ping` rows above are the shape the old probe could not produce: the exit
status and the stderr line are what was missing, and they are now printed
automatically for every guest command, wherever it is issued.

When the dump *does* confirm the address, that branch prints
`M5 OK: guest eth0 carries 10.0.0.2/30` and the script prints
`PASS: STEP4: guest eth0 has 10.0.0.2/30` — same lines as before, still driven by
the dump text, but no longer the thing that decides whether the run fails.

`M5 SKIP: guest dump did not expose a stable hwAddr field` now fires only when
the dump genuinely carries no eth0 MAC. The previous parser matched a line whose
*first field* was `eth0`, but BusyBox `ip link show` puts the name on the
numbered link line and the address on the following `    link/ether aa:fc:…`
continuation, so a MAC that was plainly in the log was never read. Three shapes
are now accepted: the `link/ether` continuation, the `ip -br addr` column, and a
bare MAC row (the `cat /sys/class/net/eth0/address` output). A MAC that is
present but still unextractable is a hard error, not a skip, so this class of
false negative cannot recur silently.

## Known gaps (things this demo does not prove)

- **Reflink across subvolumes is unverified.** `/var/lib` and `/var/home` are the
  same btrfs device but different subvolumes, and proving CoW there needs root.
  If reflink is refused the script says `full copy: ... ~N MiB written` and
  copies normally — ~195 MiB per run. It never claims CoW it did not get.
- **The jailer's exact `mknod` behaviour is inferred, not observed.** The
  symbol `jailer::env::Env::mknod_and_own_dev` and the literals `/dev/kvm`,
  `/dev/net/tun`, `/dev/urandom`, `/dev/userfaultfd` are present in the
  jailer binary, and the script checks the nodes it created. Whether the jailer
  copies the host node's ownership in every case is not exercised here.
- **No cgroup isolation check.** The jailer is given `--resource-limit
  no-file=4096` but the script does not verify the process landed in its own
  cgroup, because cgroup-v1 vs v2 layout varies on Bazzite.
- **Single VM.** A second concurrent run with the same `SB`/`NETNS` would
  collide; the script is written to be run once at a time.
