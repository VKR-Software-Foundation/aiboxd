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

const optionsImportPath = "aiboxd/internal/adapters/inbound/cli/options"

// removedSeamFiles are the test-only declaration files that used to export
// construction and assertion seams from the options root.
var removedSeamFiles = []string{"test_construction.go", "test_assertions.go"}

// removedSeamNames are the exported test seams that must no longer be declared
// in the options root. The production assets subpackage keeps RequireAsset and
// AssetInputs as its own API; only the root re-exports are gone.
var removedSeamNames = map[string]bool{
	"SetBackend":                         true,
	"SetAssetsRoot":                      true,
	"SetAssetPaths":                      true,
	"AssetInputs":                        true,
	"SetCacheDir":                        true,
	"SetNetNSDir":                        true,
	"SetChrootBase":                      true,
	"SetVMMNoFile":                       true,
	"AuthTokenValue":                     true,
	"GIDPolicyRaw":                       true,
	"DNSList":                            true,
	"AssetsDirValue":                     true,
	"ResolvedAssets":                     true,
	"UID":                                true,
	"GID":                                true,
	"RequireAsset":                       true,
	"NewVMIDsFor":                        true,
	"SetTestAssetsDir":                   true,
	"SetTestTokenPath":                   true,
	"SetTestDefaultConfigPath":           true,
	"SetTestSystemdResolvedUpstreamPath": true,
}

// bannedProductionNames are package-level names that would reintroduce mutable
// test seams into the options production files.
var bannedProductionNames = map[string]bool{
	"ResolvConfPathVar": true,
	"testAssetsDir":     true,
	"tokenPath":         true,
	"defaultConfigPath": true,
}

func optionsDirOf(t *testing.T) string {
	t.Helper()
	return filepath.Join(moduleRoot(t), "internal", "adapters", "inbound", "cli", "options")
}

func parseProductionFiles(t *testing.T, dir string) map[string]*ast.File {
	t.Helper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files[path] = f
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	if len(files) == 0 {
		t.Fatal("scanned no production Go files under options")
	}
	return files
}

// TestOptionsTestSeamFilesAreGone pins that the two test-only seam declaration
// files have been deleted; the options root has no test seam layer left.
func TestOptionsTestSeamFilesAreGone(t *testing.T) {
	optionsDir := optionsDirOf(t)
	for _, name := range removedSeamFiles {
		path := filepath.Join(optionsDir, name)
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s still exists: the options test seam declaration files must be deleted", path)
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %s: %v", path, err)
		}
	}
}

// TestOptionsProductionHasNoTestSeams scans every production file in the
// options slice for reintroduced test seams: SetTest*/*ForTest exports, Test*
// named exports, removed root seam names, and the mutable path globals the
// refactor replaced with explicit parameters.
func TestOptionsProductionHasNoTestSeams(t *testing.T) {
	optionsDir := optionsDirOf(t)
	files := parseProductionFiles(t, optionsDir)
	for path, f := range files {
		rel, _ := filepath.Rel(optionsDir, path)
		inRoot := filepath.Dir(path) == optionsDir
		for _, d := range allDecls(f) {
			switch {
			case strings.HasPrefix(d.name, "SetTest"):
				t.Errorf("%s declares %s %q: SetTest seams are banned from options production files", rel, d.kind, d.name)
			case strings.HasPrefix(d.name, "testSet"):
				t.Errorf("%s declares %s %q: test-only setters are banned from options production files", rel, d.kind, d.name)
			case strings.HasSuffix(d.name, "ForTest"):
				t.Errorf("%s declares %s %q: *ForTest seams are banned from options production files", rel, d.kind, d.name)
			case ast.IsExported(d.name) && strings.HasPrefix(d.name, "Test"):
				t.Errorf("%s declares exported %s %q: Test*-named exports are banned from options production files", rel, d.kind, d.name)
			case bannedProductionNames[d.name]:
				t.Errorf("%s declares %s %q: mutable test seam global is banned", rel, d.kind, d.name)
			case inRoot && removedSeamNames[d.name]:
				t.Errorf("%s declares exported %s %q: the options root test seam was removed", rel, d.kind, d.name)
			}
		}
	}
}

// TestSeamGuardSeesMethodsAndNonFuncDecls pins that the guard's declaration
// scanner sees every declaration form: package funcs, methods, vars, consts and
// types. A scan that only matched package-level functions let a method or a var
// named SetTest... slip past the guard.
func TestSeamGuardSeesMethodsAndNonFuncDecls(t *testing.T) {
	src := `package options

func SetTestFunc() {}

func (o *Options) SetTestMethod() {}

var SetTestVar = 1

const SetTestConst = 2

type SetTestType int
`
	f, err := parser.ParseFile(token.NewFileSet(), "synthetic.go", src, 0)
	if err != nil {
		t.Fatalf("parse synthetic source: %v", err)
	}
	got := map[string]bool{}
	for _, d := range exportedDecls(f) {
		got[d.key()] = true
	}
	for _, want := range []string{
		"func:SetTestFunc",
		"method:Options.SetTestMethod",
		"var:SetTestVar",
		"const:SetTestConst",
		"type:SetTestType",
	} {
		if !got[want] {
			t.Errorf("exportedDecls missed %s (got %v)", want, got)
		}
	}
}

// exportedDecl is one declaration of a Go file. kind is one of "func",
// "method", "var", "const" or "type"; recv is the receiver base type name for
// methods.
type exportedDecl struct {
	kind string
	recv string
	name string
}

func (d exportedDecl) key() string {
	if d.kind == "method" {
		return "method:" + d.recv + "." + d.name
	}
	return d.kind + ":" + d.name
}

// allDecls returns every top-level declaration in f, exported or not.
func allDecls(f *ast.File) []exportedDecl {
	var out []exportedDecl
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				out = append(out, exportedDecl{kind: "func", name: d.Name.Name})
				continue
			}
			out = append(out, exportedDecl{kind: "method", recv: recvTypeName(d.Recv), name: d.Name.Name})
		case *ast.GenDecl:
			kind := ""
			switch d.Tok {
			case token.TYPE:
				kind = "type"
			case token.VAR:
				kind = "var"
			case token.CONST:
				kind = "const"
			default:
				continue
			}
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					out = append(out, exportedDecl{kind: kind, name: s.Name.Name})
				case *ast.ValueSpec:
					for _, n := range s.Names {
						out = append(out, exportedDecl{kind: kind, name: n.Name})
					}
				}
			}
		}
	}
	return out
}

// exportedDecls returns every exported declaration in f: package-level funcs,
// methods, vars, consts and types.
func exportedDecls(f *ast.File) []exportedDecl {
	var out []exportedDecl
	for _, d := range allDecls(f) {
		if ast.IsExported(d.name) {
			out = append(out, d)
		}
	}
	return out
}

func recvTypeName(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	expr := recv.List[0].Type
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// optionsPublicExports is the exported surface of the options package root,
// keyed by declaration kind and name. Every exported declaration in the root
// production files must be listed here, so a new exported method, var, const or
// type cannot slip past the guard unaccounted.
var optionsPublicExports = map[string]bool{
	// options.go: re-exported constants, vars and sentinels, types and accessors.
	"var:DemoFirecrackerRel": true, "var:DemoJailerRel": true,
	"var:DemoKernelRel": true, "var:DemoRootFSRel": true,
	"const:KindString": true, "const:KindInt": true,
	"const:KindArray": true, "const:KindBool": true,
	"const:ExitOK": true, "const:ExitFail": true, "const:ExitUsage": true,
	"const:BackendFake": true, "const:BackendReal": true,
	"const:AuthEnabledSummary": true, "const:HelpWrapColumn": true,
	"const:JSONFlagName": true, "const:LockFileName": true,
	"const:RootSummary": true, "const:RootUsageLine": true,
	"const:SandboxQuietFlag": true, "const:TokenRandBytes": true,
	"const:TokenNone": true, "const:TokenFlag": true,
	"const:TokenEnv": true, "const:TokenConfig": true,
	"const:TokenFile": true, "const:TokenGenerated": true,
	"var:ErrUsage": true, "var:ErrSystemdResolvedStub": true,
	"type:Options": true, "type:VMIDs": true,
	"type:RootConfig": true, "type:Doc": true, "type:Value": true,
	"type:EnvLookup": true, "type:TokenSource": true,
	"type:TokenFileState": true, "type:SandboxCreateOptions": true,
	"type:GIDPolicyValue": true, "type:SandboxVerbFlags": true,
	"type:Section":           true,
	"method:Options.Backend": true, "method:Options.Image": true,
	"method:Options.ChrootBase": true, "method:Options.NetNSDir": true,
	"method:Options.FirewallBackend": true,
	"method:Options.CacheDir":        true, "method:Options.AssetsRoot": true,
	"method:Options.MaxSandboxes": true, "method:Options.VMMNoFile": true,
	"method:Options.VMMNoFileCeiling": true, "method:Options.HTTPAddr": true,
	"method:Options.JailerPath": true, "method:Options.FirecrackerPath": true,
	"method:Options.KernelPath": true, "method:Options.RootFSPath": true,
	"method:Options.ResolvedDNS": true, "method:Options.Policy": true,
	"method:Options.VMMUID": true, "method:Options.VMMGID": true,
	"method:Options.ImageMap": true, "method:Options.ExecLin": true,
	"method:Options.MemMiB": true, "method:Options.VCPUs": true,

	// methods.go: the public wrappers and package-level API.
	"method:Options.NewVMIDs": true, "method:Options.FirecrackerConfig": true,
	"method:Options.NetworkConfig": true, "method:Options.Summarize": true,
	"method:Options.CapacityOf": true, "method:Options.RealAssets": true,
	"method:Options.RealAssetProblems":          true,
	"method:Options.ResolveDefaultAssets":       true,
	"method:Options.AssetsRootForReport":        true,
	"method:Options.ResolveGIDPolicy":           true,
	"method:Options.ResolveAuthToken":           true,
	"method:Options.ResolveAuthTokenOnlyForAPI": true,
	"method:Options.Validate":                   true, "method:Options.SelectedToken": true,
	"method:Options.TokenPath": true, "method:Options.ResolveStartupToken": true,
	"method:Options.PersistSuppliedToken": true,
	"method:Options.ResolveObservedToken": true,
	"method:Options.AuthSummary":          true, "method:Options.DNSServerList": true,
	"func:ApplyDefaultConfig": true, "func:ArtifactsConfig": true,
	"func:AssetsDirFlagName": true,
	"func:AuthTokenEnvName":  true, "func:AuthTokenFlagName": true,
	"func:CheckDescription": true, "func:CheckJailerNoFile": true,
	"func:ClientCommandPage": true,
	"func:CommandExamples":   true, "func:CommandExamplesPage": true,
	"func:CommandPage": true, "func:ConfigEnvName": true,
	"func:ConfigFlagName": true, "func:ConfigKeys": true,
	"func:ConfigTables": true, "func:DNSSection": true,
	"func:DNSEnvName": true, "func:DNSFlagName": true,
	"func:DefaultAssetsDir": true, "func:DefaultConfigPath": true,
	"func:DefaultResolvConfPath": true,
	"func:DefaultTokenPath":      true,
	"func:DropConfigFlag":        true, "func:EnsureNetNSDir": true,
	"func:ExitFor": true, "func:ExitStatusLines": true, "func:Fail": true,
	"func:FlagDefault": true, "func:FlagList": true,
	"func:GIDPolicyEnvName": true, "func:HTTPEnvName": true,
	"func:HTTPFlagName": true, "func:HelpUsage": true,
	"func:InstalledAssetsDir": true, "func:InstalledConfigPath": true,
	"func:IsBoolFlag":   true,
	"func:JailerNoFile": true, "func:LastPositionalWith": true,
	"func:ManualPage": true, "func:NewFlagSet": true,
	"func:NewFlagSetOptions": true, "func:OpenLog": true,
	"func:ParseRootFlag": true, "func:PlainCommandPage": true,
	"func:RealBackendSection": true, "func:RealFlagSet": true,
	"func:RegisterConnectionFlagsInto": true,
	"func:RegisterDNSFlag":             true, "func:RegisterDaemonFlags": true,
	"func:RegisterDemoFlags": true, "func:RegisterDemoFlagsExcept": true,
	"func:RegisterFlags": true, "func:RegisterFlagsExcept": true,
	"func:RegisterGIDPolicyFlag":     true,
	"func:RegisterSandboxAssetFlags": true,
	"func:RegisterSandboxGroupFlags": true,
	"func:RenderRootHelp":            true, "func:RequiredFlagNames": true,
	"func:ResolveConfig": true, "func:ResolveConfigFile": true,
	"func:ResolveConfigBody": true,
	"func:ResolveConfigWith": true, "func:RootFlagSet": true,
	"func:RootHelp": true, "func:RootHelpWithTable": true,
	"func:RunFlagSet": true, "func:RunUsage": true,
	"func:SetRootHelpTable":            true,
	"func:SystemdResolvedUpstreamPath": true,
	"func:SplitExecArgsWithFlags":      true, "func:SplitExecLine": true, "func:SplitNameArg": true,
	"func:SplitRootArgs": true, "func:SplitRootConfig": true,
	"func:TokenFileEnvName": true, "func:TokenFileFlagName": true,
	"func:UsageErr": true, "func:UsageError": true,
	"func:UsageText": true, "func:WantsHelp": true, "func:WriteJSON": true,
}

// TestOptionsPublicSurfaceIsExact pins the options root's exported surface: the
// non-seam production files declare exactly optionsPublicExports, and no stale
// entry remains.
func TestOptionsPublicSurfaceIsExact(t *testing.T) {
	optionsDir := optionsDirOf(t)
	files := parseProductionFiles(t, optionsDir)
	seen := map[string]bool{}
	for path, f := range files {
		if filepath.Dir(path) != optionsDir {
			continue
		}
		name, _ := filepath.Rel(optionsDir, path)
		for _, ed := range exportedDecls(f) {
			if !optionsPublicExports[ed.key()] {
				t.Errorf("%s declares exported %s %q, which is not in optionsPublicExports", name, ed.kind, ed.name)
				continue
			}
			seen[ed.key()] = true
		}
	}
	for key := range optionsPublicExports {
		if !seen[key] {
			t.Errorf("optionsPublicExports entry %q is stale: no production file in options declares it; remove it", key)
		}
	}
}
