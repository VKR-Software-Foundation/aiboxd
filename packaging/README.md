# Packaging aiboxd

Packaging scaffolding for Wave 5B. These are **templates**, not a tested
package build: verify them against the target distribution's tooling before
shipping a package.

Both templates name `VKR Foundation LLC` as maintainer without contact
details; the distro maintainer must fill in the required contact fields (for
example an email address) before shipping a package. Both inject
`aiboxd/internal/adapters/inbound/cli.Version` through `-ldflags` with a
default of `0.1.0`, matching `cli.Version`'s fallback; bump the packaging
version and `cli.Version` together.

## Supported architecture

The pinned VM assets support **amd64 / x86_64 only**. The Firecracker release
ships x86_64 binaries and the Kata release archive is amd64. `aiboxd assets`
refuses any other host architecture with an error naming the observed and
supported architectures instead of planning paths for the wrong architecture.

The Debian template declares `Architecture: amd64`; the Arch template declares
`arch=('x86_64')`.

## Pinned assets

`packaging/assets.sha256` is the packaging-facing copy of the pins in
`aiboxd/internal/adapters/outbound/host/assets/fetch/model.go`. The Go test
`TestPackagingManifestMatchesFetchPins` fails on drift between the two.

- Firecracker `1.17.0` binary hashes are published in the release's
  `SHA256SUMS`.
- Kata `4.4.0` hashes (archive, kernel, `p1.erofs`) are **TOFU** (trust on
  first use): upstream publishes no checksum file. They detect corruption and
  silent re-releases, not a compromised upstream.

## Runtime dependencies

The daemon invokes these host tools at runtime:

| Tool / package | Why |
|---|---|
| `ip` — `iproute2` | netns, veth, TAP and default-route lookup |
| `iptables` and/or `nft` — `iptables`, `nftables` | egress NAT; the daemon prefers iptables and falls back to nft |
| `sysctl` — `procps` (Debian) / `procps-ng` (Arch) | forwarding and proxy-ARP host knobs |
| `cp --reflink=always` — `coreutils` | per-sandbox disk reflinks |
| `mkfs.ext4` — `e2fsprogs >= 1.43.3` | packing OCI layer trees into ext4 artifacts |
| `systemd` | `aiboxd.service` unit |

## Build-time asset staging (no post-install network)

Neither template downloads anything in a post-install hook. Each fetches the
pinned assets during the package build, then stages the install with the
built binary's own installer:

1. build `aiboxd`;
2. `aiboxd assets fetch -dir <staging-assets>` (needs network at build time,
   or pre-seed `<staging-assets>` from the pinned archives);
3. `aiboxd install -prefix /usr -destdir <pkgdir> -assets-dir <staging-assets> ...`.

`packaging/arch/PKGBUILD` is the Arch Linux template. `packaging/debian/`
holds the Debian `control` and `rules` template.
