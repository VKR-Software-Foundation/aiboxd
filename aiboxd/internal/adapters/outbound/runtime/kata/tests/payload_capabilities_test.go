package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/shared/image"
	"bytes"
	"google.golang.org/protobuf/proto"
	"reflect"
	"strings"
	"testing"
)

// The capability sets are exactly the Moby defaults, agree across all five containers, appear in the encoded bytes, and ignore the image.

// TestSpecCapabilitiesIgnoreTheImage pins that capabilities are ours, not the
// image's. An OCI image config carries no capability field, so a builder that
// read one — or that let a label opt in — would be honouring a field the spec
// does not define, and rustjail applies exactly what the spec names.
func TestSpecCapabilitiesIgnoreTheImage(t *testing.T) {
	// There is no Capabilities field on image.ImageConfig by design. A
	// label that asks for one must change nothing either.
	cfg := image.ImageConfig{
		Entrypoint: []string{"/bin/true"},
		Labels: map[string]string{
			"org.example.capabilities": "CAP_SYS_ADMIN,CAP_SYS_PTRACE",
			"caps":                     "all",
		},
		User: "0:0",
	}

	spec, err := buildSpec(t, cfg, payload.SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}

	caps := spec.Process.Capabilities
	if caps == nil {
		t.Fatal("Process.Capabilities is nil")
	}
	if !reflect.DeepEqual(sortedCopy(caps.Bounding), sortedCopy(wantCapabilities)) {
		t.Fatalf("Bounding = %v, want the Moby defaults %v; the image must not alter the capability set",
			caps.Bounding, wantCapabilities)
	}
	for _, banned := range []string{"CAP_SYS_ADMIN", "CAP_SYS_PTRACE"} {
		if contains(caps.Bounding, banned) {
			t.Errorf("capability %q came from the image; images do not carry capabilities", banned)
		}
	}

	// The domain type must not grow a capability field: this is the structural
	// half of the rule, and it fails on a rename too so the intent is revisited.
	typ := reflect.TypeOf(image.ImageConfig{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if strings.Contains(strings.ToLower(f.Name), "capab") {
			t.Errorf("image.ImageConfig grew field %q; an OCI image config has no capability field", f.Name)
		}
	}
}

// TestCapabilitySetIsExactlyMobyDefaults asserts set equality, not mere
// presence: removing CAP_NET_RAW must fail. That omission was the cause of the
// demo's silent ICMP failure, because rustjail's restrict_bounding_set drops
// every capability the spec does not name.
func TestCapabilitySetIsExactlyMobyDefaults(t *testing.T) {
	caps := mustSpec(t).Process.Capabilities
	if caps == nil {
		t.Fatal("Process.Capabilities is nil; the agent applies no sets and everything is dropped")
	}

	if got, want := sortedCopy(caps.Bounding), sortedCopy(wantCapabilities); !reflect.DeepEqual(got, want) {
		t.Fatalf("bounding set = %v, want exactly Moby defaults %v\nmissing: %v\nextra: %v",
			got, want, difference(want, got), difference(got, want))
	}

	// The exact defect: CAP_NET_RAW absent must fail even though the rest are
	// present. A set-equality test that only checked presence of CAP_CHOWN
	// would pass while ping could not open SOCK_RAW.
	if !contains(caps.Bounding, "CAP_NET_RAW") {
		t.Fatal("CAP_NET_RAW is missing; the guest cannot open SOCK_RAW and ping fails silently on stdout")
	}
}

// TestAllFiveCapabilitySetsAgree pins that all five OCI sets carry the same
// list. Kata only applies the sets the spec names, so a set left nil is a set
// the container does not have, regardless of what Bounding says.
func TestAllFiveCapabilitySetsAgree(t *testing.T) {
	caps := mustSpec(t).Process.Capabilities
	if caps == nil {
		t.Fatal("Process.Capabilities is nil")
	}

	sets := map[string][]string{
		"Bounding":    caps.Bounding,
		"Effective":   caps.Effective,
		"Inheritable": caps.Inheritable,
		"Permitted":   caps.Permitted,
		"Ambient":     caps.Ambient,
	}
	want := sortedCopy(wantCapabilities)

	names := []string{"Bounding", "Effective", "Inheritable", "Permitted", "Ambient"}
	for _, name := range names {
		got := sets[name]
		if got == nil {
			t.Errorf("%s set is nil; kata applies only the sets the spec names", name)
			continue
		}
		if g := sortedCopy(got); !reflect.DeepEqual(g, want) {
			t.Errorf("%s set = %v, want %v", name, g, want)
		}
	}
}

// TestCapabilitiesAppearInTheEncodedBytes closes the hole a struct-level
// assertion leaves open: a builder that sets Capabilities on one object but
// sends another, or a Process built without the field, would still look right
// in memory. This marshals the real requests and looks for the names in the
// wire bytes.
func TestCapabilitiesAppearInTheEncodedBytes(t *testing.T) {
	create, err := proto.Marshal(payload.CreateContainer("c-1", nil))
	if err != nil {
		t.Fatalf("marshal CreateContainerRequest: %v", err)
	}
	exec, err := proto.Marshal(payload.ExecProcess("c-1", "e-1", command.Command{
		Path: "/bin/sh", Args: []string{"-c", "true"},
	}))
	if err != nil {
		t.Fatalf("marshal ExecProcessRequest: %v", err)
	}

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"CreateContainerRequest", create},
		{"ExecProcessRequest", exec},
	} {
		for _, cap := range wantCapabilities {
			if !bytes.Contains(tc.body, []byte(cap)) {
				t.Errorf("%s encoded bytes do not contain %q; the capability is in the struct but not on the wire", tc.name, cap)
			}
		}
	}

	// And the reverse: a capability that was never sent must not appear, so a
	// builder cannot pass by padding the list.
	for _, unwanted := range []string{"CAP_SYS_ADMIN", "CAP_SYS_PTRACE"} {
		if bytes.Contains(create, []byte(unwanted)) {
			t.Errorf("CreateContainerRequest encoded bytes contain %q, which is not in the Moby default set", unwanted)
		}
	}
}

// TestCapabilityPolicyClassifiesEssentialAndOptional pins the split the policy
// model is built on: the essential baseline and the optional opt-ins are
// disjoint, the optional set is exactly the documented five names, and their
// union is the Moby default set the runtime sends when no policy is requested.
// A capability that silently moves between the two halves changes what a
// restrictive policy grants, so this asserts both sides, not just the union.
func TestCapabilityPolicyClassifiesEssentialAndOptional(t *testing.T) {
	essential := payload.EssentialCapabilities()
	optional := payload.OptionalCapabilities()

	if len(essential) == 0 {
		t.Fatal("EssentialCapabilities returned an empty baseline")
	}
	wantOptional := []string{
		"CAP_AUDIT_WRITE",
		"CAP_MKNOD",
		"CAP_NET_RAW",
		"CAP_SETFCAP",
		"CAP_SETPCAP",
	}
	if got := sortedCopy(optional); !reflect.DeepEqual(got, wantOptional) {
		t.Errorf("OptionalCapabilities = %v, want exactly %v", got, wantOptional)
	}
	for _, cap := range essential {
		if contains(optional, cap) {
			t.Errorf("capability %q is both essential and optional; the classification must be disjoint", cap)
		}
	}
	union := append(append([]string(nil), essential...), optional...)
	if got, want := sortedCopy(union), sortedCopy(wantCapabilities); !reflect.DeepEqual(got, want) {
		t.Errorf("essential + optional = %v, want the Moby default set %v", got, want)
	}
}

// TestCapabilityPolicyOverrideRestrictiveAndExpanded pins the explicit policy
// override on SpecRequest.Caps. A non-nil zero policy is the restrictive
// essential-only grant; Optional opts into named optional capabilities; Extra is
// the deliberate expansion path outside the documented sets. Every case also
// asserts all five OCI capability sets agree, because kata applies only the sets
// the spec names.
func TestCapabilityPolicyOverrideRestrictiveAndExpanded(t *testing.T) {
	essential := sortedCopy(payload.EssentialCapabilities())
	withNetRaw := sortedCopy(append(append([]string(nil), payload.EssentialCapabilities()...), "CAP_NET_RAW"))
	expanded := sortedCopy(append(append([]string(nil), payload.EssentialCapabilities()...),
		"CAP_NET_RAW", "CAP_SYS_ADMIN"))

	tests := []struct {
		name   string
		policy *payload.CapabilityPolicy
		want   []string
	}{
		{name: "restrictive_essential_only", policy: &payload.CapabilityPolicy{}, want: essential},
		{
			name:   "selective_optional_opt_in",
			policy: &payload.CapabilityPolicy{Optional: []string{"CAP_NET_RAW"}},
			want:   withNetRaw,
		},
		{
			name: "expanded_extra",
			policy: &payload.CapabilityPolicy{
				Optional: []string{"CAP_NET_RAW"},
				Extra:    []string{"CAP_SYS_ADMIN"},
			},
			want: expanded,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
				payload.SpecRequest{Caps: tt.policy})
			if err != nil {
				t.Fatalf("containerSpec with policy %+v = %v", tt.policy, err)
			}
			assertAllFiveCapabilitySetsAgree(t, spec.Process.Capabilities, tt.want)
		})
	}

	// The restrictive policy must really have dropped the optional grants, not
	// merely omitted them from Bounding while leaving another set populated.
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{Caps: &payload.CapabilityPolicy{}})
	if err != nil {
		t.Fatalf("containerSpec with restrictive policy = %v", err)
	}
	for _, cap := range payload.OptionalCapabilities() {
		if contains(spec.Process.Capabilities.Bounding, cap) {
			t.Errorf("restrictive policy granted optional capability %q", cap)
		}
	}
}

// TestCapabilityPolicyRejectsUnknownNames pins that a typo in a policy is an
// error rather than a silently missing grant: rustjail drops every capability
// the spec does not name, so an unknown name would otherwise be invisible.
func TestCapabilityPolicyRejectsUnknownNames(t *testing.T) {
	cfg := image.ImageConfig{Entrypoint: []string{"/bin/true"}}
	tests := []struct {
		name   string
		policy *payload.CapabilityPolicy
		bad    string
	}{
		{
			name:   "unknown_optional",
			policy: &payload.CapabilityPolicy{Optional: []string{"CAP_NOT_A_CAP"}},
			bad:    "CAP_NOT_A_CAP",
		},
		{
			name:   "essential_is_not_optional",
			policy: &payload.CapabilityPolicy{Optional: []string{"CAP_CHOWN"}},
			bad:    "CAP_CHOWN",
		},
		{
			name:   "extra_without_cap_prefix",
			policy: &payload.CapabilityPolicy{Extra: []string{"SYS_ADMIN"}},
			bad:    "SYS_ADMIN",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildSpec(t, cfg, payload.SpecRequest{Caps: tt.policy})
			if err == nil {
				t.Fatalf("containerSpec accepted invalid policy %+v, built %+v", tt.policy, spec)
			}
			if spec != nil {
				t.Fatalf("containerSpec returned a spec alongside its error: %+v", spec)
			}
			if !strings.Contains(err.Error(), tt.bad) {
				t.Errorf("error %q does not name the rejected capability %q", err, tt.bad)
			}
		})
	}
}

// TestExecProcessWithPolicyHonorsCapabilityPolicy pins that the explicit policy
// path exists for exec requests too, while the existing ExecProcess call keeps
// the default Moby set for compatibility with the guest call sites.
func TestExecProcessWithPolicyHonorsCapabilityPolicy(t *testing.T) {
	cmd := command.Command{Path: "/bin/true"}

	def := payload.ExecProcess("ctr-1", "exec-1", cmd)
	if def.GetProcess() == nil {
		t.Fatal("ExecProcess built no Process")
	}
	assertAllFiveCapabilitySetsAgree(t, def.GetProcess().Capabilities, sortedCopy(wantCapabilities))

	restrictive := &payload.CapabilityPolicy{}
	req, err := payload.ExecProcessWithPolicy("ctr-1", "exec-2", cmd, restrictive)
	if err != nil {
		t.Fatalf("ExecProcessWithPolicy(restrictive) = %v", err)
	}
	assertAllFiveCapabilitySetsAgree(t, req.GetProcess().Capabilities, sortedCopy(payload.EssentialCapabilities()))

	optIn := &payload.CapabilityPolicy{Optional: []string{"CAP_NET_RAW"}}
	req, err = payload.ExecProcessWithPolicy("ctr-1", "exec-3", cmd, optIn)
	if err != nil {
		t.Fatalf("ExecProcessWithPolicy(opt-in) = %v", err)
	}
	want := sortedCopy(append(append([]string(nil), payload.EssentialCapabilities()...), "CAP_NET_RAW"))
	assertAllFiveCapabilitySetsAgree(t, req.GetProcess().Capabilities, want)

	bad, err := payload.ExecProcessWithPolicy("ctr-1", "exec-4", cmd,
		&payload.CapabilityPolicy{Optional: []string{"CAP_NOT_A_CAP"}})
	if err == nil {
		t.Fatalf("ExecProcessWithPolicy accepted an unknown optional capability: %+v", bad)
	}
	if bad != nil {
		t.Fatalf("ExecProcessWithPolicy returned a request alongside its error: %+v", bad)
	}
}

// assertAllFiveCapabilitySetsAgree checks Bounding/Effective/Inheritable/
// Permitted/Ambient all carry exactly want. A nil set is an absent set because
// kata applies only what the spec names.
func assertAllFiveCapabilitySetsAgree(t *testing.T, caps *agentgrpc.LinuxCapabilities, want []string) {
	t.Helper()
	if caps == nil {
		t.Fatal("Process.Capabilities is nil")
	}
	sets := map[string][]string{
		"Bounding":    caps.Bounding,
		"Effective":   caps.Effective,
		"Inheritable": caps.Inheritable,
		"Permitted":   caps.Permitted,
		"Ambient":     caps.Ambient,
	}
	want = sortedCopy(want)
	for _, name := range []string{"Bounding", "Effective", "Inheritable", "Permitted", "Ambient"} {
		got := sets[name]
		if got == nil {
			t.Errorf("%s set is nil; kata applies only the sets the spec names", name)
			continue
		}
		if g := sortedCopy(got); !reflect.DeepEqual(g, want) {
			t.Errorf("%s set = %v, want %v", name, g, want)
		}
	}
}
