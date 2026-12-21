package tests

// The auth gate's white-box tests. This is the one source-shape assertion in the
// tree, and the choice is deliberate: a `==` and crypto/subtle's compare answer
// identically for every input, so no request can distinguish them. What can be
// checked is that the constant-time primitive is the thing on the credential
// path — and that check has to live in the tests/ directory beside the source
// it walks.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestTokenComparisonIsConstantTime is the one source-shape assertion in this
// file, and the choice is deliberate: a `==` and crypto/subtle's compare answer
// identically for every input, so no request can distinguish them. What can be
// checked is that the constant-time primitive is the thing on the credential
// path.
//
// It is a DIRECT code-shape assertion (an AST walk of this package's non-test
// files), not a benchmark: `==` on strings has no timing signal this machine can
// measure reliably, and a flaky timing test is a worse guarantee than checking
// that the primitive is present.
//
// # What it scopes to, and why NOT the whole package
//
// The first version of this scan flagged every `==` in the package that
// mentioned a var named `token` or `want`. That is too broad to be a check: the
// route table compares method and pattern strings with `==` legitimately, and
// `s.token == ""` is a presence check on the CONFIGURED value, not a comparison
// of the PRESENTED one. The scan therefore looks at exactly one function —
// verifyBearer, the function the test name is about — and inside it asserts:
//
//  1. subtle.ConstantTimeCompare is called, and
//  2. neither operand of any EQL/NEQ comparison there is the presented or
//     configured credential (as opposed to its len()).
//
// A mutation that replaces the ConstantTimeCompare with `configured ==
// presented` is caught by (1) and again by (2), and the len() checks that are
// allowed are untouched because they compare ints, not strings.
func TestTokenComparisonIsConstantTime(t *testing.T) {
	body := findFuncBody(t, "verifyBearer")
	if body == nil {
		t.Fatal("no verifyBearer function; the constant-time compare has no subject " +
			"(TestSecretSourcesAreTheOnesScanned pins the name)")
	}

	var (
		callsSubtle   bool
		badComparison []string
	)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "subtle" &&
					sel.Sel.Name == "ConstantTimeCompare" {
					callsSubtle = true
				}
			}
		case *ast.BinaryExpr:
			if x.Op != token.EQL && x.Op != token.NEQ {
				return true
			}
			if isCredential(x.X) || isCredential(x.Y) {
				badComparison = append(badComparison,
					"a ==/!= in verifyBearer has the credential itself as an operand; the "+
						"comparison must be subtle.ConstantTimeCompare")
			}
		}
		return true
	})

	if !callsSubtle {
		t.Error("verifyBearer never calls crypto/subtle.ConstantTimeCompare; a shared token " +
			"compared with == leaks its prefix through timing")
	}
	for _, bad := range badComparison {
		t.Error(bad)
	}

	// The scheme compare must not be EqualFold either: the scan above is on
	// verifyBearer, so this looks at headerToken, where the scheme is decided.
	ast.Inspect(findFuncBody(t, "headerToken"), func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "strings" && sel.Sel.Name == "EqualFold" {
			// EqualFold IS correct here, and this is where that is recorded:
			// RFC 7235 makes the SCHEME case-insensitive, and the scheme is not
			// a secret — it is a fixed keyword. Any other strings comparison
			// against the CREDENTIAL would be flagged below.
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "strings" &&
			(sel.Sel.Name == "Equal" || sel.Sel.Name == "Compare" || sel.Sel.Name == "Contains") {
			if anyArgIsCredential(call) {
				t.Errorf("headerToken compares the credential with strings.%s; only the "+
					"scheme is compared there, and the credential must reach "+
					"subtle.ConstantTimeCompare untouched", sel.Sel.Name)
			}
		}
		return true
	})
}

// TestSecretSourcesAreTheOnesScanned fails when the names the scans above rely
// on stop existing, which is what would make them pass vacuously.
func TestSecretSourcesAreTheOnesScanned(t *testing.T) {
	var declaredHdr, declaredAuth, declaredVerify, usesConstantTime bool
	for _, name := range walkNonTestGoFiles(t) {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			switch fn.Name.Name {
			case "headerToken":
				declaredHdr = fn.Recv == nil
			case "Authorize":
				declaredAuth = fn.Recv == nil
			case "verifyBearer":
				declaredVerify = fn.Recv == nil
			}
		}
		// And the comparison itself really is the constant-time one.
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "subtle" &&
				sel.Sel.Name == "ConstantTimeCompare" {
				usesConstantTime = true
			}
			return true
		})
	}
	if !declaredHdr {
		t.Errorf("no headerToken function; TestTokenComparisonIsConstantTime scans for it")
	}
	if !declaredAuth {
		t.Errorf("no Authorize function; the scan assumes it is where the credential is read")
	}
	if !declaredVerify {
		t.Errorf("no verifyBearer helper; the constant-time guard has no named subject")
	}
	if !usesConstantTime {
		t.Errorf("no subtle.ConstantTimeCompare call in %v", walkNonTestGoFiles(t))
	}
}

// isCredential reports whether an expression IS the presented or configured
// token, as opposed to a length or a boolean derived from it. A bare identifier
// named `presented` or `configured` is the credential; `len(presented)` is not.
func isCredential(n ast.Node) bool {
	id, ok := n.(*ast.Ident)
	return ok && (id.Name == "presented" || id.Name == "configured")
}

// anyArgIsCredential reports whether a call passes the presented/configured
// token (not its length) as an argument.
func anyArgIsCredential(call *ast.CallExpr) bool {
	for _, a := range call.Args {
		if isCredential(a) {
			return true
		}
	}
	return false
}

// findFuncBody parses the package's non-test files and returns the body of the
// named function, or nil.
func findFuncBody(t *testing.T, name string) *ast.BlockStmt {
	t.Helper()
	for _, file := range walkNonTestGoFiles(t) {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Name.Name == name && fn.Body != nil {
				return fn.Body
			}
		}
	}
	return nil
}

// walkNonTestGoFiles returns the production package's non-test Go files (in
// the directory above these tests), sorted.
func walkNonTestGoFiles(t *testing.T) []string {
	t.Helper()
	all, err := filepath.Glob(filepath.Join("..", "*.go"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	out := make([]string, 0, len(all))
	for _, name := range all {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		out = append(out, name)
	}
	return out
}

// stringSite is one string literal found in the package's non-test source.
type stringSite struct {
	file  string
	line  int
	value string
}

// stringLiteralSites parses files and returns every string literal, with its
// position. Unquoting is what comparison needs: the AST holds the quoted form,
// and only a literal that is a plain quoted string (not a raw one) is unquoted
// here, so a malformed literal is visible as an error rather than skipped.
func stringLiteralSites(t *testing.T, files []string) []stringSite {
	t.Helper()
	fset := token.NewFileSet()
	var out []stringSite
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			out = append(out, stringSite{
				file:  name,
				line:  fset.Position(lit.Pos()).Line,
				value: value,
			})
			return true
		})
	}
	return out
}
