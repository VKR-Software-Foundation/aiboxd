package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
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
	att := testAttachment()

	create, err := proto.Marshal(payload.CreateContainer("sb-1", "c-1", att, nil))
	if err != nil {
		t.Fatalf("marshal CreateContainerRequest: %v", err)
	}
	exec, err := proto.Marshal(payload.ExecProcess("sb-1", "c-1", "e-1", command.Command{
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
