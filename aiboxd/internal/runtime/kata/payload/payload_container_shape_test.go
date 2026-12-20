package payload

import (
	"aiboxd/internal/image"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"go/ast"
	"go/parser"
	"go/token"
	"google.golang.org/protobuf/proto"
	"os"
	"path/filepath"
	"reflect"
	"sort"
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

// The generated payloads' shape: one place builds the spec, the second container carries sandbox pidns, and the create request has no interfaces field.

// TestSpecIsBuiltInExactlyOnePlace parses this package's own source and fails
// if an &agentgrpc.Spec{...} literal appears in more than one function. This is
// the guard that stops the capability list being re-typed elsewhere: a second
// spec literal is how the demo's list drifted.
func TestSpecIsBuiltInExactlyOnePlace(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}

	fset := token.NewFileSet()
	type site struct {
		file string
		fn   string
		line int
	}
	var sites []site

	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if isSpecLiteral(lit) {
					sites = append(sites, site{file: name, fn: fn.Name.Name, line: fset.Position(lit.Pos()).Line})
				}
				return true
			})
		}
	}

	if len(sites) != 1 {
		var where []string
		for _, s := range sites {
			where = append(where, filepath.Base(s.file)+":"+itoa(s.line)+" in "+s.fn)
		}
		t.Fatalf("found %d OCI Spec literals, want exactly 1: %v\n"+
			"a second literal is how the capability list gets re-typed and diverges",
			len(sites), where)
	}
	if got := sites[0].fn; got != "containerSpec" {
		t.Fatalf("the single Spec literal is in %s, want containerSpec", got)
	}
}

// TestSecondContainerCarriesSandboxPidns pins the correction that made exec
// work: ExecProcess needs a pid namespace that has a path, which exists only
// after a pause container has registered one. Without SandboxPidns the agent
// got EINVAL joining pidns, then ENOMEM forking from its multithreaded runtime.
func TestSecondContainerCarriesSandboxPidns(t *testing.T) {
	att := testAttachment()

	pause := PauseContainer("sb-1")
	if pause.SandboxPidns {
		t.Error("pause container sets SandboxPidns; it is the one that CREATES the namespace")
	}
	if got := pause.ContainerId; got != PauseContainerID {
		t.Errorf("pause ContainerId = %q, want %q", got, PauseContainerID)
	}

	real := CreateContainer("sb-1", "c-1", att, nil)
	if !real.SandboxPidns {
		t.Fatal("CreateContainer does not set SandboxPidns; ExecProcess would fail with EINVAL joining pidns")
	}
	if real.OCI == nil || real.OCI.Process == nil {
		t.Fatal("CreateContainer carries no OCI process")
	}
	// The spec must not name a pid namespace of its own: the point of
	// SandboxPidns is that the agent injects a path-bearing one.
	if real.OCI.Linux != nil {
		for _, ns := range real.OCI.Linux.Namespaces {
			if ns.Type == "pid" {
				t.Errorf("OCI spec carries a pid namespace (%+v); the agent must inject the sandbox one", ns)
			}
		}
	}
}

// TestCreateSandboxRequestHasNoInterfacesField is a reflection assertion that
// the builder returns only fields the proto actually has. An earlier design
// for this step asserted CreateSandboxRequest carries Interfaces and Routes; it
// does not, and those are the separate UpdateInterface/UpdateRoutes RPCs.
func TestCreateSandboxRequestHasNoInterfacesField(t *testing.T) {
	typ := reflect.TypeOf(agentgrpc.CreateSandboxRequest{})
	for _, banned := range []string{"Interfaces", "Routes", "Interface"} {
		if _, ok := typ.FieldByName(banned); ok {
			t.Errorf("CreateSandboxRequest suddenly has a %q field; the payload split is no longer valid", banned)
		}
	}

	req := CreateSandbox("sb-1", "kata-demo", "203.0.113.9")
	if req == nil {
		t.Fatal("CreateSandbox returned nil")
	}
	// Everything set must be a field the descriptor knows about, or the value
	// silently does not reach the wire.
	if req.ProtoReflect().Descriptor().FullName() != "grpc.CreateSandboxRequest" {
		t.Errorf("unexpected descriptor %q", req.ProtoReflect().Descriptor().FullName())
	}
	if got := req.SandboxId; got != "sb-1" {
		t.Errorf("SandboxId = %q, want %q", got, "sb-1")
	}
	if got := req.Hostname; got != "kata-demo" {
		t.Errorf("Hostname = %q, want %q", got, "kata-demo")
	}
}

// mustSpec builds the container spec for an image that names /bin/sh with no
// caller override. It is the shape the payload helpers see in production, and
// it fails the test rather than returning a half-built spec.
func mustSpec(t *testing.T) *agentgrpc.Spec {
	t.Helper()
	spec, err := containerSpec(image.ImageConfig{Entrypoint: []string{"/bin/sh"}}, SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec(/bin/sh) = %v", err)
	}
	return spec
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

// isSpecLiteral reports whether lit is a composite literal of the OCI Spec
// type, written either as agentgrpc.Spec or unqualified Spec.
func isSpecLiteral(lit *ast.CompositeLit) bool {
	switch t := lit.Type.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "Spec"
	case *ast.Ident:
		return t.Name == "Spec"
	}
	return false
}

// sortedCopy returns a sorted copy so set comparison does not depend on order.
func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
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

// ==== from dns_payload_test.go ====
// The tests here pin the DELIVERY half of the resolver: whatever addresses the
// composition root resolved (-dns, AIBOXD_DNS, or the host's resolv.conf) must
// reach CreateSandboxRequest.Dns as complete resolv.conf directives, on the
// SANDBOX's own request and not on a shared default.
//
// What is deliberately NOT here: where those addresses come from. Choosing them
// is a host and deployment decision (cmd/aiboxd), and a package that also read
// /etc/resolv.conf would be deciding that twice.
