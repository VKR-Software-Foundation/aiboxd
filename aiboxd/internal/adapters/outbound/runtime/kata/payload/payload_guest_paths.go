package payload

// kataSharedDir is kata-agent's KATA_GUEST_SHARE_DIR, verbatim from
// kata-containers 4.4.0 src/agent/src/rpc.rs:136:
//
//	const KATA_GUEST_SHARE_DIR: &str = "/run/kata-containers/shared/containers/";
//
// It is NOT a convenience prefix. It is the only writable root CopyFile has:
// do_copy_file is invoked with it as root_path (rpc.rs:1749-1750), strips it
// from the request path first (rpc.rs:2334-2345, "removing {:?} prefix from {}"
// — a path outside it is refused with "prefix not found"), and then performs
// mkdir_all, create_file and renameat relative to a pathrs root opened ON it.
//
// It is deliberately a sibling of containerRootfsMount rather than a
// replacement for it: the rootfs mount is still where the container's "/" lives
// and is still what the storage and the OCI spec name. Do NOT "correct" the file
// write path back to the rootfs — that is the defect that made every fs/write
// fail inside the agent.
const kataSharedDir = "/run/kata-containers/shared/containers/"

// CopyFile is kata-agent's only host-to-guest BYTE primitive, and NOTHING in this
// repository calls it any more. This comment is the constraint it leaves behind, so
// the next feature that reaches for it does not rediscover it by shipping a write
// nobody can see.
//
// # Why fs/write no longer uses it
//
// fs/write used to route through ports.FileWriter -> kata.Agent.WriteFiles ->
// CopyFile, and the resulting file was invisible at the requested path. CopyFile
// is rooted at the GUEST's shared directory, which no container's mount namespace
// contains; the copy succeeded, the route answered 200, and fs/read then 404'd for
// the same path. Both routes are now execs INSIDE the container
// (internal/adapters/inbound/daemon/handlers/fs.go, internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go), which is why they agree.
//
// The builder, the port and the adapter method are deleted rather than left
// unused: a builder that nothing calls is dead code that looks alive, and the
// whole defect being fixed here was a mechanism that looked wired and delivered
// nowhere.
//
// # Why a CopyFile path must be below the shared dir, not below the container rootfs
//
// CopyFileRequest.Path must be "absolute, canonical and below /run"
// (agent.pb.go:3698-3700) — but the binding constraint is narrower than that. The
// agent is not rooted at the container's filesystem: it strips
// KATA_GUEST_SHARE_DIR ("/run/kata-containers/shared/containers/", kata
// rpc.rs:136) off the path before any operation (rpc.rs:2334-2345) and runs every
// subsequent step — mkdir_all, create_file, renameat — relative to a pathrs root
// opened on that directory. A path below anything else, including below
// containerRootfsMount ("/run/kata-containers/rootfs", payload_container.go), is
// refused with "prefix not found" and the write never happens.
//
// So a file at guest path P is reached by CopyFile-ing to kataSharedDir + P — in
// the GUEST, which is exactly why it is not the container's P, and exactly why it
// cannot serve fs/write.
//
// # What CopyFile would do, if something ever needs it
//
// Verbatim from kata-containers src/agent/src/rpc.rs:2342-2493 (read, not
// inferred):
//
//   - The path is stripped of the shared-dir prefix (2344-2349), so a path
//     outside it is refused by the agent, not by us.
//   - Parent directories are created with dir_mode and chowned to uid:gid
//     (2356-2373).
//   - If file_mode carries S_IFDIR the target is created as a DIRECTORY with
//     file_mode and chowned (2377-2414).
//   - Otherwise the content is written to a "<name>.tmp" file and RENAMED onto
//     the target only once fstat says the size equals file_size (2451-2490).
//     file_size is therefore mandatory and load-bearing: a wrong value leaves
//     the .tmp file and no target.
//   - file_mode is masked with 0o7777 (FILE_PERMISSION_MASK, rpc.rs:157), so
//     the type bits (S_IFDIR) survive and the permission bits are applied.
//
// kataSharedDir itself stays defined here, because it is where the GUEST's path
// space begins and that is a fact about the agent, not about this route.
