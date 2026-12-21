package ingest

import "aiboxd/internal/shared/kernel"

// InGuestWorkingDir is the directory this backend advertises as a session's
// default cwd, and therefore the directory every artifact must contain.
//
// It is an ALIAS of kernel.DefaultWorkingDir, not a second constant. The value
// has to be the same one internal/adapters/inbound/daemon serves as the session default
// (handlers/sandbox.go's DefaultCwd), and the two adapters must not reference
// each other, so the value lives in kernel and both name it. It used to be a
// literal here, which made two sources of truth: an edit to one would leave the
// served cwd naming a directory the image does not contain, and the SDK's
// default exec would then fail with ENOENT in the guest.
//
// The SDK sends this path for a command that names no cwd, and no OCI image
// contains it by convention, so EnsureWorkingDir creates it in every artifact.
const InGuestWorkingDir = kernel.DefaultWorkingDir

// artifactFileName is the packed ext4 inside a cache directory. It is exported
// so the store can join it without a second spelling of the name.
const artifactFileName = "rootfs.ext4"

// ArtifactFileName is artifactFileName, exported for the store's cache layout.
const ArtifactFileName = artifactFileName
