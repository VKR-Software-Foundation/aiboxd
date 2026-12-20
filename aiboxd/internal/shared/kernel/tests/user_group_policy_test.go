package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// TestUserGroupPolicyStringAndParseRoundTrip pins the wire spellings: whatever
// String emits, Parse accepts and returns the same value. Those strings are
// what a flag value and an environment variable carry, so a value that cannot
// round-trip can never be set from outside the binary.
func TestUserGroupPolicyStringAndParseRoundTrip(t *testing.T) {
	for _, p := range []kernel.UserGroupPolicy{kernel.GIDFromUID, kernel.GIDRoot} {
		t.Run(p.String(), func(t *testing.T) {
			got, err := kernel.ParseUserGroupPolicy(p.String())
			if err != nil {
				t.Fatalf("ParseUserGroupPolicy(%q) = %v, want nil", p.String(), err)
			}
			if got != p {
				t.Fatalf("round trip of %v (%q) = %v, want %v", p, p.String(), got, p)
			}
		})
	}

	got, err := kernel.ParseUserGroupPolicy("")
	if err != nil {
		t.Fatalf("ParseUserGroupPolicy(\"\") = %v, want the default, nil", err)
	}
	if got != kernel.DefaultUserGroupPolicy {
		t.Fatalf("ParseUserGroupPolicy(\"\") = %v, want DefaultUserGroupPolicy %v", got, kernel.DefaultUserGroupPolicy)
	}
}

// TestParseUserGroupPolicyRejectsUnknown is the typo guard. A value that names
// no policy is refused at parse time rather than defaulted, so a misspelled
// flag cannot silently select a policy the operator did not ask for. Case,
// separators, bare numbers and stray whitespace are all unknown values: none is
// a spelling this type emits, so none is a spelling it accepts.
func TestParseUserGroupPolicyRejectsUnknown(t *testing.T) {
	for _, bad := range []string{"FROM-UID", "from_uid", "1000", "0", "uid", " root"} {
		t.Run(bad, func(t *testing.T) {
			got, err := kernel.ParseUserGroupPolicy(bad)
			if err == nil {
				t.Fatalf("ParseUserGroupPolicy(%q) = %v, nil; an unknown value must be refused, not mapped", bad, got)
			}
			if !errIs(err, ErrUnknownUserGroupPolicy) {
				t.Fatalf("error %v is not errors.Is(err, ErrUnknownUserGroupPolicy)", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, bad) {
				t.Errorf("error %q does not name the offending value %q", msg, bad)
			}
			for _, accepted := range []string{kernel.GIDFromUID.String(), kernel.GIDRoot.String()} {
				if !strings.Contains(msg, accepted) {
					t.Errorf("error %q does not list the accepted spelling %q", msg, accepted)
				}
			}
		})
	}
}

// TestZeroValuePolicyIsGIDRoot pins that the zero value is the default policy.
//
// This is the one assertion on the const block that is not decorative: a
// caller that never sets a policy gets UserGroupPolicy(0), and reordering the
// const block would change that silently for every such caller — including
// PauseContainer and CreateContainer, whose specRequest has no policy field.
// If someone swaps GIDRoot and GIDFromUID, this fails instead of the default
// changing quietly.
func TestZeroValuePolicyIsGIDRoot(t *testing.T) {
	var unset kernel.UserGroupPolicy
	if unset != kernel.GIDRoot {
		t.Fatalf("UserGroupPolicy(0) = %v, want GIDRoot; the zero value is what every caller that sets no policy gets", unset)
	}
}
