package tests

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// oldImportPrefix is the module path this tree used before the rename to
// aiboxd. No Go file may import it: go.mod declares `module aiboxd`, so a
// surviving "sandboxd/..." import would not compile — but a REFACTORING that
// leaves one in a build-tagged file, or a stray copy pasted back in, is exactly
// the kind of thing a green `go build ./...` on one GOOS can miss.
const oldImportPrefix = "sandboxd/"

// TestNoGoFileImportsTheOldModulePath walks this module and fails on the first
// .go file whose import block still names the old module path.
//
// The walk is derived from the tree, not from a fixed list, so a NEW file is
// covered the moment it lands. Test files are included on purpose: a
// _test.go that imports the old path fails the same build.
//
// MUTATION: add an import of "sandboxd/internal/domain" to any .go file here →
// red, naming that file and line.
func TestNoGoFileImportsTheOldModulePath(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}

	scanned := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++

		// An import spec is a quoted string on its own inside an import block,
		// or a quoted string after `import `. Matching the quoted form with a
		// leading quote avoids a false hit on prose in a comment.
		for i, line := range strings.Split(string(src), "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, `"`+oldImportPrefix) &&
				!strings.Contains(trimmed, `"`+oldImportPrefix) {
				continue
			}
			// Only an import line counts: a comment that mentions the old path
			// is documentation, not a link in the binary.
			if !strings.HasPrefix(trimmed, `"`) &&
				!strings.HasPrefix(trimmed, `_ "`) &&
				!strings.HasPrefix(trimmed, `. "`) &&
				!strings.HasPrefix(trimmed, "import ") {
				continue
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				rel = path
			}
			t.Errorf("%s:%d imports the old module path %q: go.mod declares `module aiboxd`, "+
				"so this file cannot resolve it", rel, i+1, oldImportPrefix)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if scanned == 0 {
		t.Fatal("no .go files found under the module root; the guard would pass on nothing")
	}
}

// moduleRoot is the aiboxd module's directory, resolved from THIS SOURCE FILE
// rather than from the working directory: TestMain moves the test binary into a
// throwaway directory, so a relative walk would find nothing.
func moduleRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fs.ErrNotExist
	}
	// .../aiboxd/internal/adapters/outbound/host/assets/tests/rename_guard_test.go -> .../aiboxd/
	return filepath.Abs(filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..", ".."))
}
