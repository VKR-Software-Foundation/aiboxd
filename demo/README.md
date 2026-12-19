# aiboxd demo — OCI → ext4 ingestion

Runnable proof that the OCI→ext4 ingestion path works without a daemon:
pull a real image with `go-containerregistry`, apply layers with
`containerd/pkg/archive.Apply`, pack the resulting tree into a real ext4
image via `mkfs.ext4 -d`, then verify fidelity by diffing manifests built
from the live tree against manifests read out of the image with `debugfs`.

Nothing here needs `dockerd`, `containerd` (the daemon), a snapshotter, a
content store, or a mount.

## Layout

```
cmd/synth     write deterministic synthetic OCI layer tars
cmd/ingest    pull/apply layers, then mkfs.ext4 -d into one artifact
cmd/manifest  manifest a tree (-dir) or an image (-ext4); diff two manifests
cmd/reflink   clone an artifact N times with cp --reflink=always and verify isolation
internal/layers    synthetic layer definitions
internal/manifest  manifest model, tree walker, comparison
internal/ext4      debugfs-based ext4 reader
```

## Why these components

- **Pull:** `github.com/google/go-containerregistry` `remote.Image` +
  `Layer.Uncompressed()`. It yields a decompressed tar stream, so the caller
  owns the on-disk write.
- **Apply:** `github.com/containerd/containerd/v2/pkg/archive.Apply`. It resolves
  both whiteout forms (`.wh.<name>` and `.wh..wh..opq`), and writes modes,
  uid/gid, xattrs, hardlinks, symlinks and device nodes. Used as a library.
- **Pack:** `mkfs.ext4 -d <dir>`. No loop device, no mount, no root needed for
  the image build itself.

## Running

Tests that call `Apply` need the ability to `chown` to the layer's uids/gids.
Run them inside a user namespace:

```sh
unshare -r go test ./...
```

Without a userns those tests `t.Skip` with an explicit message.

End-to-end on synthetic layers (no network):

```sh
unshare -r go run ./cmd/synth    -out ./work/layers
unshare -r go run ./cmd/ingest   -from-tar ./work/layers -dir ./work/rootfs -out ./work/artifact.ext4
unshare -r go run ./cmd/manifest -dir ./work/rootfs > ./work/dir.json
go run ./cmd/manifest -ext4 ./work/artifact.ext4      > ./work/ext4.json
go run ./cmd/manifest -diff ./work/dir.json -diff ./work/ext4.json
```

Real image:

```sh
unshare -r go run ./cmd/ingest -image alpine:3.20 -dir ./work/alpine -out ./work/alpine.ext4
```

If layer ownership cannot be applied (see "Ownership" below), add
`-no-same-owner`, which passes `archive.WithNoSameOwner()`.

## Synthetic layers

`cmd/synth` writes four plain (uncompressed) tars:

| layer | contents | what it proves |
|---|---|---|
| `01-base.tar` | `/a/gone`, `/a/stays`, `/b/stays`, `/etc/hostname` | baseline tree, uid 0 gid 0 |
| `02-whiteout.tar` | `/a/.wh.gone` | explicit whiteout deletes `/a/gone` only |
| `03-opaque.tar` | `/b/.wh..wh..opq`, `/b/new` | opaque whiteout hides *all* of `/b` from lower layers, while `/b/new` survives |
| `04-meta.tar` | setuid, sticky, symlinks, hardlink, FIFO, `user.test` and `security.capability` xattrs | attribute fidelity through mkfs |

Layers are byte-identical across runs (fixed mtime, PAX format), so the tars
can be hashed and compared.

The capability blob is a valid `VFS_CAP_REVISION_2` record for `cap_net_raw+ep`:
`magic_etc=0x02000001` (revision 2, effective flag), `permitted=0x00002000`,
`inheritable=0`, then `permitted_hi=inheritable_hi=0`. It round-trips
byte-identically through `apply` and `mkfs.ext4 -d`.

## Manifest fidelity check

`cmd/manifest` emits JSON so two runs can be compared mechanically.
Per entry: `path`, `mode` (octal incl. type bits), `uid`, `gid`, `nlink`,
`size`, `type`, `link_target`, `xattrs`, `allocated_blocks`.

- `-dir` walks with `lstat` and reads xattrs via `llistxattr`/`lgetxattr`, so
  symlinks are never followed and dangling links remain representable.
- `-ext4` shells out to `debugfs`.
- `-diff a -diff b` prints only differences and exits non-zero if there are any.
  Directory `size` is ignored (it is an allocator detail); a file's `nlink` is
  compared, a directory's is not.
- `-ignore <path>` excludes a path prefix from the diff. Used for `/lost+found`,
  which `mkfs.ext4` always creates and the source tree never has.

### What debugfs loses, and which subcommand to use

`debugfs` is a text interface, so the `-ext4` manifest is lossy compared with
`-dir`. Some fields need a specific subcommand rather than the obvious one;
others are not exposed at all:

- **No sparse-allocation distinction.** `Blockcount` is the inode's allocated
  blocks; `allocated_blocks` comes from it, but hole layout and extent count
  are not exposed in the form `-dir` sees.
- **Device numbers `block`/`char` nodes: use `stat`, not `ls`.** `debugfs -R
  "stat <path>" <img>` does report them, as
  `Device major/minor number: M:m (hex hh:hh)`:

  ```
  Type: character special    Mode:  0644
  Device major/minor number: 01:03 (hex 01:03)
  ```

  The `hex` form is byte-ordered, so `/dev/ttyS0` prints `04:64 (hex 04:40)`.
  `debugfs -R "ls -l <dir>"` does **not** — it shows only the mode, e.g.
  `20644 (3)` for a char 0644 node or `60660 (4)` for a block 0660 node, where
  the parenthesised digit is `1`=regular, `2`=dir, `3`=char, `4`=block,
  `5`=fifo, `6`=socket, `7`=symlink. So the `-ext4` manifest must read nodes
  with `stat`.

  Two more `debugfs` traps worth knowing if you recreate these nodes by hand:
  `debugfs mknod` cannot take a path containing `/` (cd into the directory
  first with `-R "cd <dir>"`), and `sif` needs the type bits in the mode
  (`020666` for char, `060600` for block) or it silently converts the node to
  a regular file. `debugfs` also exits 0 on `File not found`; the output is
  the evidence, not `$?`.
- **Timestamps** are printed, but are not part of the comparison.
- **`lost+found`** appears in the image with no counterpart in the tree.
- **`security.selinux`** is added by the host when files are written; it is
  compared, and it matches only because both sides see the same host policy.
- Symlink targets that fit the inode fast-link area come from
  `Fast link dest:`; longer targets are read with `debugfs cat <path>`.

## Reflink

`cmd/reflink -src <artifact> -n <count>` clones with
`cp --reflink=always`, writes a distinct 1 MiB random marker into each clone at
a per-clone offset, then re-reads each marker and compares. Any sharing bug
would show up as two clones reading the same bytes.

`st_blocks` and `statfs` are printed for information only. On btrfs both
under-report here: `st_blocks` reflects compressed/shared allocation, and
`f_bavail` did not move even for a plain 64 MiB write, so free-space delta is
not a reliable measure of the markers' cost on this filesystem. The
authoritative claim is the marker-content check, not the size figure.

## Known gaps

- **Device nodes are verified (previously listed here as untested).** Direct
  `mknod` returns `EPERM` in a user namespace on this host, but that is no
  longer the only route: `mkfs.ext4 -d` from a plain directory preserves
  device type, major, minor, mode, uid and gid, confirmed by `debugfs -R
  "stat"` as `/dev/null 01:03` 0644, `/dev/ttyS0 04:64` 0644, `/dev/vdb
  254:16` 0600, `/dev/loop0 07:00` 0660, uid/gid 0/0, inodes 14–17. The same
  holds for `archive.Apply` (containerd) feeding `mkfs.ext4 -d`: both images
  came out identical, same values and same inode numbers.
  One caveat keeps this root-only: containerd's `pkg/archive` **silently
  skips** block/char entries when `RunningInUserNS()`
  (`tar_unix.go:99-107`), so a user-namespace ingestion loses device nodes
  with no error — only real root exercises the mknod path. Also,
  `mkfs.ext4 -d <tarball>` is unavailable on this host (e2fsprogs is built
  `--without-libarchive`), so a source directory is required.
- **Layer uid/gid cannot be carried on the real image here.** See below.
- **Sparse files** are not synthesised, so `allocated_blocks` is compared but
  never exercised on a genuinely sparse file.

## Ownership

`archive.Apply` chowns each entry to the uid/gid recorded in the layer.
Inside `unshare -r` only uid 0 is mapped (to the invoking user), so any layer
entry with a non-zero gid fails:

```
failed to Lchown "work/alpine/etc/shadow" for UID 0, GID 42: ...
invalid argument (Hint: try increasing the number of subordinate IDs ...)
```

This affects real images (`alpine` uses gid 42 for `shadow`), not the synthetic
layers, which are all uid 0 gid 0. Available mappings on this host:

| mapping | covers gid 42 | has CAP_CHOWN |
|---|---|---|
| `unshare -r` | no | yes |
| `--map-auto` | yes | no |
| `--map-users=0:524288:65536 --setuid 0` | yes | no (not host-owner) |

No single mapping provides both, so `-no-same-owner` exists to make the
trade-off explicit and visible in the output (`ownership: SKIPPED`). With real
subordinate-ID ranges (`newuidmap` with a multi-line `/etc/subuid`) this
restriction disappears; it is an environment limit, not an `Apply` limit.
