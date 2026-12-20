package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSandboxOwnsTheLifecyclePorts is the ownership guard for the slice split.
//
// The slice is now a LAYERED one: the aggregate and its value objects in
// internal/domain/sandbox/model, the driven interfaces in internal/domain/sandbox/ports, the
// in-process catalogue and registries in internal/domain/sandbox/store, the use cases in
// internal/domain/sandbox/usecase, and a THIN root facade (aliases and forwarding
// constructors, no logic) that keeps the public import path stable.
//
// The ports moved into the slice's own ports layer. The former standalone ports
// package, which held the command-execution half, is GONE: that half is
// internal/domain/command now, and the restructure deleted the shim packages rather than
// leaving an alias beside each new home.
//
// Ownership is not a comment: a type that "lives" in two packages is a type with
// two definitions, and callers silently pick one. So this reads the sources and
// asserts:
//
//   - every sandbox-owned name is declared in internal/domain/sandbox or one of its
//     layers AND re-exported by the root facade,
//   - none of them is declared in internal/domain/command, and
//   - the shim packages no longer exist at all.
//
// GuestAgent sits on the list as the LIFECYCLE half. The composition lives in
// internal/domain/command: command.GuestAgent embeds sandbox.GuestAgent beside
// command.ExecAgent (internal/domain/command/ports/agent.go) for the one caller — the
// composition root — that needs the whole channel. That is a composition, not a
// second copy, and the declaration assertions below keep it that way.
//
// It complements TestSandboxImportsOnlyStdlibKernelAndImage, which proves the
// direction of each layer's imports; this proves nobody re-grew a second copy in
// the package that used to own them, and that the facade still exports the
// surface it promises.
func TestSandboxOwnsTheLifecyclePorts(t *testing.T) {
	// owned is the port surface AND the one value-object slice each port speaks:
	// what the root package must still export, because a caller outside the slice
	// wires and reads these names through it. A name on this list that the
	// facade does not export is an import break no behaviour test would see.
	owned := []string{
		"BootSpec", "Machine", "Runtime",
		"Network",
		"Artifact", "ArtifactStore",
		"IDGenerator",
		"SandboxCounter", "SandboxRepository",
		"GuestSpec", "GuestAgent",
		"Diagnoser", "SnapshotSource", "SnapshotAttestation", "SnapshotRef", "SnapshotLockKey",
		"Locks", "Machines", "Repo", "Deps",
		"Sandbox", "State", "Attachment", "AttachmentSpec", "MachineRef",
		"MemoryMiB", "VCPUs", "MaxSandboxes",
		"CreateSandbox", "StopSandbox", "ResumeSandbox",
		"NewSandbox", "NewAttachment", "NewRepo", "NewMachines", "NewLocks", "NewDeps",
		"NewCreateSandbox", "NewStopSandbox", "NewResumeSandbox",
		"Assess", "SettleFailed", "Teardown", "SyncTimeout",
		"SessionID", "ParseSessionID", "ValidateSandboxID",
		"ErrSandboxStopped", "ErrSandboxStopping", "ErrSandboxFailed", "ErrSandboxSnapshotting",
		"ErrSandboxNotResumable", "ErrProcessSurvived", "ErrCompensated",
		"StopReasonSnapshot",
	}

	declared := func(dir string) map[string]bool {
		t.Helper()
		out := map[string]bool{}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		fset := token.NewFileSet()
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.GenDecl:
					for _, s := range d.Specs {
						switch s := s.(type) {
						case *ast.TypeSpec:
							out[s.Name.Name] = true
						case *ast.ValueSpec:
							for _, n := range s.Names {
								out[n.Name] = true
							}
						}
					}
				case *ast.FuncDecl:
					// Constructor functions are declarations too: NewMachines in
					// ports would be a second registry under the old package.
					out[d.Name.Name] = true
				}
			}
		}
		return out
	}

	sandboxDir := ".."
	commandDir := filepath.Join("..", "..", "command")

	// The names may live in a LAYER now, so "declared in the slice" means
	// "declared in the root package or in one of its layers" — which is what a
	// caller importing aiboxd/internal/domain/sandbox actually receives, because the
	// facade re-exports every one of them.
	layers := []string{"", "model", "ports", "store", "usecase"}
	inSlice := map[string]bool{}
	for _, layer := range layers {
		dir := sandboxDir
		if layer != "" {
			dir = filepath.Join(sandboxDir, layer)
		}
		for name := range declared(dir) {
			inSlice[name] = true
		}
	}
	commandLayers := []string{"", "ports", "store", "usecase"}
	inCommand := map[string]bool{}
	for _, layer := range commandLayers {
		dir := commandDir
		if layer != "" {
			dir = filepath.Join(commandDir, layer)
		}
		for name := range declared(dir) {
			inCommand[name] = true
		}
	}
	facade := declared(sandboxDir)

	// The shim packages must be gone, not merely unused. An alias package left
	// behind is a second import path to the same rules, and the next adapter
	// imports whichever one it finds first.
	//
	// internal/domain/sandbox/ports is this slice's own layer, so the legacy
	// internal/ports package is told apart by its PARENT: a directory named
	// "ports" directly under internal/ is the shim, and this slice's layer is one
	// level deeper.
	for _, gone := range []string{"app", "contexts", "delivery", "infra"} {
		if _, err := os.Stat(filepath.Join("..", "..", "..", gone)); !os.IsNotExist(err) {
			t.Errorf("internal/%s still exists; the slice split must delete it rather than alias it", gone)
		}
	}
	// And the legacy ports shim: same parent, told apart from this slice's own
	// layer by not being internal/domain/sandbox/ports.
	if _, err := os.Stat(filepath.Join("..", "..", "..", "ports")); !os.IsNotExist(err) {
		t.Errorf("internal/ports still exists; the slice split must delete it rather than alias it")
	}

	// sandbox.Deps is the ONE deliberate exception, for the same reason GuestAgent is: the
	// command slice's command.Deps EMBEDS sandbox.Deps and adds the two command ports. That
	// is a composition — one lifecycle wiring with a command half bolted on — not a
	// second copy, and the embed is asserted below so it cannot silently become one.
	//
	// GuestAgent is the second: command.GuestAgent is a declared COMPOSITION
	// (sandbox.GuestAgent plus command.ExecAgent) for the one site that needs both
	// halves of the in-guest channel, and it embeds sandbox.GuestAgent rather than
	// restating the four lifecycle verbs. The embed is asserted below for the same
	// reason Deps' is.
	composed := map[string]bool{"Deps": true, "GuestAgent": true}

	for _, name := range owned {
		if !inSlice[name] {
			t.Errorf("%s is not declared in internal/sandbox or one of its layers; the lifecycle port set is incomplete", name)
		}
		if inCommand[name] && !composed[name] {
			t.Errorf("%s is declared in internal/command; the split left a second copy", name)
		}
		// The FACADE is the slice's public surface: a name that lives only in a
		// layer is a name every caller outside the slice would have to import a
		// layer to reach, which is the boundary this split exists to keep.
		if !facade[name] {
			t.Errorf("%s is not exported by the root facade; a caller outside the slice would have to reach into a layer", name)
		}
	}
	if !facade["NewDeps"] {
		t.Error("the root facade does not offer NewDeps; the wiring constructor is not forwarded")
	}

	// And both compositions really are EMBEDS: a restated Deps would re-list the
	// fields, and a restated GuestAgent would re-declare the four lifecycle verbs,
	// which is exactly the drift this file exists to prevent.
	if !commandDepsEmbedsSandboxDeps(t, filepath.Join(commandDir, "ports")) {
		t.Error("internal/command Deps does not embed sandbox.Deps; it restates the wiring instead of composing it")
	}
	if !commandGuestAgentEmbedsSandboxGuestAgent(t, filepath.Join(commandDir, "ports")) {
		t.Error("internal/command GuestAgent does not embed sandbox.GuestAgent; it restates the lifecycle verbs instead of composing them")
	}
}

// commandGuestAgentEmbedsSandboxGuestAgent parses command/ports/agent.go and reports
// whether the command.GuestAgent interface carries an EMBEDDED sandbox.GuestAgent.
func commandGuestAgentEmbedsSandboxGuestAgent(t *testing.T, dir string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "agent.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse command/ports/agent.go: %v", err)
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "GuestAgent" {
				continue
			}
			it, ok := ts.Type.(*ast.InterfaceType)
			if !ok {
				continue
			}
			for _, field := range it.Methods.List {
				if len(field.Names) != 0 {
					continue
				}
				if sel, ok := field.Type.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "sandbox" && sel.Sel.Name == "GuestAgent" {
						return true
					}
				}
			}
		}
	}
	return false
}

// commandDepsEmbedsSandboxDeps parses command/ports/deps.go and reports whether the
// sandbox.Deps struct carries an EMBEDDED sandbox.Deps field.
func commandDepsEmbedsSandboxDeps(t *testing.T, dir string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "deps.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse command/ports/deps.go: %v", err)
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "Deps" {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, field := range st.Fields.List {
				if len(field.Names) != 0 {
					continue
				}
				if sel, ok := field.Type.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "sandbox" && sel.Sel.Name == "Deps" {
						return true
					}
				}
			}
		}
	}
	return false
}
