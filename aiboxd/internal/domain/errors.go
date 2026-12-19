package domain

import "errors"

var (
	ErrInvalidID         = errors.New("invalid sandbox id")
	ErrInvalidTransition = errors.New("illegal state transition")
	ErrNotReady          = errors.New("sandbox is not ready")
	ErrInvalidMemory     = errors.New("invalid memory")
	ErrInvalidVCPUs      = errors.New("invalid vcpu count")
	ErrInvalidImageRef   = errors.New("invalid image reference")
	ErrInvalidAttachment = errors.New("invalid network attachment")
	ErrSandboxNotFound   = errors.New("sandbox not found")
	ErrMachineNotFound   = errors.New("machine not found")

	// ErrInvalidSnapshotID is a snapshot id that is not a safe path component.
	// It is separate from ErrInvalidID because a snapshot id is minted here,
	// not by a client, so a refusal is a bug in this process rather than a
	// 400 on a request.
	ErrInvalidSnapshotID = errors.New("invalid snapshot id")

	// ErrImageRefTagAndDigest is a reference carrying both a tag and a digest.
	// The two are mutually exclusive: a reference names one immutable thing.
	// It is separate from ErrInvalidImageRef because the string is well formed
	// and the caller can only drop one of the two, not re-read the grammar.
	ErrImageRefTagAndDigest = errors.New("image reference names both a tag and a digest")

	// ErrInvalidImageConfig is an image config blob that cannot describe a
	// process: an Env entry that is not KEY=VALUE.
	ErrInvalidImageConfig = errors.New("invalid image config")

	// ErrUserNameNeedsRootfsResolution is a named user ("nobody",
	// "app:staff"). Turning a name into a uid/gid requires the image's
	// /etc/passwd, which exists only inside the applied rootfs; until
	// something reads it there, a name is refused rather than guessed. It is
	// never resolved to uid 0: silently running as root when the image said
	// USER nobody is a privilege escalation that produces no error anywhere.
	ErrUserNameNeedsRootfsResolution = errors.New("user name requires /etc/passwd in the applied rootfs")

	// ErrUnknownUserGroupPolicy is a configuration value that does not name a
	// UserGroupPolicy. It is refused at parse time rather than defaulted, so a
	// typo in a flag or an environment variable cannot silently pick a policy
	// the operator did not ask for.
	ErrUnknownUserGroupPolicy = errors.New("unknown user group policy")

	// ErrEmptyCommand is an image whose Entrypoint and Cmd are both empty and
	// whose caller supplied no argv. An empty argv is not runnable; refusing
	// here beats a guest-side exec failure that names nothing actionable.
	ErrEmptyCommand = errors.New("image has no command")

	// ErrInvalidCapacity is a -max-sandboxes value that is not a limit: a
	// negative number. It is refused rather than clamped or read as
	// "unlimited", so the one plausible typo (-1) cannot silently remove the
	// limit it was meant to state.
	ErrInvalidCapacity = errors.New("invalid sandbox capacity")

	// ErrInvalidExpiration names a snapshot retention the backend cannot honour:
	// negative, or so large that converting it from milliseconds to a duration
	// overflows and would produce a deadline in the past.
	//
	// It lives here, next to the other request-value refusals, so the HTTP
	// adapter can map it without importing the use cases' package: the adapter's
	// imports are app, domain, ports and nothing else.
	ErrInvalidExpiration = errors.New("invalid snapshot expiration")
)
