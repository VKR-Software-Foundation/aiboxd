// Package artifacts is an outbound adapter slice:
// it implements the ArtifactStore port: image pull, layer ingest, cache and reflink clones.
// It may depend on shared values, domain ports and its own subpackages; the rule is enforced by internal/adapters/outbound/artifacts/tests/imports_test.go.
//
// It is the production ArtifactStore: it turns an image.ImageRef into bootable
// host paths by pulling an OCI image, applying its layers into a directory
// rootfs, packing that tree into a raw ext4 artifact, caching the artifact by
// image ref, and cloning it per sandbox with a reflink.
//
// It is a port of the pipeline the project measured end to end in demo/:
// alpine:3.20 flattened in 1,431 ms (pull 1,320 / apply 28 / mkfs.ext4 -d 83)
// and 50 reflink clones of a 64 MiB artifact in 68 ms. The stage order is that
// pipeline's order and the external commands are the same ones:
//
//  1. pull   demo/cmd/ingest/main.go:243-257
//  2. apply  demo/cmd/ingest/main.go:284-302 (containerd archive.Apply, in order)
//  3. mkfs   demo/cmd/ingest/main.go:318-345 (mkfs.ext4 -d, raw, retry on ENOSPC)
//  4. cache  the demo caches nothing; the artifact is cached here by image ref
//  5. clone  demo/cmd/reflink/main.go:62 (cp --reflink=always)
//
// containerd appears here for pkg/archive only — a library that extracts a
// diff tar correctly (whiteouts, hardlinks, device nodes, xattrs, ownership).
// This package never imports containerd/v2/client, never starts a daemon and
// never touches the CRI or a containerd socket.
package artifacts
