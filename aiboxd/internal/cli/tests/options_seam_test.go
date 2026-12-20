package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const optionsImportPath = "aiboxd/internal/cli/options"

// seamMethods is the set S: methods a test uses to state or read an Options
// value directly.
var seamMethods = map[string]bool{
	"SetBackend":     true,
	"SetAssetsRoot":  true,
	"SetAssetPaths":  true,
	"AssetInputs":    true,
	"SetCacheDir":    true,
	"SetNetNSDir":    true,
	"SetChrootBase":  true,
	"SetVMMNoFile":   true,
	"AuthTokenValue": true,
	"GIDPolicyRaw":   true,
	"DNSList":        true,
	"AssetsDirValue": true,
	"ResolvedAssets": true,
	"UID":            true,
	"GID":            true,
}

// seamFuncs is the set F: package-level helpers a test calls through the
// options import.
var seamFuncs = map[string]bool{
	"RequireAsset": true,
	"NewVMIDsFor":  true,
}

func isSeamName(name string) bool { return seamMethods[name] || seamFuncs[name] }

func seamAllNames() []string {
	names := make([]string, 0, len(seamMethods)+len(seamFuncs))
	for n := range seamMethods {
		names = append(names, n)
	}
	for n := range seamFuncs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// TestOptionsTestSeamsAreCalledOnlyByTests guards that the options test seam is
// production-dead: no non-test file outside the two seam declaration files may
// call a name in S∪F.
//
// SCOPE LIMIT: only *ast.CallExpr nodes are matched. A function value taken
// without calling it (for example `f := o.SetBackend`) is not detected; no
// production hit of that form exists today.
func TestOptionsTestSeamsAreCalledOnlyByTests(t *testing.T) {
	root := moduleRoot(t)
	optionsDir := filepath.Join(root, "internal", "cli", "options")
	skip := map[string]bool{
		filepath.Join(optionsDir, "for_tests.go"):  true,
		filepath.Join(optionsDir, "assertions.go"): true,
	}
	fset := token.NewFileSet()
	scannedOptions, scannedImporters := 0, 0

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			base := filepath.Base(path)
			if base == "vendor" || strings.HasPrefix(base, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if skip[path] {
			return nil
		}
		inOptionsDir := filepath.Dir(path) == optionsDir
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		importsOptions := false
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err == nil && p == optionsImportPath {
				importsOptions = true
				break
			}
		}
		if !inOptionsDir && !importsOptions {
			return nil
		}
		if inOptionsDir {
			scannedOptions++
		} else {
			scannedImporters++
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if isSeamName(fun.Sel.Name) {
					name = fun.Sel.Name
				}
			case *ast.Ident:
				if inOptionsDir && seamFuncs[fun.Name] {
					name = fun.Name
				}
			}
			if name == "" {
				return true
			}
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s:%d calls options test seam %q from a non-test file; production code must not use the test seam",
				rel, fset.Position(call.Pos()).Line, name)
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if scannedOptions == 0 {
		t.Fatal("scanned no non-seam production file in internal/cli/options: the walk would pass vacuously")
	}
	if scannedImporters == 0 {
		t.Fatal("scanned no non-test file importing internal/cli/options: the walk would pass vacuously")
	}
}

// TestOptionsTestSeamsHaveTestCallers requires every name in S∪F to be called
// from at least one _test.go under internal/cli, so an unused seam entry is a
// named failure rather than silent dead surface.
func TestOptionsTestSeamsHaveTestCallers(t *testing.T) {
	root := moduleRoot(t)
	cliDir := filepath.Join(root, "internal", "cli")
	fset := token.NewFileSet()
	counts := map[string]int{}
	for _, name := range seamAllNames() {
		counts[name] = 0
	}

	err := filepath.WalkDir(cliDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			base := filepath.Base(path)
			if base == "vendor" || strings.HasPrefix(base, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			case *ast.Ident:
				name = fun.Name
			}
			if isSeamName(name) {
				counts[name]++
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", cliDir, err)
	}
	for _, name := range seamAllNames() {
		if counts[name] < 1 {
			t.Errorf("options test seam %q has no _test.go caller under internal/cli: an unused seam entry is dead and must be deleted", name)
		}
	}
}

// TestOptionsTestSeamsAreDeclaredExactly pins the seam's surface: the exported
// functions in the two seam files are exactly S∪F, no exported types are
// declared, and AssetInputs returns the unexported []assetInput.
func TestOptionsTestSeamsAreDeclaredExactly(t *testing.T) {
	root := moduleRoot(t)
	optionsDir := filepath.Join(root, "internal", "cli", "options")
	fset := token.NewFileSet()
	gotFuncs := map[string]bool{}

	for _, name := range []string{"for_tests.go", "assertions.go"} {
		path := filepath.Join(optionsDir, name)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.IsExported() {
					gotFuncs[d.Name.Name] = true
				}
				if d.Name.Name == "AssetInputs" {
					results := d.Type.Results
					if results == nil || len(results.List) != 1 {
						t.Errorf("%s: AssetInputs must have exactly one result", name)
						continue
					}
					arr, ok := results.List[0].Type.(*ast.ArrayType)
					if !ok {
						t.Errorf("%s: AssetInputs result is %T, want []assetInput", name, results.List[0].Type)
						continue
					}
					elt, ok := arr.Elt.(*ast.Ident)
					if !ok || elt.Name != "assetInput" {
						t.Errorf("%s: AssetInputs element type must be the unexported assetInput", name)
					}
				}
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if ok && ts.Name.IsExported() {
						t.Errorf("%s declares exported type %q: the test seam exposes no types", name, ts.Name.Name)
					}
				}
			}
		}
	}

	want := seamAllNames()
	for _, name := range want {
		if !gotFuncs[name] {
			t.Errorf("options test seam %q is missing from the declaration files", name)
		}
	}
	for name := range gotFuncs {
		if !isSeamName(name) {
			t.Errorf("exported function %q is not in the documented seam S∪F", name)
		}
	}
}
