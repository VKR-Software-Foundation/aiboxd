package tests

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestTesthelpIsImportedOnlyByTests pins that internal/adapters/inbound/cli/testhelp is the shared
// TEST seam: only _test.go files may import it, and it is actually imported so
// the walk cannot pass on an empty set.
func TestTesthelpIsImportedOnlyByTests(t *testing.T) {
	root := moduleRoot(t)
	const target = "aiboxd/internal/adapters/inbound/cli/testhelp"
	fset := token.NewFileSet()
	nonTest := 0
	testImporters := 0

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
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range f.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if p != target {
				continue
			}
			if strings.HasSuffix(path, "_test.go") {
				testImporters++
				continue
			}
			nonTest++
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s imports %q from a non-test file: internal/cli/testhelp is the shared TEST seam and only _test.go files may import it",
				rel, p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if nonTest != 0 {
		t.Fatalf("%d non-test file(s) import %q", nonTest, target)
	}
	if testImporters == 0 {
		t.Fatalf("no _test.go file imports %q: the walk would pass vacuously", target)
	}
}
