package image

import (
	"errors"
	"fmt"
	"strings"

	"aiboxd/internal/shared/kernel"
)

// ImageConfig is the part of an OCI image's config blob that changes what runs
// inside the container. It is the host's input to the runtime spec: kata-agent
// applies a spec and never reads an image config (kata-containers 4.4.0,
// src/agent/src/rpc.rs do_create_container unmarshals req.OCI into
// oci_spec::runtime::Spec), so anything here that is not translated into the
// spec is silently lost.
//
// Field names are Config's from the OCI image spec:
// https://github.com/opencontainers/image-spec/blob/main/config.md
//   - Entrypoint and Cmd are both "string array"; the runtime runs
//     Entrypoint ++ Cmd.
//   - Env is "a list of environment variables to set for the process ... in
//     the form KEY=VALUE".
//   - User is "the username or UID which is a platform-specific structure that
//     allows to set the user ... e.g. 0:0".
//   - WorkingDir is "the working directory for the process ... default is /".
//   - StopSignal is "the signal ... used to stop the container".
//   - Labels is the config's label map, carried for the caller; labels never
//     reach the spec's process.
//
// The blob also carries capabilities in the sense of Linux file capabilities
// per file, but nothing process-wide: an image cannot ask for a capability set,
// which is why Capabilities is absent and stays ours (Moby's default set).
//
// The type is a plain value: no constructor, because a zero ImageConfig is a
// legal image config (an image with no config blob at all), and validate is
// what refuses one that cannot describe a process.
type ImageConfig struct {
	Entrypoint []string
	Cmd        []string
	Env        []string
	User       string
	WorkingDir string
	StopSignal string
	Labels     map[string]string
}

// Validate reports whether the config can describe a process. It is the
// exported face of validate so a builder outside this package can refuse a bad
// config before it constructs anything.
func (c ImageConfig) Validate() error { return c.validate() }

// validate enforces the only invariant the type has: every Env entry must be
// KEY=VALUE. A bare word is not a variable the guest environment can hold, and
// letting it through would put a string in Process.Env that sets nothing while
// hiding the caller's mistake. An empty value ("TERM=") is legal.
//
// It deliberately does not require a command: an ImageConfig with no
// Entrypoint and no Cmd is the normal state of an image with no config blob,
// and whether it is runnable depends on the caller's argv, which this type
// cannot see.
func (c ImageConfig) validate() error {
	for _, kv := range c.Env {
		if _, _, ok := strings.Cut(kv, "="); !ok {
			return fmt.Errorf("%w: environment entry %q is not KEY=VALUE, so the guest "+
				"process environment cannot represent it", ErrInvalidImageConfig, kv)
		}
	}
	return nil
}

// Command returns Entrypoint ++ Cmd, the argv an image with no caller override
// runs. An empty result means the image names no command.
func (c ImageConfig) Command() []string {
	out := make([]string, 0, len(c.Entrypoint)+len(c.Cmd))
	out = append(out, c.Entrypoint...)
	out = append(out, c.Cmd...)
	return out
}

// WorkDir returns the process working directory: WorkingDir, or "/" when the
// image did not set one (the OCI default).
func (c ImageConfig) WorkDir() string {
	if c.WorkingDir == "" {
		return "/"
	}
	return c.WorkingDir
}

// UserIDs parses User, which the OCI image spec allows in three forms:
//
//	"uid:gid"   both numeric
//	"uid"       numeric, no group
//	"name[:group]"  a name, which needs /etc/passwd and /etc/group
//
// The empty string is uid 0, gid 0: an image that sets no User runs as root,
// which is the image saying so, not a default invented here.
//
// The numeric forms are resolved here. A name is refused with
// ErrUserNameNeedsRootfsResolution: resolving it needs the applied rootfs's
// /etc/passwd, and guessing — in particular falling back to 0 — would run a
// container as root that asked to run as nobody.
//
// The uid-only form has no group in the image config, so the gid comes from
// policy. GIDRoot puts the process in the root group; GIDFromUID reuses the uid
// and grants nothing the image did not ask for. The choice is the operator's,
// selected by kernel.DefaultUserGroupPolicy, the -gid-policy flag or
// AIBOXD_GID_POLICY. A policy outside the two is an error rather than a
// fall-through. Neither policy reproduces the /etc/passwd-resolved case, which
// this implementation cannot read.
func (c ImageConfig) UserIDs(policy kernel.UserGroupPolicy) (uid, gid uint32, err error) {
	if c.User == "" {
		return 0, 0, nil
	}

	user, group, hasGroup := strings.Cut(c.User, ":")

	if looksNamed(user) {
		return 0, 0, fmt.Errorf("%w: user %q needs /etc/passwd from the applied rootfs to "+
			"become a numeric id; this implementation does not read the rootfs, and guessing (especially "+
			"uid 0) would run the container as root when the image asked for something else",
			ErrUserNameNeedsRootfsResolution, c.User)
	}
	uid, err = parseIDPart(user)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: user id %q in %q is not a uint32", ErrInvalidImageConfig, user, c.User)
	}

	if !hasGroup || group == "" {
		switch policy {
		case kernel.GIDRoot:
			return uid, 0, nil
		case kernel.GIDFromUID:
			return uid, uid, nil
		default:
			return 0, 0, fmt.Errorf("%w: %d does not name a policy (want %q or %q)",
				kernel.ErrUnknownUserGroupPolicy, policy, kernel.GIDRoot, kernel.GIDFromUID)
		}
	}
	if looksNamed(group) {
		return 0, 0, fmt.Errorf("%w: group %q needs /etc/group from the applied rootfs to "+
			"become a numeric id; this implementation does not read the rootfs, and guessing (especially "+
			"gid 0) would run the container with the root group",
			ErrUserNameNeedsRootfsResolution, c.User)
	}
	gid, err = parseIDPart(group)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: group id %q in %q is not a uint32", ErrInvalidImageConfig, group, c.User)
	}
	return uid, gid, nil
}

// looksNamed reports that the value is not a run of digits. An empty value
// counts as named, so "" reaches the refusal instead of parsing as 0.
func looksNamed(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return true
		}
	}
	return s == ""
}

// parseIDPart parses one numeric id. Anything over uint32 cannot be an id in
// this protocol (grpc.User.UID/GID are uint32), so it is an error rather than a
// truncated value.
func parseIDPart(s string) (uint32, error) {
	if s == "" {
		return 0, errors.New("empty id")
	}
	var n uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("%q is not numeric", s)
		}
		n = n*10 + uint64(c-'0')
		if n > 1<<32-1 {
			return 0, fmt.Errorf("%q does not fit in a uint32 uid/gid", s)
		}
	}
	return uint32(n), nil
}
