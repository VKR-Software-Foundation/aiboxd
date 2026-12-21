package tests

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This is the repo-wide layout guard for CONSTRAINTS.md §7 and the convention
// in 06-convention.md: thin slice roots, black-box tests in tests/, no generic
// bucket file names, and no subpackage importing its slice root.

type dirInfo struct {
	rel           string
	goFiles       []string
	prodFiles     []string
	testFiles     []string
	prodLines     int
	prodFileLines map[string]int
	isTestOnly    bool
	isProd        bool
}

type scanResult struct {
	moduleRoot string
	dirs       map[string]*dirInfo
}

// Closed leaf exemptions from 06-convention.md §4: genuine production leaves
// exempt from R1 (thin root) only; they still obey R2/R3 and the 350-line
// per-file cap. Every entry must be a slice root that exceeds the thin-root
// cap (TestSliceRootsStayThin enforces both).
var thinRootLeafExemptions = map[string]bool{
	"internal/shared/kernel":            true,
	"internal/shared/config":            true,
	"internal/domain/guestfs":           true,
	"internal/adapters/outbound/client": true,
	// Production in-memory backend / genuine leaf (9 files, ~1284 lines):
	// exempt from the R1 thin-root cap; R2/R3 still enforced.
	"internal/adapters/outbound/fake": true,
	"internal/tools/resumespike":      true,
}

// Closed LEGACY exemption list: the one remaining slice root
// (internal/adapters/inbound/daemon) still exceeds the thin-root cap and is
// pending a future production split. Root-test and banned-name legacy lists
// were emptied in Wave C; this is the only remaining legacy exemption. The
// list is closed and must only shrink.
var thinRootLegacyExemptions = map[string]bool{
	"internal/adapters/inbound/daemon": true,
}

// Closed LEGACY exemption list: production directories that still contain
// root *_test.go files. Emptied in Wave C1b (07-priority-waves.md) and must
// stay empty; the stale-entry check below remains in place for future entries.
// Non-vacuity of the guard as a whole is enforced by TestLayoutGuardInspectedSlices,
// which asserts the inspected slice count.
var legacyRootTestDirs = map[string]bool{}

// Closed LEGACY exemption list: files with banned generic basenames (R2).
// Emptied in Wave C2 (07-priority-waves.md) and must stay empty; the
// stale-entry check below remains in place for future entries.
var legacyBannedNames = map[string]bool{}

// Closed content-named exceptions: files documented as content-named and
// allowed in 05-repo-wide-audit.md §1 even though their basename matches a
// literal R2 suffix pattern.
var contentNamedExceptions = map[string]bool{
	"internal/adapters/outbound/runtime/kata/payload/payload_guest_paths.go": true,
}

var bannedExactBasenames = map[string]bool{
	"support.go":        true,
	"support_shared.go": true,
	"helpers.go":        true,
	"common.go":         true,
	"util.go":           true,
	"shared.go":         true,
	"misc.go":           true,
	"other.go":          true,
	"miscellaneous.go":  true,
	"types.go":          true,
	"for_tests.go":      true,
	"assertions.go":     true,
}

var bannedSuffixBasenames = []string{
	"_support.go",
	"_shared.go",
	"_helpers.go",
	"_util.go",
	"_bodies.go",
	"_paths.go",
}

// isBannedBasename implements R2 from 06-convention.md: generic bucket names
// anywhere under internal/ and cmd/, excluding generated *.pb.go, doc.go,
// errors.go, dispatch.go/exports.go (exempt at any depth; real files live in
// cli/daemonverbs), and *_test.go helpers.
func isBannedBasename(name string) bool {
	if strings.HasSuffix(name, "_test.go") {
		return false
	}
	if strings.HasSuffix(name, ".pb.go") {
		return false
	}
	switch name {
	case "doc.go", "errors.go", "dispatch.go", "exports.go":
		return false
	}
	if bannedExactBasenames[name] {
		return true
	}
	for _, suffix := range bannedSuffixBasenames {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// isTestOnlyPath reports whether rel is a tests/ or testkit/ tree: test-only
// support code, not a production slice.
func isTestOnlyPath(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if seg == "tests" || seg == "testkit" {
			return true
		}
	}
	return false
}

// importsTestOnlyPath reports whether an import path has a tests or testkit
// path segment: both trees are test-only fixtures and must never be reachable
// from a production file, whichever slice they sit under.
func importsTestOnlyPath(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "tests" || seg == "testkit" {
			return true
		}
	}
	return false
}

// isSliceRoot reports whether rel is a production directory whose parent
// contains no production .go files (a slice root, not a subpackage).
func isSliceRoot(rel string, dirs map[string]*dirInfo) bool {
	d := dirs[rel]
	if d == nil || !d.isProd {
		return false
	}
	parent := filepath.ToSlash(filepath.Dir(rel))
	p := dirs[parent]
	return p == nil || !p.isProd
}

// scanModule walks every Go file under internal/ and cmd/ so the layout rules
// cover both the library slices and the command entry points.
func scanModule(t *testing.T) *scanResult {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	moduleRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))

	res := &scanResult{moduleRoot: moduleRoot, dirs: map[string]*dirInfo{}}
	for _, tree := range []string{"internal", "cmd"} {
		treeRoot := filepath.Join(moduleRoot, tree)
		err := filepath.WalkDir(treeRoot, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			relDir, err := filepath.Rel(moduleRoot, filepath.Dir(path))
			if err != nil {
				return err
			}
			relDir = filepath.ToSlash(relDir)
			info := res.dirs[relDir]
			if info == nil {
				info = &dirInfo{rel: relDir, prodFileLines: map[string]int{}}
				res.dirs[relDir] = info
			}
			info.goFiles = append(info.goFiles, d.Name())
			if strings.HasSuffix(d.Name(), "_test.go") {
				info.testFiles = append(info.testFiles, d.Name())
				return nil
			}
			info.prodFiles = append(info.prodFiles, d.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lines := bytes.Count(data, []byte{'\n'})
			if len(data) > 0 && data[len(data)-1] != '\n' {
				lines++
			}
			info.prodLines += lines
			info.prodFileLines[d.Name()] = lines
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", treeRoot, err)
		}
	}
	for _, info := range res.dirs {
		sort.Strings(info.goFiles)
		sort.Strings(info.prodFiles)
		sort.Strings(info.testFiles)
		info.isTestOnly = isTestOnlyPath(info.rel) || len(info.prodFiles) == 0
		info.isProd = len(info.prodFiles) > 0 && !info.isTestOnly
	}
	return res
}

func sortedProdDirs(scan *scanResult) []string {
	var rels []string
	for rel, info := range scan.dirs {
		if info.isProd {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	return rels
}

func sortedSliceRoots(scan *scanResult) []string {
	var rels []string
	for rel := range scan.dirs {
		if isSliceRoot(rel, scan.dirs) {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	return rels
}

func exceedsThinRootCap(info *dirInfo) bool {
	return len(info.prodFiles) > 4 || info.prodLines > 600
}

func TestSliceRootsStayThin(t *testing.T) {
	scan := scanModule(t)
	roots := 0
	cmdRoots := 0
	for _, rel := range sortedSliceRoots(scan) {
		// Thin-root accounting covers both library slices and cmd/ entry
		// points: the per-file cap alone would let a cmd/ directory grow into
		// a bucket of files.
		roots++
		if strings.HasPrefix(rel, "cmd/") {
			cmdRoots++
		}
		if thinRootLeafExemptions[rel] || thinRootLegacyExemptions[rel] {
			continue
		}
		info := scan.dirs[rel]
		if len(info.prodFiles) > 4 {
			t.Errorf("%s has %d production files (%v); a slice root holds at most 4",
				rel, len(info.prodFiles), info.prodFiles)
		}
		if info.prodLines > 600 {
			t.Errorf("%s has %d production lines; a slice root holds at most 600",
				rel, info.prodLines)
		}
	}
	if roots == 0 {
		t.Fatal("no slice roots found")
	}
	if cmdRoots == 0 {
		t.Fatal("no cmd/ slice roots found: the thin-root cap would not cover cmd/ entry points")
	}
	t.Logf("thin-root check inspected %d slice roots (%d in cmd/)", roots, cmdRoots)
	for rel := range thinRootLegacyExemptions {
		if !isSliceRoot(rel, scan.dirs) {
			t.Errorf("legacy thin-root exemption %s is not a slice root; remove stale entry", rel)
			continue
		}
		if !exceedsThinRootCap(scan.dirs[rel]) {
			t.Errorf("legacy thin-root exemption %s is already compliant; remove stale entry", rel)
		}
	}
	for rel := range thinRootLeafExemptions {
		info := scan.dirs[rel]
		if info == nil || !isSliceRoot(rel, scan.dirs) {
			t.Errorf("leaf thin-root exemption %s is not a slice root; remove stale entry", rel)
			continue
		}
		if !exceedsThinRootCap(info) {
			t.Errorf("leaf thin-root exemption %s is already compliant; remove stale entry", rel)
		}
	}

	t.Run("production files stay under the per-file line cap", func(t *testing.T) {
		checked := 0
		for _, rel := range sortedProdDirs(scan) {
			info := scan.dirs[rel]
			for _, name := range info.prodFiles {
				if strings.HasSuffix(name, ".pb.go") {
					// Generated protobuf/ttrpc bindings are exempt from the
					// hand-written per-file cap (06-convention.md §4).
					continue
				}
				checked++
				if n := info.prodFileLines[name]; n > 350 {
					t.Errorf("%s/%s is %d lines; production files hold at most 350",
						rel, name, n)
				}
			}
		}
		if checked == 0 {
			t.Fatal("checked no production file: the per-file line cap would pass vacuously")
		}
	})
}

// isExportTestFile reports whether name is one of the white-box export test
// files allowed at a slice root: export_test.go or export_<group>_test.go.
func isExportTestFile(name string) bool {
	return strings.HasPrefix(name, "export_") && strings.HasSuffix(name, "_test.go")
}

// TestNoRootTestFiles keeps wire tests in tests/ and allows only the bounded
// white-box export suite at a slice root: export_test.go and behaviour-named
// export_*_test.go siblings, capped per root so the suite cannot grow back into
// a monolith.
func TestNoRootTestFiles(t *testing.T) {
	const maxExportFilesPerRoot = 16
	scan := scanModule(t)
	seenExports := 0
	for _, rel := range sortedProdDirs(scan) {
		info := scan.dirs[rel]
		exports := 0
		for _, name := range info.testFiles {
			if isExportTestFile(name) {
				exports++
				seenExports++
				if !isSliceRoot(rel, scan.dirs) {
					t.Errorf("%s/%s: export test files are only allowed at a slice root", rel, name)
				}
				continue
			}
			if legacyRootTestDirs[rel] {
				continue
			}
			t.Errorf("%s/%s: *_test.go in a production directory (move it to %s/tests as package tests)",
				rel, name, rel)
		}
		if exports > maxExportFilesPerRoot {
			t.Errorf("%s: %d export test files; at most %d per slice root", rel, exports, maxExportFilesPerRoot)
		}
	}
	if seenExports == 0 {
		t.Fatal("no export test files found; the slice-root allow rule would pass vacuously")
	}
	for rel := range legacyRootTestDirs {
		info := scan.dirs[rel]
		if info == nil || !info.isProd {
			t.Errorf("legacy root-test exemption %s is not a production dir; remove stale entry", rel)
			continue
		}
		hasRootTest := false
		for _, name := range info.testFiles {
			if !isExportTestFile(name) {
				hasRootTest = true
			}
		}
		if !hasRootTest {
			t.Errorf("legacy root-test exemption %s has no root *_test.go; remove stale entry", rel)
		}
	}
}

func TestNoGenericBucketFileNames(t *testing.T) {
	scan := scanModule(t)
	for _, rel := range sortedAllDirs(scan) {
		for _, name := range scan.dirs[rel].goFiles {
			if !isBannedBasename(name) {
				continue
			}
			path := rel + "/" + name
			if legacyBannedNames[path] || contentNamedExceptions[path] {
				continue
			}
			t.Errorf("%s: banned generic bucket basename (R2); name the file after what it holds",
				path)
		}
	}
	for path := range legacyBannedNames {
		checkBannedExemption(t, scan, path, "legacy banned-name")
	}
	for path := range contentNamedExceptions {
		checkBannedExemption(t, scan, path, "content-named")
	}
}

func checkBannedExemption(t *testing.T, scan *scanResult, path, kind string) {
	t.Helper()
	full := filepath.Join(scan.moduleRoot, filepath.FromSlash(path))
	if _, err := os.Stat(full); err != nil {
		t.Errorf("%s exemption %s does not exist: %v", kind, path, err)
		return
	}
	if !isBannedBasename(filepath.Base(path)) {
		t.Errorf("%s exemption %s is not a banned basename; remove stale entry", kind, path)
	}
}

func sortedAllDirs(scan *scanResult) []string {
	var rels []string
	for rel := range scan.dirs {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	return rels
}

func TestNoSubpackageImportsItsSliceRoot(t *testing.T) {
	scan := scanModule(t)
	fset := token.NewFileSet()
	prodDirs := sortedProdDirs(scan)
	imports := make(map[string][]string, len(prodDirs))
	for _, rel := range prodDirs {
		info := scan.dirs[rel]
		for _, name := range info.prodFiles {
			if strings.HasSuffix(name, ".pb.go") {
				// Generated protobuf/ttrpc bindings are exempt from the
				// hand-written dependency-direction rule (06-convention.md §4).
				continue
			}
			full := filepath.Join(scan.moduleRoot, filepath.FromSlash(rel), name)
			f, err := parser.ParseFile(fset, full, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", full, err)
			}
			for _, imp := range f.Imports {
				p, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatalf("%s: bad import path %s: %v", full, imp.Path.Value, err)
				}
				imports[rel] = append(imports[rel], p)
			}
		}
	}
	for _, ancestor := range prodDirs {
		rootImport := "aiboxd/" + ancestor
		prefix := ancestor + "/"
		for _, desc := range prodDirs {
			if !strings.HasPrefix(desc, prefix) {
				continue
			}
			for _, p := range imports[desc] {
				if p == rootImport {
					t.Errorf("%s imports its ancestor slice root %q", desc, rootImport)
				}
			}
		}
	}
}

func TestLayoutGuardInspectedSlices(t *testing.T) {
	scan := scanModule(t)
	prodDirs := sortedProdDirs(scan)
	prodDirsChecked := len(prodDirs)
	prodFilesChecked := 0
	cmdDirsChecked := 0
	for _, rel := range prodDirs {
		prodFilesChecked += len(scan.dirs[rel].prodFiles)
		if strings.HasPrefix(rel, "cmd/") {
			cmdDirsChecked++
		}
	}
	sliceRootsChecked := 0
	for _, rel := range sortedSliceRoots(scan) {
		if strings.HasPrefix(rel, "internal/") {
			sliceRootsChecked++
		}
	}
	if prodDirsChecked < 100 {
		t.Errorf("prodDirsChecked = %d; want >= 100", prodDirsChecked)
	}
	if prodFilesChecked < 340 {
		t.Errorf("prodFilesChecked = %d; want >= 340", prodFilesChecked)
	}
	if sliceRootsChecked < 18 {
		t.Errorf("sliceRootsChecked = %d; want >= 18", sliceRootsChecked)
	}
	if cmdDirsChecked < 2 {
		t.Errorf("cmdDirsChecked = %d; want >= 2", cmdDirsChecked)
	}
	t.Logf("layout guard inspected %d production dirs (%d cmd), %d production files and %d slice roots",
		prodDirsChecked, cmdDirsChecked, prodFilesChecked, sliceRootsChecked)

	// Banned-name matcher self-test.
	for _, name := range []string{
		"support.go", "support_shared.go", "foo_support.go", "foo_shared.go",
		"helpers.go", "foo_helpers.go", "common.go", "util.go", "foo_util.go",
		"shared.go", "misc.go", "other.go", "miscellaneous.go",
		"foo_bodies.go", "foo_paths.go", "types.go", "for_tests.go", "assertions.go",
	} {
		if !isBannedBasename(name) {
			t.Errorf("isBannedBasename(%q) = false; want true", name)
		}
	}
	for _, name := range []string{
		// dispatch.go/exports.go are exempt at any depth (real files live in
		// internal/adapters/inbound/cli/daemonverbs).
		"support_test.go", "doc.go", "errors.go", "dispatch.go", "exports.go",
		"agent.pb.go", "types.pb.go", "payload.go", "paths.go",
	} {
		if isBannedBasename(name) {
			t.Errorf("isBannedBasename(%q) = true; want false", name)
		}
	}

	// Slice-root classifier self-test.
	synthetic := map[string]*dirInfo{
		"internal/domain":                       {rel: "internal/domain"},
		"internal/domain/sandbox":               {rel: "internal/domain/sandbox", isProd: true},
		"internal/domain/sandbox/usecase":       {rel: "internal/domain/sandbox/usecase", isProd: true},
		"internal/adapters/inbound/cli/tests":   {rel: "internal/adapters/inbound/cli/tests", isTestOnly: true},
		"internal/adapters/outbound/fake/tests": {rel: "internal/adapters/outbound/fake/tests", isTestOnly: true},
	}
	if !isSliceRoot("internal/domain/sandbox", synthetic) {
		t.Error("isSliceRoot(internal/domain/sandbox) = false; want true")
	}
	if isSliceRoot("internal/domain/sandbox/usecase", synthetic) {
		t.Error("isSliceRoot(internal/domain/sandbox/usecase) = true; want false")
	}
	if isSliceRoot("internal/adapters/inbound/cli/tests", synthetic) {
		t.Error("isSliceRoot(internal/adapters/inbound/cli/tests) = true; want false")
	}
	if isSliceRoot("internal/adapters/outbound/fake/tests", synthetic) {
		t.Error("isSliceRoot(internal/adapters/outbound/fake/tests) = true; want false")
	}

	t.Run("production files do not import test-only packages", func(t *testing.T) {
		// Classifier self-test (non-vacuity of the matcher itself).
		for _, p := range []string{
			"aiboxd/internal/" + "testkit" + "/fake",
			"aiboxd/internal/adapters/outbound/artifacts/testkit",
			"aiboxd/internal/adapters/outbound/network/testkit/support",
			"aiboxd/internal/adapters/outbound/fake/tests/support",
			"aiboxd/internal/domain/sandbox/tests",
		} {
			if !importsTestOnlyPath(p) {
				t.Errorf("importsTestOnlyPath(%q) = false; want true", p)
			}
		}
		for _, p := range []string{
			"fmt",
			"aiboxd/internal/adapters/outbound/fake",
			"aiboxd/internal/shared/kernel",
		} {
			if importsTestOnlyPath(p) {
				t.Errorf("importsTestOnlyPath(%q) = true; want false", p)
			}
		}

		fset := token.NewFileSet()
		parsedFiles, parsedImports := 0, 0
		for _, rel := range prodDirs {
			info := scan.dirs[rel]
			for _, name := range info.prodFiles {
				full := filepath.Join(scan.moduleRoot, filepath.FromSlash(rel), name)
				f, err := parser.ParseFile(fset, full, nil, parser.ImportsOnly)
				if err != nil {
					t.Fatalf("parse %s: %v", full, err)
				}
				parsedFiles++
				for _, imp := range f.Imports {
					p, err := strconv.Unquote(imp.Path.Value)
					if err != nil {
						t.Fatalf("%s: bad import path %s: %v", full, imp.Path.Value, err)
					}
					parsedImports++
					if importsTestOnlyPath(p) {
						t.Errorf("%s/%s imports %q: tests/testkit are test-only; production files may not import them",
							rel, name, p)
					}
				}
			}
		}
		if parsedFiles < 340 || parsedImports == 0 {
			t.Fatalf("test-only import guard parsed %d production files and %d imports; want >= 340 files and > 0 imports",
				parsedFiles, parsedImports)
		}
	})
}
