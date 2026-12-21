package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/shared/image"
	"google.golang.org/protobuf/proto"
	"testing"
)

// buildSpec builds the container spec through the public image-driven builder.
// It is the shape the payload helpers see in production, and it fails the test
// rather than returning a half-built spec.
func buildSpec(t *testing.T, cfg image.ImageConfig, req payload.SpecRequest) (*agentgrpc.Spec, error) {
	t.Helper()
	r, err := payload.CreateContainerFromImage("ctr-1", cfg, req)
	if err != nil {
		return nil, err
	}
	return r.OCI, nil
}

// mustUpdateInterface builds the UpdateInterface request, failing the test if
// the attachment is rejected.
func mustUpdateInterface(t *testing.T, att model.Attachment) *agentgrpc.UpdateInterfaceRequest {
	t.Helper()
	req, err := payload.UpdateInterface(att)
	if err != nil {
		t.Fatalf("UpdateInterface: %v", err)
	}
	return req
}

// mustSpec builds the container spec for an image that names /bin/sh with no
// caller override.
func mustSpec(t *testing.T) *agentgrpc.Spec {
	t.Helper()
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/sh"}}, payload.SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec(/bin/sh) = %v", err)
	}
	return spec
}

// mustAttachment constructs the spec's attachment, failing loudly rather than
// silently handing a builder the zero value.
func mustAttachment(spec model.AttachmentSpec) model.Attachment {
	att, err := model.NewAttachment(spec)
	if err != nil {
		panic("mustAttachment: " + err.Error())
	}
	return att
}

func mustRoundTrip[T proto.Message](t *testing.T, in, out T) {
	t.Helper()
	body, err := proto.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := proto.Unmarshal(body, out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
}

// sortedCopy returns a sorted copy so set comparison does not depend on order.
func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sortStrings(out)
	return out
}

func sortStrings(in []string) {
	for i := 1; i < len(in); i++ {
		for j := i; j > 0 && in[j] < in[j-1]; j-- {
			in[j], in[j-1] = in[j-1], in[j]
		}
	}
}

// difference returns the elements of a that are absent from b.
func difference(a, b []string) []string {
	seen := make(map[string]bool, len(b))
	for _, s := range b {
		seen[s] = true
	}
	var out []string
	for _, s := range a {
		if !seen[s] {
			out = append(out, s)
		}
	}
	return out
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// itoa avoids importing strconv only for error formatting.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// hostAddr is the host side of the /30, which UpdateRoutes uses as the default
// gateway. It is derived in the test from the attachment the same way the
// builder does, and the assertion below pins the result to 10.0.0.1.
const hostAddr = "10.0.0.1"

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
