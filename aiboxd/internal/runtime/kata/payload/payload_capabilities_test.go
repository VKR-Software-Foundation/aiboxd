package payload

import (
	"aiboxd/internal/command"
	"aiboxd/internal/image"
	"bytes"
	"google.golang.org/protobuf/proto"
	"reflect"
	"strings"
	"testing"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The payload tests assert the exact protobuf the adapter emits, and the spec
// tests pin the container spec built from the image config — both are reached
// through package-private builders (defaultContainerArgs, buildSpec,
// defaultEnv). They are grouped here by behaviour, not by source file.

// ==== from spec_image_test.go ====
// assertSpecOK builds a spec and reports the error instead of taking the test
// down, so each test can assert both the shape and the failure mode.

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

	spec, err := buildSpec(t, cfg, SpecRequest{})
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

// wantCapabilities is copied verbatim from demo/agent-probe/spec.go, which is
// Moby's DefaultCapabilities and the list that made the guest ping work. It is
// written out again here on purpose: the test must hold its own copy, or
// deleting a capability from both the builder and the test's source would
// silently agree.
var wantCapabilities = []string{
	"CAP_CHOWN",
	"CAP_DAC_OVERRIDE",
	"CAP_FSETID",
	"CAP_FOWNER",
	"CAP_MKNOD",
	"CAP_NET_RAW",
	"CAP_SETGID",
	"CAP_SETUID",
	"CAP_SETFCAP",
	"CAP_SETPCAP",
	"CAP_NET_BIND_SERVICE",
	"CAP_SYS_CHROOT",
	"CAP_KILL",
	"CAP_AUDIT_WRITE",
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

	create, err := proto.Marshal(CreateContainer("sb-1", "c-1", att, nil))
	if err != nil {
		t.Fatalf("marshal CreateContainerRequest: %v", err)
	}
	exec, err := proto.Marshal(ExecProcess("sb-1", "c-1", "e-1", command.Command{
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
