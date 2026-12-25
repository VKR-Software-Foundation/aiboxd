# Packaging aiboxd

Packaging metadata for **amd64 / x86_64** hosts: a complete Debian source
package (`packaging/debian/`) and an Arch Linux `PKGBUILD`
(`packaging/arch/PKGBUILD`). They are **templates that have not been run
through `dpkg-buildpackage` / `makepkg` in this repository's environment** (the
tooling was absent where they were written). Verify them against the target
distribution's tooling before shipping a package.

Maintainer contact in every file is the reserved placeholder
`VKR Foundation LLC <package@example.invalid>`, standing in for the published
contact address; replace all of them together when publishing.
`packaging_test.go` fails if the four metadata files disagree about it.

## Files

| File | Purpose |
|---|---|
| `packaging/README.md` | this document |
| `packaging/assets.sha256` | packaging-facing manifest of the pinned VM assets |
| `packaging/arch/PKGBUILD` | Arch Linux package template |
| `packaging/debian/control` | Debian source and binary package control |
| `packaging/debian/rules` | debhelper 13 build/install rules (mode 755) |
| `packaging/debian/changelog` | `aiboxd (0.1.3-1) unstable; urgency=medium` |
| `packaging/debian/copyright` | DEP-5 copyright and license |
| `packaging/debian/source/format` | `3.0 (quilt)` |

There is deliberately **no `debian/install`**. `debian/rules`'s
`override_dh_auto_install` invokes `aiboxd install -destdir debian/aiboxd`,
which writes the binary, unit, config example, state directory and five assets
directly into the package staging directory. A `-destdir` install stages files
only: it makes no systemctl calls and skips the live `aiboxd` group and token
setup, so a package that wants group access must create the `aiboxd` group
itself as a follow-up and set the token `root:aiboxd` mode `0640` (and stage
the active config paths accordingly). `aiboxd` group membership is privileged:
members can read `/var/lib/aiboxd/token` and so hold the daemon's full bearer
credential: root-equivalent API access, since the API creates and drives
root-privileged sandboxes; treat it like the `docker` group and add only
trusted users. No files
are left in `debian/tmp`, so `dh_install` has nothing to copy and `dh_missing`
has nothing to report.

## Supported architecture

The fetch planner handles **amd64 / x86_64 and arm64 / aarch64**: `aiboxd assets`
selects the Firecracker release spelling (`x86_64` or `aarch64`) and the Kata
archive (`amd64` or `arm64`) for the host, each with its own pinned hashes, and
refuses any other host architecture with an error naming the observed and
supported ones.

The **packaging templates here cover amd64 only**: the Debian package declares
`Architecture: amd64` and the Arch template declares `arch=('x86_64')`. arm64
packaging metadata is a separate follow-up; the assets it would need are already
fetchable.

## Pinned assets

`packaging/assets.sha256` is the packaging-facing copy of the pins in
`aiboxd/internal/adapters/outbound/host/assets/fetch/model.go`. The Go test
`TestPackagingManifestMatchesFetchPins` fails on drift between the two.

- Firecracker `1.17.0` binary hashes are published in the release's
  `SHA256SUMS`; the tarball hash is published in the release's
  `firecracker-v1.17.0-x86_64.tgz.sha256.txt` asset. Both are pinned as
  constants and verified at fetch time: the archive checksum before extraction,
  each binary after extraction.
- Kata `4.4.0` hashes (archive, kernel, `p1.erofs`) are **TOFU** (trust on
  first use): upstream publishes no checksum file. They detect corruption and
  silent re-releases, not a compromised upstream.

## Runtime dependencies

The daemon invokes these host tools at runtime:

| Tool / package | Why |
|---|---|
| `ip` (`iproute2`) | netns, veth, TAP and default-route lookup |
| `iptables` and/or `nft` (`iptables`, `nftables`) | egress NAT; iptables is used when installed, nft only when iptables is absent |
| `sysctl` (`procps` on Debian / `procps-ng` on Arch) | forwarding and proxy-ARP host knobs |
| `cp --reflink=always` (`coreutils`) | per-sandbox disk reflinks; falls back to `cp --reflink=never` full copies when reflink is unsupported |
| `mkfs.ext4` (`e2fsprogs >= 1.43.3`) | packing OCI layer trees into ext4 artifacts |
| `systemd` | `aiboxd.service` unit |

## Build-time asset staging (no post-install network)

Neither package downloads anything in a post-install hook; neither has a
`postinst` or a `post_install`/`post_upgrade` PKGBUILD function. Assets are
fetched/extracted during the package build, then installed with the built
binary's own installer:

1. build `aiboxd`;
2. `aiboxd assets fetch -dir <staging-assets>`: verifies the pinned archive
   checksums, extracts the five outputs and carves `p1.erofs`;
3. `aiboxd install -prefix /usr -destdir <pkgdir> -assets-dir <staging-assets> ...`.

`aiboxd assets fetch` needs network only when the two input archives are
absent. If the archives are pre-seeded at the layout fetch looks for
(`<staging-assets>/firecracker-1.17/firecracker-v1.17.0-x86_64.tgz` and
`<staging-assets>/kata/kata-static-4.4.0-amd64.tar.zst`), fetch verifies them
against its own pins and extracts offline.

## Debian source package

`debian/source/format` is `3.0 (quilt)` and the changelog's current entry is
`0.1.3-1` (upstream `0.1.3`, Debian revision `-1`): the project is an upstream
with its own release cadence, not a Debian-native package, so the conventional
quilt format with an orig tarball and an optional `debian/patches/` series is
the coherent choice. Build from a source tree or from an unpacked
`aiboxd_<version>.orig.tar.gz` plus this `debian/` directory:

```sh
dpkg-buildpackage -us -uc
```

`debian/rules` exports `GOTOOLCHAIN=local` and derives `VERSION` from the
release file with GNU make's `$(file <aiboxd/internal/adapters/inbound/cli/versioncmd/VERSION)`;
`override_dh_auto_build` runs a plain `go build -o aiboxd ./cmd/aiboxd` with no
`-ldflags` at all — no version is injected, because the binary embeds the
release version from its source file. `override_dh_auto_test`
intentionally skips the full Go test suite during a package build: that suite is
the CI gate and needs network and host privileges a Debian build must not
require. `override_dh_auto_clean` removes only the built `aiboxd/aiboxd` binary,
leaving any pre-seeded `assets/` tree intact.

`Build-Depends` lists `golang-go`, but `aiboxd/go.mod` declares `go 1.27.5`.
On a distribution whose `golang-go` is older, the build fails explicitly
(`GOTOOLCHAIN=local`) rather than downloading a newer toolchain; use a
backported/parallel Go 1.27.5+ toolchain for that target.

## Arch Linux package

```sh
makepkg -si
```

`source` contains the git tag `git+https://example.invalid/aiboxd.git#tag=v$pkgver`
and the two upstream VM asset archives. The host is the IANA-reserved
`example.invalid`: a placeholder standing in for the published repository, which
does not exist publicly yet; replace it when it does. The git entry uses
`sha256sums` `SKIP` (makepkg's rule for VCS sources); the Firecracker and Kata
archives carry the real hashes pinned in `fetch/model.go` and
`packaging/assets.sha256`, so makepkg verifies them. To build an untagged tree,
replace the `#tag=` fragment with `#commit=<sha>`.

`build()` builds the binary (`go build -ldflags "-s -w"`: symbols are stripped,
and NO version is injected — the binary embeds the release version from its
source file, so there is nothing to stamp), symlinks
the two makepkg-verified archives into `$srcdir/assets/firecracker-1.17/` and
`$srcdir/assets/kata/`, and runs `aiboxd assets fetch -dir "$srcdir/assets"`,
which verifies the pins and extracts offline. `pkgver` is read from the release
file at parse time with the bash builtin `pkgver=$(<"${startdir}/../../aiboxd/internal/adapters/inbound/cli/versioncmd/VERSION")`,
where `startdir` is the directory `makepkg` was invoked from. Because the path
is written relative to this file's own directory, `makepkg` must be run from
`packaging/arch/` **inside the checkout**:

```sh
cd packaging/arch
makepkg -si
```

A copy of the `PKGBUILD` kept anywhere else resolves `../..` to the wrong tree
(or to nothing), so a relocated copy is not supported: the parse aborts naming
the version file it could not read rather than building a package with an empty
version. (For the same reason, a source tarball that ships the `PKGBUILD` must
keep this path valid for its own layout.) `package()` runs `aiboxd install` into
`$pkgdir`; it never fetches.

## Version sync

The release version has ONE home: `aiboxd/internal/adapters/inbound/cli/versioncmd/VERSION`.
The Go binary embeds that file (`//go:embed`), so a plain `go build` reports it;
`debian/rules` and `arch/PKGBUILD` read the same file; the root `Makefile` reads
it into `$(VERSION)`. Nothing else carries a copy. Move it in one step:

```sh
make bump VERSION=x.y.z
```

That target writes the file, then you add the matching `debian/changelog` entry
(the one hand-edited line — it is release history, not derived). The README
badge reports whatever tag GitHub publishes, so it needs no edit.
`TestPackagingVersionsStayInSync` fails if the changelog upstream version, the
Makefile, `debian/rules`, the `PKGBUILD` or `version.go` disagree about the
version, or if any of them writes one down instead of reading the file.
`TestPackagingDebianMetadataIsComplete`, `TestPackagingMaintainerContactIsConsistent`,
`TestPackagingPinsUpstreamAssetArchives` and
`TestPackagingRulesExecutableAndNoPostInstallHooks` pin the rest of the metadata.

## Release checklist

There is **no release automation** in this repository: no CI workflow and no
release script. Every step below is manual, and the packaging templates have
not yet been built through `dpkg-buildpackage` / `makepkg` here (see the next
section).

1. **Bump the version** with `make bump VERSION=x.y.z` (see
   [Version sync](#version-sync)); then add a `debian/changelog` entry for the
   new release. `TestPackagingVersionsStayInSync` fails on drift.
2. **Run the local gates**: `aiboxd dev check` (fmt, vet, test, test-demo,
   check-protos, layout-guard, cover) and, for the packaging metadata,
   `cd aiboxd && go test ./internal/adapters/outbound/host/assets/tests -run TestPackaging -count=1`.
   `TestPackagingManifestMatchesFetchPins` confirms `packaging/assets.sha256`
   still matches the pins in `fetch/model.go`. The other gates named in this
   file are still individual `make` targets.
3. **Build the packages on the target distributions**: on Debian, from a source
   tree with `debian/` (or an unpacked orig tarball), `dpkg-buildpackage -us -uc`;
   on Arch, `makepkg -si`. Neither build downloads VM assets in a post-install
   hook; assets are staged and verified at build time.
4. **Verify the outputs**: check the produced package files with `sha256sum`
   (and `debsums` / `pacman -Qk` on an installed package as applicable), and
   confirm the installed tree carries the binary, unit, config example and the
   five assets.
5. **Sign and tag**: sign the packages/source with the release key (`debsign`
   for Debian; a detached GPG signature for the Arch package and tarball), and
   create the git tag matching the version (`v<version>`); the Arch `PKGBUILD`'s
   `source` expects `#tag=v$pkgver`. The tag is what the README badge reports.
6. **Publish** the signed packages and tag together.

None of these steps is automated here, and steps 3 and 4 remain unverified until
run against the target distributions.

## What was verified in this environment

- `bash -n packaging/arch/PKGBUILD` (syntax only).
- `make -n -f packaging/debian/rules override_dh_auto_build override_dh_auto_install`
  (rule expansion only; `dh` itself is not installed).
- `go test ./internal/adapters/outbound/host/assets/tests -run TestPackaging -count=1`.
- `git ls-files -s packaging/debian/rules` shows mode `100755` and the working
  tree file is mode 755.

**Not executed:** `makepkg`, `dpkg-buildpackage`, `dpkg-source`, `debuild` and
`dh` are absent from this environment, so no real package was built. These
remain templates until built against the target distribution.
