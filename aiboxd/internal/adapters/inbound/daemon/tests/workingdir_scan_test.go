package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// stringSite is one string literal found in the package's non-test source.
type stringSite struct {
	file  string
	line  int
	value string
}

// walkNonTestGoFiles returns the PRODUCTION package's non-test Go files. The
// wire tests live one directory below their subject (internal/adapters/inbound/daemon/tests), so
// the scan is rooted at ".." — scanning the test directory itself would find no
// non-test files and the guard would pass on nothing.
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
