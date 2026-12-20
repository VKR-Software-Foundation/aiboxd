package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The generated payloads' shape: one place builds the spec, the second container carries sandbox pidns, and the create request has no interfaces field.

// TestSpecIsBuiltInExactlyOnePlace parses the payload package's own source and
// fails if an &agentgrpc.Spec{...} literal appears in more than one function.
// This is the guard that stops the capability list being re-typed elsewhere: a
// second spec literal is how the demo's list drifted.
func TestSpecIsBuiltInExactlyOnePlace(t *testing.T) {
	dir := filepath.Join("..", "payload")
	entries, err := os.ReadDir(dir)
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
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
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

	pause := payload.PauseContainer("sb-1")
	if pause.SandboxPidns {
		t.Error("pause container sets SandboxPidns; it is the one that CREATES the namespace")
	}
	if got := pause.ContainerId; got != payload.PauseContainerID {
		t.Errorf("pause ContainerId = %q, want %q", got, payload.PauseContainerID)
	}

	real := payload.CreateContainer("sb-1", "c-1", att, nil)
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

	req, err := payload.CreateSandboxChecked("sb-1", "kata-demo", []string{"203.0.113.9"})
	if err != nil {
		t.Fatalf("CreateSandboxChecked: %v", err)
	}
	if req == nil {
		t.Fatal("CreateSandboxChecked returned nil")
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
