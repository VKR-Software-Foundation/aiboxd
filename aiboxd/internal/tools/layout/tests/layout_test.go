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
	rel        string
	goFiles    []string
	prodFiles  []string
	testFiles  []string
	prodLines  int
	isTestOnly bool
	isProd     bool
}

type scanResult struct {
	moduleRoot string
	dirs       map[string]*dirInfo
}

// Closed leaf exemptions from 06-convention.md §4: genuine leaves,
// test-only trees and generated bindings. Exempt from R1 (thin root) only;
// they still obey R2/R3.
var thinRootLeafExemptions = map[string]bool{
	"internal/shared/kernel":            true,
	"internal/shared/image":             true,
	"internal/shared/config":            true,
	"internal/domain/guestfs":           true,
	"internal/adapters/outbound/client": true,
	// Production in-memory backend / genuine leaf (9 files, ~1283 lines):
	// exempt from the R1 thin-root cap; R2/R3 still enforced.
	"internal/adapters/outbound/fake":                        true,
	"internal/adapters/outbound/network/testkit":             true,
	"internal/adapters/outbound/artifacts/testkit":           true,
	"internal/adapters/outbound/runtime/kata/protocols":      true,
	"internal/adapters/outbound/runtime/kata/protocols/grpc": true,
	"internal/tools/resumespike":                             true,
}

// Closed LEGACY exemption list: slice roots that still exceed the thin-root
// cap and are known Wave B/C targets in 05-repo-wide-audit.md and
// 07-priority-waves.md. This list is closed and must only shrink per wave.
var thinRootLegacyExemptions = map[string]bool{
	"internal/adapters/inbound/daemon": true,
}

// Closed LEGACY exemption list: production directories that still contain
// root *_test.go files after Waves A1-A6. Each entry is scheduled for cleanup
// in Wave B/C (07-priority-waves.md); the list is closed and must only shrink.
// domain/command is NOT listed: it carries no root test files.
var legacyRootTestDirs = map[string]bool{
	"internal/adapters/inbound/daemon":                       true,
	"internal/adapters/inbound/daemon/httpx":                 true,
	"internal/adapters/inbound/daemon/views":                 true,
	"internal/adapters/outbound/artifacts/disk":              true,
	"internal/adapters/outbound/artifacts/ingest":            true,
	"internal/adapters/outbound/artifacts/registry":          true,
	"internal/adapters/outbound/host":                        true,
	"internal/adapters/outbound/host/install":                true,
	"internal/adapters/outbound/runtime/firecracker":         true,
	"internal/adapters/outbound/runtime/firecracker/process": true,
	"internal/adapters/outbound/runtime/firecracker/sweep":   true,
	"internal/adapters/outbound/runtime/kata/transport":      true,
	"internal/composition/wiring":                            true,
}

// Closed LEGACY exemption list: files that exist at this HEAD with banned
// generic basenames (R2) and are scheduled for Wave C (07-priority-waves.md).
// This list is closed and must only shrink per wave.
var legacyBannedNames = map[string]bool{
	"internal/adapters/inbound/cli/options/for_tests.go":      true,
	"internal/adapters/inbound/cli/options/assertions.go":     true,
	"internal/adapters/inbound/cli/testhelp/helpers.go":       true,
	"internal/adapters/outbound/artifacts/testkit/support.go": true,
	"internal/domain/guestfs/types.go":                        true,
}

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
// anywhere under internal/, excluding generated *.pb.go, doc.go, errors.go,
// root-only dispatch.go/exports.go, and *_test.go helpers.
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

// importsTestkit reports whether an import path has a testkit path segment:
// a testkit tree is test-only fixtures and must never be reachable from a
// production file, whichever slice it sits under.
func importsTestkit(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "testkit" {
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

func scanInternal(t *testing.T) *scanResult {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	moduleRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	internalRoot := filepath.Join(moduleRoot, "internal")

	res := &scanResult{moduleRoot: moduleRoot, dirs: map[string]*dirInfo{}}
	err := filepath.WalkDir(internalRoot, func(path string, d os.DirEntry, err error) error {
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
			info = &dirInfo{rel: relDir}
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
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", internalRoot, err)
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

func TestSliceRootsStayThin(t *testing.T) {
	scan := scanInternal(t)
	roots := sortedSliceRoots(scan)
	if len(roots) == 0 {
		t.Fatal("no slice roots found")
	}
	t.Logf("thin-root check inspected %d slice roots", len(roots))
	for _, rel := range roots {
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
	for rel := range thinRootLegacyExemptions {
		if !isSliceRoot(rel, scan.dirs) {
			t.Errorf("legacy thin-root exemption %s is not a slice root; remove stale entry", rel)
			continue
		}
		info := scan.dirs[rel]
		if len(info.prodFiles) <= 4 && info.prodLines <= 600 {
			t.Errorf("legacy thin-root exemption %s is already compliant; remove stale entry", rel)
		}
	}
	for rel := range thinRootLeafExemptions {
		if _, ok := scan.dirs[rel]; !ok {
			t.Errorf("leaf thin-root exemption %s does not exist; remove stale entry", rel)
		}
	}
}

func TestNoRootTestFiles(t *testing.T) {
	scan := scanInternal(t)
	for _, rel := range sortedProdDirs(scan) {
		info := scan.dirs[rel]
		exports := 0
		for _, name := range info.testFiles {
			if name == "export_test.go" {
				exports++
				if !isSliceRoot(rel, scan.dirs) {
					t.Errorf("%s/%s: export_test.go is only allowed at a slice root", rel, name)
				}
				continue
			}
			if legacyRootTestDirs[rel] {
				continue
			}
			t.Errorf("%s/%s: *_test.go in a production directory (move it to %s/tests as package tests)",
				rel, name, rel)
		}
		if exports > 1 {
			t.Errorf("%s: %d export_test.go files; at most one per slice root", rel, exports)
		}
	}
	for rel := range legacyRootTestDirs {
		info := scan.dirs[rel]
		if info == nil || !info.isProd {
			t.Errorf("legacy root-test exemption %s is not a production dir; remove stale entry", rel)
			continue
		}
		hasRootTest := false
		for _, name := range info.testFiles {
			if name != "export_test.go" {
				hasRootTest = true
			}
		}
		if !hasRootTest {
			t.Errorf("legacy root-test exemption %s has no root *_test.go; remove stale entry", rel)
		}
	}
}

func TestNoGenericBucketFileNames(t *testing.T) {
	scan := scanInternal(t)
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
	scan := scanInternal(t)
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
	scan := scanInternal(t)
	prodDirs := sortedProdDirs(scan)
	slicesChecked := len(prodDirs)
	filesChecked := 0
	for _, rel := range prodDirs {
		filesChecked += len(scan.dirs[rel].prodFiles)
	}
	if slicesChecked < 20 {
		t.Errorf("slicesChecked = %d; want >= 20", slicesChecked)
	}
	if filesChecked < 100 {
		t.Errorf("filesChecked = %d; want >= 100", filesChecked)
	}
	t.Logf("layout guard inspected %d production dirs and %d production files", slicesChecked, filesChecked)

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

	t.Run("production files do not import testkit", func(t *testing.T) {
		// Classifier self-test (non-vacuity of the matcher itself).
		for _, p := range []string{
			"aiboxd/internal/" + "testkit" + "/fake",
			"aiboxd/internal/adapters/outbound/artifacts/testkit",
			"aiboxd/internal/adapters/outbound/network/testkit/support",
		} {
			if !importsTestkit(p) {
				t.Errorf("importsTestkit(%q) = false; want true", p)
			}
		}
		for _, p := range []string{
			"fmt",
			"aiboxd/internal/adapters/outbound/fake",
			"aiboxd/internal/adapters/outbound/fake/tests/support",
			"aiboxd/internal/shared/kernel",
		} {
			if importsTestkit(p) {
				t.Errorf("importsTestkit(%q) = true; want false", p)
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
					if importsTestkit(p) {
						t.Errorf("%s/%s imports %q: testkit is test-only; production files may not import it",
							rel, name, p)
					}
				}
			}
		}
		if parsedFiles < 100 || parsedImports == 0 {
			t.Fatalf("testkit guard parsed %d production files and %d imports; want >= 100 files and > 0 imports",
				parsedFiles, parsedImports)
		}
	})
}
