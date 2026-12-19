package httpapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"

	"aiboxd/internal/domain"
)

// TestDefaultWorkingDirectoryIsOneConstantInEveryPackage is the cross-package
// half of the one-constant rule.
//
// httpapi's own two tests pin its use; this one pins the OTHER consumer. The
// artifact pipeline materialises the directory inside every image it packs
// (internal/adapters/artifacts/artifacts.go, ensureWorkingDir), and it declared
// the path as its own `InGuestWorkingDir = "/vercel/sandbox"` literal. Two
// literals with the same value today are two sources of truth: an edit to one
// leaves the served default naming a directory the image does not contain, and
// the SDK's default exec then fails with ENOENT in the guest, far from the
// cause.
//
// httpapi cannot import artifacts (TestHTTPAPIImportsNoAdapter) and artifacts
// must not import httpapi, so the value lives in domain and both reference it.
// This test reads artifacts' source — a non-test file — and refuses a string
// literal equal to the path, the same technique TestNoDuplicateWorkingDirLiteral
// uses on its own package.
//
// What it does NOT prove: that the constant is USED at every site inside
// artifacts (a site could hold a computed path). It proves the literal is gone,
// which is the drift this guard exists for.
func TestDefaultWorkingDirectoryIsOneConstantInEveryPackage(t *testing.T) {
	if domain.DefaultWorkingDir == "" {
		t.Fatal("domain.DefaultWorkingDir is empty; the guard would compare against nothing")
	}

	files, err := filepath.Glob(filepath.Join("..", "artifacts", "*.go"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no artifacts sources found; the guard would pass on nothing")
	}

	fset := token.NewFileSet()
	checked := 0
	for _, path := range files {
		if filepath.Ext(path) != ".go" {
			continue
		}
		base := filepath.Base(path)
		if len(base) > 8 && base[len(base)-8:] == "_test.go" {
			continue // tests may spell a fixture path
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if lit.Value == `"`+domain.DefaultWorkingDir+`"` {
				checked++
				t.Errorf("%s: a non-test file hard-codes %q; it must reference "+
					"domain.DefaultWorkingDir, or the directory the artifact creates and the "+
					"cwd the HTTP layer serves can drift",
					fset.Position(lit.Pos()), domain.DefaultWorkingDir)
			}
			return true
		})
	}

	// A scan that found the literal nowhere is only meaningful if the constant
	// really is what the package needs; assert the package still names the
	// identifier so this cannot pass on a package that stopped using it at all.
	usesIdentifier := false
	for _, path := range files {
		if filepath.Ext(path) != ".go" {
			continue
		}
		base := filepath.Base(path)
		if len(base) > 8 && base[len(base)-8:] == "_test.go" {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "domain" && sel.Sel.Name == "DefaultWorkingDir" {
				usesIdentifier = true
			}
			return true
		})
	}
	if !usesIdentifier {
		t.Error("internal/adapters/artifacts never references domain.DefaultWorkingDir; the " +
			"artifact pipeline must create the same directory the HTTP layer serves")
	}
}
