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

const optionsImportPath = "aiboxd/internal/adapters/inbound/cli/options"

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

// optionsSeamMethods are the seam methods whose receiver is *options.Options
// (or options.Options).
var optionsSeamMethods = map[string]bool{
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
}

// vmidsSeamMethods are the seam methods whose receiver is options.VMIDs.
var vmidsSeamMethods = map[string]bool{
	"UID": true,
	"GID": true,
}

// seamFuncs is the set F: package-level helpers a test calls through the
// options import. SetTestAssetsDir and SetTestTokenPath are declared in
// options/methods.go (not the two seam files) but are called by tests.
var seamFuncs = map[string]bool{
	"RequireAsset":     true,
	"NewVMIDsFor":      true,
	"SetTestAssetsDir": true,
	"SetTestTokenPath": true,
}

// seamFileFuncs is the subset of F declared in the two seam declaration files
// test_construction.go and test_assertions.go. The remaining seamFuncs entries
// live in options/methods.go alongside the package's public API.
var seamFileFuncs = map[string]bool{
	"RequireAsset": true,
	"NewVMIDsFor":  true,
}

// deadSeamFuncs lists exported test seams that no test calls. SetTestAssetRoots
// is declared in options/methods.go with zero callers repo-wide; deleting it is
// a production change outside this guard's scope, so it is recorded here and
// reported as a defect. It is still checked for production callers, for
// presence, and for the absence of test callers so the exemption cannot rot.
var deadSeamFuncs = map[string]bool{
	"SetTestAssetRoots": true,
}

func isSeamName(name string) bool { return seamMethods[name] || seamFuncs[name] }

func isSeamFunc(name string) bool { return seamFuncs[name] || deadSeamFuncs[name] }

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

// seamFileNames is the set of exported names the two seam files may declare:
// every method in S plus the package-level seam funcs defined there.
func seamFileNames() []string {
	names := make([]string, 0, len(seamMethods)+len(seamFileFuncs))
	for n := range seamMethods {
		names = append(names, n)
	}
	for n := range seamFileFuncs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// tc classifies the types the seam resolver cares about. Pointer and value forms
// collapse to the same class because methods are callable on either.
type tc int

const (
	tcUnknown tc = iota
	tcOther
	tcOptions
	tcVMIDs
)

type pkgIndex struct {
	funcs        map[string][]tc
	methods      map[tc]map[string][]tc
	pkgVars      map[string]tc
	isOptionsDir bool
}

// optionsImportLocals returns the local names under which f imports the options
// package, and whether the file dot-imports it.
func optionsImportLocals(f *ast.File) (locals map[string]bool, dot bool) {
	locals = map[string]bool{}
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || p != optionsImportPath {
			continue
		}
		if spec.Name == nil {
			locals["options"] = true
			continue
		}
		switch spec.Name.Name {
		case ".":
			dot = true
		case "_":
			// Blank import: no name can be called.
		default:
			locals[spec.Name.Name] = true
		}
	}
	return locals, dot
}

// classifyType maps a type expression to a type class. optsLocals are the file's
// options import locals; inOptionsDir allows unqualified Options/VMIDs names.
func classifyType(expr ast.Expr, optsLocals map[string]bool, inOptionsDir bool, shadowed func(string) bool) tc {
	if expr == nil {
		return tcOther
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return classifyType(e.X, optsLocals, inOptionsDir, shadowed)
	case *ast.StarExpr:
		return classifyType(e.X, optsLocals, inOptionsDir, shadowed)
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok && optsLocals[id.Name] {
			if shadowed != nil && shadowed(id.Name) {
				return tcOther
			}
			switch e.Sel.Name {
			case "Options":
				return tcOptions
			case "VMIDs":
				return tcVMIDs
			}
		}
		return tcOther
	case *ast.Ident:
		if inOptionsDir {
			switch e.Name {
			case "Options":
				return tcOptions
			case "VMIDs":
				return tcVMIDs
			}
		}
		return tcOther
	default:
		return tcOther
	}
}

func resultClasses(fl *ast.FieldList, optsLocals map[string]bool, inOptionsDir bool, shadowed func(string) bool) []tc {
	if fl == nil {
		return nil
	}
	var out []tc
	for _, f := range fl.List {
		t := classifyType(f.Type, optsLocals, inOptionsDir, shadowed)
		n := len(f.Names)
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			out = append(out, t)
		}
	}
	return out
}

// inferTypePure infers a package-level variable's class from its initializer
// using the package's own funcs/methods. Unresolvable expressions are tcUnknown.
func inferTypePure(expr ast.Expr, idx pkgIndex, optsLocals map[string]bool, inOptionsDir bool) tc {
	for {
		if p, ok := expr.(*ast.ParenExpr); ok {
			expr = p.X
			continue
		}
		break
	}
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return inferTypePure(e.X, idx, optsLocals, inOptionsDir)
		}
	case *ast.CompositeLit:
		return classifyType(e.Type, optsLocals, inOptionsDir, nil)
	case *ast.Ident:
		if t, ok := idx.pkgVars[e.Name]; ok {
			return t
		}
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok && optsLocals[id.Name] {
			return tcOther
		}
		if t := inferTypePure(e.X, idx, optsLocals, inOptionsDir); t == tcOptions || t == tcVMIDs {
			if rs := idx.methods[t][e.Sel.Name]; len(rs) > 0 {
				return rs[0]
			}
		}
	case *ast.CallExpr:
		switch fun := e.Fun.(type) {
		case *ast.Ident:
			if rs := idx.funcs[fun.Name]; len(rs) > 0 {
				return rs[0]
			}
		case *ast.SelectorExpr:
			if t := inferTypePure(fun.X, idx, optsLocals, inOptionsDir); t == tcOptions || t == tcVMIDs {
				if rs := idx.methods[t][fun.Sel.Name]; len(rs) > 0 {
					return rs[0]
				}
			}
		}
	}
	return tcUnknown
}

func buildPkgIndex(dir string, includeTests bool) pkgIndex {
	idx := pkgIndex{
		funcs:        map[string][]tc{},
		methods:      map[tc]map[string][]tc{},
		pkgVars:      map[string]tc{},
		isOptionsDir: filepath.Base(dir) == "options",
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return idx
	}
	var files []*ast.File
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		if !includeTests && strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, 0)
		if err != nil {
			continue
		}
		files = append(files, f)
	}
	// Functions and methods first, so package variables can be inferred from them.
	for _, f := range files {
		locals, _ := optionsImportLocals(f)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			results := resultClasses(fn.Type.Results, locals, idx.isOptionsDir, nil)
			if fn.Recv == nil {
				idx.funcs[fn.Name.Name] = results
				continue
			}
			if len(fn.Recv.List) == 0 {
				continue
			}
			recv := classifyType(fn.Recv.List[0].Type, locals, idx.isOptionsDir, nil)
			m := idx.methods[recv]
			if m == nil {
				m = map[string][]tc{}
				idx.methods[recv] = m
			}
			m[fn.Name.Name] = results
		}
	}
	for _, f := range files {
		locals, _ := optionsImportLocals(f)
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || (gd.Tok != token.VAR && gd.Tok != token.CONST) {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				t := tcUnknown
				if vs.Type != nil {
					t = classifyType(vs.Type, locals, idx.isOptionsDir, nil)
				} else if len(vs.Values) == 1 {
					t = inferTypePure(vs.Values[0], idx, locals, idx.isOptionsDir)
				}
				for _, n := range vs.Names {
					if n.Name != "_" {
						idx.pkgVars[n.Name] = t
					}
				}
			}
		}
	}
	return idx
}

type binding struct {
	tc     tc
	shadow bool
}

type resolver struct {
	optsLocals   map[string]bool
	inOptionsDir bool
	local        pkgIndex
	optionsPkg   pkgIndex
	scopes       []map[string]binding
	onSeam       func(name string, pos token.Pos)
}

func newResolver(optsLocals map[string]bool, inOptionsDir bool, local, optionsPkg pkgIndex, onSeam func(string, token.Pos)) *resolver {
	return &resolver{
		optsLocals:   optsLocals,
		inOptionsDir: inOptionsDir,
		local:        local,
		optionsPkg:   optionsPkg,
		onSeam:       onSeam,
	}
}

func (r *resolver) push() { r.scopes = append(r.scopes, map[string]binding{}) }
func (r *resolver) pop()  { r.scopes = r.scopes[:len(r.scopes)-1] }

func (r *resolver) bindLocal(name string, t tc) {
	if name == "" || name == "_" {
		return
	}
	if len(r.scopes) == 0 {
		r.push()
		defer r.pop()
	}
	r.scopes[len(r.scopes)-1][name] = binding{tc: t, shadow: true}
}

func (r *resolver) lookupLocal(name string) (binding, bool) {
	for i := len(r.scopes) - 1; i >= 0; i-- {
		if b, ok := r.scopes[i][name]; ok {
			return b, true
		}
	}
	return binding{}, false
}

func (r *resolver) isLocalShadowed(name string) bool {
	_, ok := r.lookupLocal(name)
	return ok
}

func (r *resolver) isPackageLocal(name string) bool {
	return r.optsLocals[name] && !r.isLocalShadowed(name)
}

func (r *resolver) assign(name string, t tc, define bool) {
	if name == "" || name == "_" {
		return
	}
	if len(r.scopes) == 0 {
		r.push()
		defer r.pop()
	}
	if define {
		cur := r.scopes[len(r.scopes)-1]
		if b, ok := cur[name]; ok {
			b.tc = t
			cur[name] = b
		} else {
			cur[name] = binding{tc: t, shadow: true}
		}
		return
	}
	for i := len(r.scopes) - 1; i >= 0; i-- {
		if b, ok := r.scopes[i][name]; ok {
			b.tc = t
			r.scopes[i][name] = b
			return
		}
	}
	r.scopes[len(r.scopes)-1][name] = binding{tc: t, shadow: true}
}

func (r *resolver) classifyType(expr ast.Expr) tc {
	return classifyType(expr, r.optsLocals, r.inOptionsDir, r.isLocalShadowed)
}

func (r *resolver) resultClasses(fl *ast.FieldList) []tc {
	return resultClasses(fl, r.optsLocals, r.inOptionsDir, r.isLocalShadowed)
}

func (r *resolver) bindFieldList(fl *ast.FieldList) {
	if fl == nil {
		return
	}
	for _, f := range fl.List {
		t := r.classifyType(f.Type)
		for _, n := range f.Names {
			r.bindLocal(n.Name, t)
		}
	}
}

func (r *resolver) walkFile(f *ast.File) {
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			r.walkFuncDecl(d)
		case *ast.GenDecl:
			if d.Tok != token.VAR && d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, v := range vs.Values {
					r.walkExpr(v)
				}
			}
		}
	}
}

func (r *resolver) walkFuncDecl(d *ast.FuncDecl) {
	r.push()
	if d.Recv != nil {
		r.bindFieldList(d.Recv)
	}
	r.bindFieldList(d.Type.Params)
	r.bindFieldList(d.Type.Results)
	if d.Body != nil {
		r.walkBlock(d.Body)
	}
	r.pop()
}

func (r *resolver) walkFuncLit(lit *ast.FuncLit) {
	r.push()
	r.bindFieldList(lit.Type.Params)
	r.bindFieldList(lit.Type.Results)
	if lit.Body != nil {
		r.walkBlock(lit.Body)
	}
	r.pop()
}

func (r *resolver) walkBlock(b *ast.BlockStmt) {
	if b == nil {
		return
	}
	r.push()
	for _, s := range b.List {
		r.walkStmt(s)
	}
	r.pop()
}

func (r *resolver) walkStmt(s ast.Stmt) {
	if s == nil {
		return
	}
	switch x := s.(type) {
	case *ast.BlockStmt:
		r.walkBlock(x)
	case *ast.DeclStmt:
		r.walkDeclStmt(x)
	case *ast.AssignStmt:
		r.walkAssign(x)
	case *ast.ExprStmt:
		r.walkExpr(x.X)
	case *ast.ReturnStmt:
		for _, e := range x.Results {
			r.walkExpr(e)
		}
	case *ast.DeferStmt:
		r.walkExpr(x.Call)
	case *ast.GoStmt:
		r.walkExpr(x.Call)
	case *ast.IfStmt:
		r.push()
		if x.Init != nil {
			r.walkStmt(x.Init)
		}
		r.walkExpr(x.Cond)
		r.walkBlock(x.Body)
		if x.Else != nil {
			r.walkStmt(x.Else)
		}
		r.pop()
	case *ast.ForStmt:
		r.push()
		if x.Init != nil {
			r.walkStmt(x.Init)
		}
		if x.Cond != nil {
			r.walkExpr(x.Cond)
		}
		if x.Post != nil {
			r.walkStmt(x.Post)
		}
		r.walkBlock(x.Body)
		r.pop()
	case *ast.RangeStmt:
		r.push()
		r.walkExpr(x.X)
		define := x.Tok == token.DEFINE
		if id, ok := x.Key.(*ast.Ident); ok {
			r.assign(id.Name, tcUnknown, define)
		}
		if id, ok := x.Value.(*ast.Ident); ok {
			r.assign(id.Name, tcUnknown, define)
		}
		r.walkBlock(x.Body)
		r.pop()
	case *ast.SwitchStmt:
		r.push()
		if x.Init != nil {
			r.walkStmt(x.Init)
		}
		if x.Tag != nil {
			r.walkExpr(x.Tag)
		}
		r.walkBlock(x.Body)
		r.pop()
	case *ast.TypeSwitchStmt:
		r.push()
		if x.Init != nil {
			r.walkStmt(x.Init)
		}
		if x.Assign != nil {
			r.walkStmt(x.Assign)
		}
		r.walkBlock(x.Body)
		r.pop()
	case *ast.SelectStmt:
		r.walkBlock(x.Body)
	case *ast.CaseClause:
		r.push()
		for _, e := range x.List {
			r.walkExpr(e)
		}
		for _, st := range x.Body {
			r.walkStmt(st)
		}
		r.pop()
	case *ast.CommClause:
		r.push()
		if x.Comm != nil {
			r.walkStmt(x.Comm)
		}
		for _, st := range x.Body {
			r.walkStmt(st)
		}
		r.pop()
	case *ast.LabeledStmt:
		r.walkStmt(x.Stmt)
	case *ast.SendStmt:
		r.walkExpr(x.Chan)
		r.walkExpr(x.Value)
	case *ast.IncDecStmt:
		r.walkExpr(x.X)
	case *ast.BranchStmt, *ast.EmptyStmt:
	}
}

func (r *resolver) walkDeclStmt(d *ast.DeclStmt) {
	gd, ok := d.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	if gd.Tok == token.CONST {
		for _, spec := range gd.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok {
				for _, v := range vs.Values {
					r.walkExpr(v)
				}
			}
		}
		return
	}
	if gd.Tok != token.VAR {
		return
	}
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		r.walkVarSpec(vs)
	}
}

func (r *resolver) walkVarSpec(vs *ast.ValueSpec) {
	var singleResults []tc
	var valueTypes []tc
	if len(vs.Values) == 1 && len(vs.Names) > 1 {
		singleResults = r.walkExprResults(vs.Values[0])
	} else {
		valueTypes = make([]tc, len(vs.Values))
		for i, v := range vs.Values {
			valueTypes[i] = r.walkExpr(v)
		}
	}
	if vs.Type != nil {
		t := r.classifyType(vs.Type)
		for _, n := range vs.Names {
			r.bindLocal(n.Name, t)
		}
		return
	}
	if len(vs.Names) == len(vs.Values) {
		for i, n := range vs.Names {
			r.bindLocal(n.Name, valueTypes[i])
		}
		return
	}
	if len(vs.Values) == 1 && len(singleResults) == len(vs.Names) {
		for i, n := range vs.Names {
			r.bindLocal(n.Name, singleResults[i])
		}
	}
}

func (r *resolver) walkAssign(s *ast.AssignStmt) {
	define := s.Tok == token.DEFINE
	if len(s.Lhs) > 1 && len(s.Rhs) == 1 {
		results := r.walkExprResults(s.Rhs[0])
		if len(results) == len(s.Lhs) {
			for i, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					r.assign(id.Name, results[i], define)
				} else {
					r.walkExpr(lhs)
				}
			}
			return
		}
		for _, lhs := range s.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				r.assign(id.Name, tcUnknown, define)
			} else {
				r.walkExpr(lhs)
			}
		}
		return
	}
	rhsTypes := make([]tc, len(s.Rhs))
	for i, rhs := range s.Rhs {
		rhsTypes[i] = r.walkExpr(rhs)
	}
	if len(s.Lhs) == len(s.Rhs) {
		for i, lhs := range s.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				r.assign(id.Name, rhsTypes[i], define)
			} else {
				r.walkExpr(lhs)
			}
		}
		return
	}
	for _, lhs := range s.Lhs {
		if id, ok := lhs.(*ast.Ident); ok {
			r.assign(id.Name, tcUnknown, define)
		} else {
			r.walkExpr(lhs)
		}
	}
}

func unwrapParen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

func (r *resolver) walkExprResults(e ast.Expr) []tc {
	if call, ok := unwrapParen(e).(*ast.CallExpr); ok {
		return r.walkCall(call)
	}
	return []tc{r.walkExpr(e)}
}

func (r *resolver) walkCall(call *ast.CallExpr) []tc {
	var results []tc
	var seam string
	switch fun := unwrapParen(call.Fun).(type) {
	case *ast.SelectorExpr:
		if id, ok := fun.X.(*ast.Ident); ok && r.isPackageLocal(id.Name) {
			name := fun.Sel.Name
			results = r.optionsPkg.funcs[name]
			if isSeamFunc(name) {
				seam = name
			}
		} else {
			xt := r.walkExpr(fun.X)
			name := fun.Sel.Name
			switch xt {
			case tcOptions:
				results = r.optionsPkg.methods[tcOptions][name]
				if optionsSeamMethods[name] {
					seam = name
				}
			case tcVMIDs:
				results = r.optionsPkg.methods[tcVMIDs][name]
				if vmidsSeamMethods[name] {
					seam = name
				}
			}
		}
	case *ast.Ident:
		name := fun.Name
		if r.inOptionsDir {
			results = r.optionsPkg.funcs[name]
			if isSeamFunc(name) {
				seam = name
			}
		} else {
			results = r.local.funcs[name]
		}
	case *ast.FuncLit:
		results = r.resultClasses(fun.Type.Results)
		r.walkFuncLit(fun)
	default:
		r.walkExpr(call.Fun)
	}
	if seam != "" && r.onSeam != nil {
		r.onSeam(seam, call.Pos())
	}
	for _, arg := range call.Args {
		r.walkExpr(arg)
	}
	return results
}

func (r *resolver) walkExpr(e ast.Expr) tc {
	if e == nil {
		return tcUnknown
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return r.walkExpr(x.X)
	case *ast.StarExpr:
		return r.walkExpr(x.X)
	case *ast.UnaryExpr:
		t := r.walkExpr(x.X)
		if x.Op == token.AND {
			return t
		}
		return tcUnknown
	case *ast.BinaryExpr:
		r.walkExpr(x.X)
		r.walkExpr(x.Y)
		return tcUnknown
	case *ast.CallExpr:
		results := r.walkCall(x)
		if len(results) > 0 {
			return results[0]
		}
		return tcUnknown
	case *ast.Ident:
		if b, ok := r.lookupLocal(x.Name); ok {
			return b.tc
		}
		if r.optsLocals[x.Name] {
			return tcUnknown
		}
		if t, ok := r.local.pkgVars[x.Name]; ok {
			return t
		}
		return tcUnknown
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && r.isPackageLocal(id.Name) {
			return tcOther
		}
		r.walkExpr(x.X)
		return tcUnknown
	case *ast.CompositeLit:
		t := r.classifyType(x.Type)
		for _, elt := range x.Elts {
			r.walkExpr(elt)
		}
		return t
	case *ast.IndexExpr:
		r.walkExpr(x.X)
		r.walkExpr(x.Index)
		return tcUnknown
	case *ast.IndexListExpr:
		r.walkExpr(x.X)
		for _, idx := range x.Indices {
			r.walkExpr(idx)
		}
		return tcUnknown
	case *ast.SliceExpr:
		r.walkExpr(x.X)
		r.walkExpr(x.Low)
		r.walkExpr(x.High)
		r.walkExpr(x.Max)
		return tcUnknown
	case *ast.TypeAssertExpr:
		r.walkExpr(x.X)
		return tcUnknown
	case *ast.KeyValueExpr:
		r.walkExpr(x.Key)
		r.walkExpr(x.Value)
		return tcUnknown
	case *ast.FuncLit:
		r.walkFuncLit(x)
		return tcUnknown
	case *ast.ArrayType:
		r.walkExpr(x.Len)
		return tcUnknown
	case *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType,
		*ast.StructType, *ast.Ellipsis, *ast.BasicLit:
		return tcUnknown
	default:
		return tcUnknown
	}
}

// TestOptionsTestSeamsAreCalledOnlyByTests guards that the options test seam is
// production-dead: no non-test file outside the two seam declaration files may
// call a name in S∪F or a documented dead seam.
//
// Calls are resolved through the options package's own declarations and each
// file's import binding/scope, so a same-named method on an unrelated type is
// not a seam call.
//
// SCOPE LIMIT: only *ast.CallExpr nodes are matched. Function values taken
// without calling them (for example `f := o.SetBackend`), interface dispatch,
// and cross-package wrappers returning an Options are not tracked; no production
// hit of any of these forms exists today. Selector chains through a struct
// field typed *options.Options (for example `inv.opts.SetBackend()`, as in
// sandboxverbs/sandbox_invocation.go:27, statuscmd/status_report.go:24, and
// daemonrun/cli_daemon.go:164) are classified tcUnknown and not tracked; no
// current production hit exists.
func TestOptionsTestSeamsAreCalledOnlyByTests(t *testing.T) {
	root := moduleRoot(t)
	optionsDir := filepath.Join(root, "internal", "adapters", "inbound", "cli", "options")
	skip := map[string]bool{
		filepath.Join(optionsDir, "test_construction.go"): true,
		filepath.Join(optionsDir, "test_assertions.go"):   true,
	}
	optionsPkg := buildPkgIndex(optionsDir, false)
	dirIndexes := map[string]pkgIndex{}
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
		rel, _ := filepath.Rel(root, path)
		locals, dot := optionsImportLocals(f)
		if dot {
			t.Errorf("%s dot-imports options; a named import is required so seam calls are trackable", rel)
			return nil
		}
		if inOptionsDir {
			scannedOptions++
		} else {
			scannedImporters++
		}
		dir := filepath.Dir(path)
		local, ok := dirIndexes[dir]
		if !ok {
			local = buildPkgIndex(dir, false)
			dirIndexes[dir] = local
		}
		r := newResolver(locals, inOptionsDir, local, optionsPkg, func(name string, pos token.Pos) {
			t.Errorf("%s:%d calls options test seam %q from a non-test file; production code must not use the test seam",
				rel, fset.Position(pos).Line, name)
		})
		r.walkFile(f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if scannedOptions == 0 {
		t.Fatal("scanned no non-seam production file in internal/adapters/inbound/cli/options: the walk would pass vacuously")
	}
	if scannedImporters == 0 {
		t.Fatal("scanned no non-test file importing internal/adapters/inbound/cli/options: the walk would pass vacuously")
	}
}

// TestOptionsTestSeamsHaveTestCallers requires every name in S∪F to be called
// from at least one _test.go under internal/adapters/inbound/cli, so an unused seam
// entry is a named failure rather than silent dead surface.
func TestOptionsTestSeamsHaveTestCallers(t *testing.T) {
	root := moduleRoot(t)
	cliDir := filepath.Join(root, "internal", "adapters", "inbound", "cli")
	optionsDir := filepath.Join(cliDir, "options")
	optionsPkg := buildPkgIndex(optionsDir, false)
	dirIndexes := map[string]pkgIndex{}
	fset := token.NewFileSet()
	counts := map[string]int{}
	for _, name := range seamAllNames() {
		counts[name] = 0
	}
	for name := range deadSeamFuncs {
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
		rel, _ := filepath.Rel(root, path)
		locals, dot := optionsImportLocals(f)
		if dot {
			t.Errorf("%s dot-imports options; a named import is required so seam calls are trackable", rel)
			return nil
		}
		dir := filepath.Dir(path)
		local, ok := dirIndexes[dir]
		if !ok {
			local = buildPkgIndex(dir, true)
			dirIndexes[dir] = local
		}
		r := newResolver(locals, inOptionsDir, local, optionsPkg, func(name string, _ token.Pos) {
			counts[name]++
		})
		r.walkFile(f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", cliDir, err)
	}
	for _, name := range seamAllNames() {
		if counts[name] < 1 {
			t.Errorf("options test seam %q has no _test.go caller under internal/adapters/inbound/cli: an unused seam entry is dead and must be deleted", name)
		}
	}
	for name := range deadSeamFuncs {
		if counts[name] > 0 {
			t.Errorf("options test seam %q is listed in deadSeamFuncs but has %d _test.go caller(s); move it to seamFuncs", name, counts[name])
		}
	}
}

// TestOptionsTestSeamsAreDeclaredExactly pins the seam's surface: the exported
// functions in the two seam files are exactly S∪seamFileFuncs, no exported
// types are declared, AssetInputs returns the unexported []assetInput, and
// every exported test-seam declaration anywhere in the options package —
// including options/methods.go, which also carries the package's public API —
// is accounted for in S∪F or the documented dead-seam list.
func TestOptionsTestSeamsAreDeclaredExactly(t *testing.T) {
	root := moduleRoot(t)
	optionsDir := filepath.Join(root, "internal", "adapters", "inbound", "cli", "options")
	fset := token.NewFileSet()
	gotFuncs := map[string]bool{}

	for _, name := range []string{"test_construction.go", "test_assertions.go"} {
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

	want := seamFileNames()
	for _, name := range want {
		if !gotFuncs[name] {
			t.Errorf("options test seam %q is missing from the declaration files", name)
		}
	}
	for name := range gotFuncs {
		if !seamMethods[name] && !seamFileFuncs[name] {
			t.Errorf("exported function %q is not in the documented seam-file surface S∪seamFileFuncs", name)
		}
	}

	entries, err := os.ReadDir(optionsDir)
	if err != nil {
		t.Fatalf("read %s: %v", optionsDir, err)
	}
	seamFiles := map[string]bool{
		"test_construction.go": true,
		"test_assertions.go":   true,
	}
	declaredTestSeams := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(optionsDir, name)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !fd.Name.IsExported() {
				continue
			}
			seamName := fd.Name.Name
			if !strings.HasPrefix(seamName, "SetTest") {
				continue
			}
			declaredTestSeams[seamName] = name
			if !isSeamFunc(seamName) {
				t.Errorf("%s declares exported test seam %q, which is not declared in seamFuncs or deadSeamFuncs",
					name, seamName)
			}
		}
	}
	for name := range seamFuncs {
		file, ok := declaredTestSeams[name]
		if seamFileFuncs[name] {
			continue
		}
		if !ok {
			t.Errorf("seamFuncs names %q, but no non-seam production file in options declares it", name)
			continue
		}
		if seamFiles[file] {
			t.Errorf("seamFuncs entry %q is declared in seam file %s; add it to seamFileFuncs", name, file)
		}
	}
	for name := range deadSeamFuncs {
		if seamFuncs[name] {
			t.Errorf("deadSeamFuncs entry %q is also in seamFuncs; keep exactly one classification", name)
		}
		if _, ok := declaredTestSeams[name]; !ok {
			t.Errorf("deadSeamFuncs names %q, but no production file in options declares it; remove the stale exemption", name)
		}
	}
}
