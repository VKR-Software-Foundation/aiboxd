package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// TestDefaultWorkingDirectoryIsOneConstantInEveryPackage is the cross-package
// half of the one-constant rule.
//
// internal/adapters/inbound/daemon's own two tests pin its use; this one pins the OTHER consumer. The
// artifact pipeline materialises the directory inside every image it packs
// (internal/adapters/outbound/artifacts/artifacts.go, ensureWorkingDir), and it declared
// the path as its own `InGuestWorkingDir = "/vercel/sandbox"` literal. Two
// literals with the same value today are two sources of truth: an edit to one
// leaves the served default naming a directory the image does not contain, and
// the SDK's default exec then fails with ENOENT in the guest, far from the
// cause.
//
// internal/adapters/inbound/daemon cannot import artifacts (TestDaemonImportsOnlyItsAllowedSlices) and artifacts
// must not import internal/adapters/inbound/daemon, so the value lives in internal/shared/kernel and both
// reference it. This test reads artifacts' source — a non-test file — and
// refuses a string literal equal to the path, the same technique
// TestNoDuplicateWorkingDirLiteral uses on its own package.
//
// What it does NOT prove: that the constant is USED at every site inside
// artifacts (a site could hold a computed path). It proves the literal is gone,
// which is the drift this guard exists for.
//
// The walk is RECURSIVE over internal/adapters/outbound/artifacts. The alias that actually names
// kernel.DefaultWorkingDir lives one level down, in
// internal/adapters/outbound/artifacts/ingest/workingdir.go, and the pipeline that creates the
// directory lives beside it (ingest/build.go, EnsureWorkingDir). A top-level
// glob alone would therefore neither find the literal it forbids nor the
// reference it requires — it would only pass by looking at files that happen not
// to mention the path at all.
func TestDefaultWorkingDirectoryIsOneConstantInEveryPackage(t *testing.T) {
	if kernel.DefaultWorkingDir == "" {
		t.Fatal("kernel.DefaultWorkingDir is empty; the guard would compare against nothing")
	}

	files, err := artifactsSources("..", "..", "..", "..", "adapters", "outbound", "artifacts")
	if err != nil {
		t.Fatalf("walk internal/artifacts: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no artifacts sources found; the guard would pass on nothing")
	}
	// Non-vacuity, pinned to the site the walk exists to reach: a walk that
	// silently stopped at the artifact package root would be green on nothing,
	// which is exactly the regression this recursion was added to stop.
	const ingestAlias = "workingdir.go"
	sawIngestAlias := false
	for _, path := range files {
		if filepath.Base(path) == ingestAlias &&
			filepath.Base(filepath.Dir(path)) == "ingest" {
			sawIngestAlias = true
		}
	}
	if !sawIngestAlias {
		t.Fatalf("the walk over internal/artifacts did not reach %s/ingest/%s; it is "+
			"not recursive and would pass on the files the alias used to live in",
			filepath.Join("..", "..", "..", "..", "adapters", "outbound", "artifacts"), ingestAlias)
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
			if lit.Value == `"`+kernel.DefaultWorkingDir+`"` {
				checked++
				t.Errorf("%s: a non-test file hard-codes %q; it must reference "+
					"kernel.DefaultWorkingDir, or the directory the artifact creates and the "+
					"cwd the HTTP layer serves can drift",
					fset.Position(lit.Pos()), kernel.DefaultWorkingDir)
			}
			return true
		})
	}

	// A scan that found the literal nowhere is only meaningful if the constant
	// really is what the package needs; assert some non-test file still names the
	// identifier so this cannot pass on a package that stopped using it at all.
	usesIdentifier := ""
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
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "kernel" && sel.Sel.Name == "DefaultWorkingDir" {
				if usesIdentifier == "" {
					usesIdentifier = fset.Position(sel.Pos()).String()
				}
			}
			return true
		})
	}
	if usesIdentifier == "" {
		t.Error("internal/artifacts (recursive) never references kernel.DefaultWorkingDir; " +
			"the artifact pipeline must create the same directory the HTTP layer serves")
	}
}

// artifactsSources returns every .go file under dir, recursively, sorted so the
// scan order — and therefore the order of the errors it reports — is stable.
//
// It does not descend into the module's caches or the store's binary drop; only
// Go source can carry the literal or the reference this guard is about. Test
// files are returned and filtered by the caller, which needs to know they exist
// to keep the "tests may spell a fixture path" exemption explicit.
func artifactsSources(root ...string) ([]string, error) {
	dir := filepath.Join(root...)
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if filepath.Ext(path) == ".go" {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}
