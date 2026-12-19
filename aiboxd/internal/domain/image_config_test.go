package domain

import (
	"errors"
	"strings"
	"testing"
)

// TestImageConfigValidate covers the only invariant ImageConfig enforces.
//
// An Env entry without "=" is not "a weird variable": it is a string the guest
// process environment cannot represent, and runc/O CI treat every element as
// "KEY=VALUE". Accepting it would put a bare word into Process.Env, where it
// changes nothing and hides the caller's mistake.
//
// OCI image spec field names (Entrypoint, Cmd, Env, User, WorkingDir,
// StopSignal) are Config's, from
// https://github.com/opencontainers/image-spec/blob/main/config.md, where Env
// is "a list of environment variables to set for the process ... Entries are
// in the form KEY=VALUE".
func TestImageConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     ImageConfig
		wantErr bool
	}{
		{name: "empty is valid", cfg: ImageConfig{}},
		{
			name: "fully populated",
			cfg: ImageConfig{
				Entrypoint: []string{"/bin/server"},
				Cmd:        []string{"--port", "8080"},
				Env:        []string{"PATH=/usr/bin", "HOME=/root"},
				User:       "1000:1000",
				WorkingDir: "/app",
				StopSignal: "SIGTERM",
				Labels:     map[string]string{"org.example": "1"},
			},
		},
		{name: "empty value is a legal KEY=VALUE", cfg: ImageConfig{Env: []string{"TERM="}}},
		{name: "key with no value rejected", cfg: ImageConfig{Env: []string{"PATH"}}, wantErr: true},
		{name: "empty env entry rejected", cfg: ImageConfig{Env: []string{""}}, wantErr: true},
		{name: "second bad entry is found too", cfg: ImageConfig{Env: []string{"A=1", "B"}}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.validate()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("validate() = nil, want an error for %+v", tt.cfg.Env)
				}
				return
			}
			if err != nil {
				t.Fatalf("validate() = %v, want nil", err)
			}
		})
	}
}

// TestImageConfigValidateNamesTheOffendingEntry pins that the error says which
// entry it rejected: an env validation error that only says "invalid env" is
// useless when an image carries forty variables.
func TestImageConfigValidateNamesTheOffendingEntry(t *testing.T) {
	cfg := ImageConfig{Env: []string{"A=1", "NO_SEPARATOR"}}

	err := cfg.validate()
	if err == nil {
		t.Fatal("validate() = nil, want an error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "NO_SEPARATOR") {
		t.Errorf("error %q does not name the offending entry NO_SEPARATOR", msg)
	}
	if !strings.Contains(msg, "KEY=VALUE") {
		t.Errorf("error %q does not say the required form KEY=VALUE", msg)
	}
}

// TestUserGroupPolicyStringAndParseRoundTrip pins the wire spellings: whatever
// String emits, Parse accepts and returns the same value. Those strings are
// what a flag value and an environment variable carry, so a value that cannot
// round-trip can never be set from outside the binary.
func TestUserGroupPolicyStringAndParseRoundTrip(t *testing.T) {
	for _, p := range []UserGroupPolicy{GIDFromUID, GIDRoot} {
		t.Run(p.String(), func(t *testing.T) {
			got, err := ParseUserGroupPolicy(p.String())
			if err != nil {
				t.Fatalf("ParseUserGroupPolicy(%q) = %v, want nil", p.String(), err)
			}
			if got != p {
				t.Fatalf("round trip of %v (%q) = %v, want %v", p, p.String(), got, p)
			}
		})
	}

	got, err := ParseUserGroupPolicy("")
	if err != nil {
		t.Fatalf("ParseUserGroupPolicy(\"\") = %v, want the default, nil", err)
	}
	if got != DefaultUserGroupPolicy {
		t.Fatalf("ParseUserGroupPolicy(\"\") = %v, want DefaultUserGroupPolicy %v", got, DefaultUserGroupPolicy)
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
			got, err := ParseUserGroupPolicy(bad)
			if err == nil {
				t.Fatalf("ParseUserGroupPolicy(%q) = %v, nil; an unknown value must be refused, not mapped", bad, got)
			}
			if !errors.Is(err, ErrUnknownUserGroupPolicy) {
				t.Fatalf("error %v is not errors.Is(err, ErrUnknownUserGroupPolicy)", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, bad) {
				t.Errorf("error %q does not name the offending value %q", msg, bad)
			}
			for _, accepted := range []string{GIDFromUID.String(), GIDRoot.String()} {
				if !strings.Contains(msg, accepted) {
					t.Errorf("error %q does not list the accepted spelling %q", msg, accepted)
				}
			}
		})
	}
}

// TestUserIDsUIDOnlyFollowsPolicy pins that the uid-only form is a policy, not
// a hardcoded answer. The same image config must produce the gid each policy
// names, so neither reading is baked in.
func TestUserIDsUIDOnlyFollowsPolicy(t *testing.T) {
	tests := []struct {
		policy  UserGroupPolicy
		wantGID uint32
	}{
		{policy: GIDFromUID, wantGID: 1000},
		{policy: GIDRoot, wantGID: 0},
	}

	for _, tt := range tests {
		t.Run(tt.policy.String(), func(t *testing.T) {
			uid, gid, err := ImageConfig{User: "1000"}.UserIDs(tt.policy)
			if err != nil {
				t.Fatalf("UserIDs(%v) = %v, want nil", tt.policy, err)
			}
			if uid != 1000 {
				t.Errorf("uid = %d, want 1000; the policy only decides the gid", uid)
			}
			if gid != tt.wantGID {
				t.Errorf("gid = %d, want %d under policy %v", gid, tt.wantGID, tt.policy)
			}
		})
	}
}

// TestUserIDsExplicitGroupIgnoresPolicy pins that a group the image named is
// never overridden: the policy only fills in what the image left out.
func TestUserIDsExplicitGroupIgnoresPolicy(t *testing.T) {
	for _, p := range []UserGroupPolicy{GIDFromUID, GIDRoot} {
		t.Run(p.String(), func(t *testing.T) {
			uid, gid, err := ImageConfig{User: "1000:42"}.UserIDs(p)
			if err != nil {
				t.Fatalf("UserIDs(%v) = %v, want nil", p, err)
			}
			if uid != 1000 || gid != 42 {
				t.Fatalf("UserIDs(%v) = %d:%d, want 1000:42; the policy must not override a group the image named", p, uid, gid)
			}
		})
	}
}

// TestUserIDsEmptyUserIsRootUnderBothPolicies pins that no policy reaches the
// empty User: an image with no USER says root, and the uid-only branch is not
// consulted for it.
func TestUserIDsEmptyUserIsRootUnderBothPolicies(t *testing.T) {
	for _, p := range []UserGroupPolicy{GIDFromUID, GIDRoot} {
		t.Run(p.String(), func(t *testing.T) {
			uid, gid, err := ImageConfig{User: ""}.UserIDs(p)
			if err != nil {
				t.Fatalf("UserIDs(%v) = %v, want nil", p, err)
			}
			if uid != 0 || gid != 0 {
				t.Fatalf("UserIDs(%v) = %d:%d, want 0:0", p, uid, gid)
			}
		})
	}
}

// TestUserIDsUnknownPolicyIsAnError pins that a policy value outside the two
// known ones is a named error, not a fall-through to whichever branch happens
// to be last. A silent fall-through would apply one policy under the other's
// name, which is exactly the failure a configuration value must not have.
func TestUserIDsUnknownPolicyIsAnError(t *testing.T) {
	const unknown = UserGroupPolicy(99)

	uid, gid, err := ImageConfig{User: "1000"}.UserIDs(unknown)
	if err == nil {
		t.Fatalf("UserIDs(%d) = %d:%d, nil; an unknown policy must be an error, not a fall-through", unknown, uid, gid)
	}
	if !errors.Is(err, ErrUnknownUserGroupPolicy) {
		t.Fatalf("error %v is not errors.Is(err, ErrUnknownUserGroupPolicy)", err)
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
	var unset UserGroupPolicy
	if unset != GIDRoot {
		t.Fatalf("UserGroupPolicy(0) = %v, want GIDRoot; the zero value is what every caller that sets no policy gets", unset)
	}
}
