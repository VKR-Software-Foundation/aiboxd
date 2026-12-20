package image

import "errors"

var (
	// ErrInvalidImageRef is a string that is not an OCI image reference: an
	// empty or padded value, a URL scheme, a tag or repository that breaks the
	// grammar, or a digest that is not sha256:<64 lowercase hex>.
	ErrInvalidImageRef = errors.New("invalid image reference")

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

	// ErrEmptyCommand is an image whose Entrypoint and Cmd are both empty and
	// whose caller supplied no argv. An empty argv is not runnable; refusing
	// here beats a guest-side exec failure that names nothing actionable.
	ErrEmptyCommand = errors.New("image has no command")
)
