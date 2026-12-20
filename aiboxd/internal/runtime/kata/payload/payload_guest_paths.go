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
