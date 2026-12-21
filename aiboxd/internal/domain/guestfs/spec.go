package guestfs

// The value types this package hands back and takes in.
//
// They are LOCAL to the slice on purpose. The HTTP adapter decodes a request and
// the command slice executes a process, and a guestfs that spoke either one's
// types would have to import them — which is exactly the adapter-to-use-case
// dependency this extraction removes. The adapter converts at the boundary (one
// small loop for Command, one field-for-field copy for GuestFile), and the cost of
// that copy is the proof the slice is separable.

// Command is one process to run in the guest. It mirrors the fields every
// adapter needs and nothing else: no identity, because a filesystem command runs
// as the container's user and the adapter resolves it.
type Command struct {
	Path string
	Args []string
}

// GuestFile is one file or directory to CREATE in the guest.
//
// Path is the ABSOLUTE destination inside the guest, already resolved by
// ReadTarGz. The port does not join a base directory or sanitise anything —
// deciding what a relative name means is the caller's job, and doing it here as
// well would give two places an opinion about it.
//
// Dir distinguishes a directory from a file. A directory carries no Content; its
// Mode is applied to the directory itself, so `0755` is a directory that is
// traversable and not writable by others, not a file with mode 0755 minus the type
// bits.
type GuestFile struct {
	Path    string
	Mode    uint32
	Uid     int32
	Gid     int32
	Dir     bool
	Content []byte
}

// ExecResult is the outcome of one in-guest process, narrowed to what the fs
// routes read: the exit code, stderr (which is what a refusal is rendered from),
// and stdout (which is a file's bytes on the read route).
type ExecResult struct {
	ExitCode int
	Stderr   []byte
	Stdout   []byte
}

// ExecFunc runs one command in the session's guest. The adapter supplies it,
// because resolving a session to a machine and mapping a channel failure are the
// ADAPTER's jobs (it holds the session resolver and owns the codes). What guestfs
// decides is WHICH commands to run and what a non-zero exit MEANS for the file it
// was installing.
type ExecFunc func(cmd Command) (ExecResult, error)
