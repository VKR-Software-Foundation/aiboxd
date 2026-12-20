package kernel

import (
	"errors"
	"fmt"
	"strconv"
)

// UserGroupPolicy decides the gid for an image whose User names only a uid
// ("USER 1000"), where the image config carries no group at all. The uid-only
// form is the one case a policy can affect: an explicit "uid:gid" and an empty
// User are answered by the image, not by this type.
//
// The values are comparable, so a policy can be a struct field and a zero
// value is meaningful.
type UserGroupPolicy uint8

// The ordering here is load-bearing: the zero value is the policy every caller
// that does not set one gets (specRequest.GIDPolicy defaults to it, and so do
// the pause and no-image containers). Reordering these constants silently
// changes the default for all of them, which is what
// TestZeroValuePolicyIsGIDRoot exists to catch.
const (
	GIDRoot    UserGroupPolicy = iota // USER 1000 => uid 1000, gid 0
	GIDFromUID                        // USER 1000 => uid 1000, gid 1000
)

// DefaultUserGroupPolicy is the policy used when neither the -gid-policy flag
// nor AIBOXD_GID_POLICY selects one. Changing it is a one-line edit here.
//
// The verified ecosystem position for a uid-only User whose uid has no entry in
// the image's /etc/passwd: moby/sys/user GetExecUser returns gid 0 (it starts
// from ExecUser{Gid: 0} and the numeric-uid branch sets only Uid), containerd's
// WithUserID says it sets the gid to 0 when the uid is not in /etc/passwd, runc
// does no defaulting (CreateLibcontainerConfig copies Process.User verbatim),
// and the OCI image spec is silent for that case — it describes the intended
// path as a /etc/passwd and /etc/group lookup. This default is chosen to match
// that fallback, so an unconfigured backend behaves like Docker. GIDFromUID is
// available as a hardening option and deliberately deviates from it.
//
// Limitation, stated rather than hidden: this implementation cannot read the
// image's /etc/passwd, so an image whose uid IS listed there gets the policy's gid
// rather than the gid from that entry. Neither policy reproduces the
// passwd-resolved case; this is a known limitation, not a translation.
const DefaultUserGroupPolicy = GIDRoot

// ErrUnknownUserGroupPolicy is a configuration value that does not name a
// UserGroupPolicy. It is refused at parse time rather than defaulted, so a
// typo in a flag or an environment variable cannot silently pick a policy
// the operator did not ask for.
var ErrUnknownUserGroupPolicy = errors.New("unknown user group policy")

// String returns the flag and wire spelling of the policy. These two strings
// are the only accepted inputs to ParseUserGroupPolicy.
func (p UserGroupPolicy) String() string {
	switch p {
	case GIDRoot:
		return "root"
	case GIDFromUID:
		return "from-uid"
	default:
		return "UserGroupPolicy(" + strconv.FormatUint(uint64(p), 10) + ")"
	}
}

// ParseUserGroupPolicy turns a flag or environment value into a policy. The
// empty string selects DefaultUserGroupPolicy, so an unset variable is not an
// error. Every other value must be exactly a String spelling: an unknown one is
// refused with ErrUnknownUserGroupPolicy instead of being defaulted, because a
// typo in a flag must not silently pick a policy the operator did not ask for.
func ParseUserGroupPolicy(s string) (UserGroupPolicy, error) {
	switch s {
	case "":
		return DefaultUserGroupPolicy, nil
	case "root":
		return GIDRoot, nil
	case "from-uid":
		return GIDFromUID, nil
	default:
		return 0, fmt.Errorf("%w: %q is not one of %q, %q",
			ErrUnknownUserGroupPolicy, s, GIDRoot.String(), GIDFromUID.String())
	}
}
