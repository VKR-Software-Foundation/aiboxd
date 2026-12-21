package tests

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestKataImportsOnlyItsAllowedSiblings is the architectural guard for this
// slice: the kata adapter sits below the use cases, so it may reach only
// downward — the standard library, the third-party runtime it speaks to
// (ttrpc, protobuf, grpc status), the slices whose ports it implements, and its
// own subpackages.
//
// The tree is split by responsibility, and the split is what this guard pins:
//
//   - the ROOT is a FACADE. It re-exports guest.Agent and forwards NewAgent,
//     and imports guest and nothing else, so every consumer keeps one import
//     path while the implementation lives one directory down.
//   - guest/ is the Agent implementation: the port methods, the exec stream,
//     the stdin verbs and the provisioning sequence. It may reach the payload
//     builders, the transport, the generated protocols, and the slices whose
//     ports it implements — never the facade above it.
//   - guest/ready, guest/provision, guest/execstream and guest/readstream are
//     the small slices the implementation delegates to. They may reach only
//     their own dependencies, never guest/ itself.
//   - payload/ builds the kata-agent request messages and is a pure function
//     of domain values: no transport, no ttrpc, no I/O. It may NOT import
//     guest, because a builder that reached back into the implementation would
//     make the two packages one package with a directory boundary.
//   - transport/, protocols/ and protocols/grpc/ are unchanged.
//   - tests/ and transport/tests/ are the only homes for tests in this slice,
//     both as package tests.
//
// The check is a CLOSED allow-list per directory, the only form that also fails
// on a NEW import nobody considered. A generated file is never a place an
// architecture decision should appear, so the rule there is not an allow-list
// of slices but "nothing but the generator's own imports".
//
// This is what keeps the slice extractable: a kata that imported an app use
// case, the HTTP server, or a sibling adapter would re-create the coupling the
// restructure exists to remove, and the import would be invisible in any test
// that only exercises a provision.
func TestKataImportsOnlyItsAllowedSiblings(t *testing.T) {
	// The facade: guest only, plus the standard library a re-export needs.
	rootAllowed := stdlibList(
		"time",
	).with(
		"aiboxd/internal/adapters/outbound/runtime/kata/guest",
	)

	// The implementation: the payload builders, the wire, the ports it
	// implements and the small slices it delegates to.
	guestAllowed := stdlibList(
		"bufio",
		"context",
		"errors",
		"fmt",
		"io",
		"strconv",
		"strings",
		"sync",
		"sync/atomic",
		"time",
	).with(
		"github.com/containerd/ttrpc",
		"google.golang.org/grpc/codes",
		"google.golang.org/grpc/status",
		"google.golang.org/protobuf/proto",
		"google.golang.org/protobuf/types/known/emptypb",

		"aiboxd/internal/domain/command",
		"aiboxd/internal/shared/image",
		"aiboxd/internal/shared/kernel",
		"aiboxd/internal/domain/sandbox/model",
		"aiboxd/internal/domain/sandbox/ports",

		"aiboxd/internal/adapters/outbound/runtime/kata/guest/execstream",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/provision",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/ready",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/readstream",
		"aiboxd/internal/adapters/outbound/runtime/kata/payload",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/transport",
	)

	// The builders: pure message construction. No transport and no ttrpc
	// (the slice's payload doc says so), and no guest.
	payloadAllowed := stdlibList(
		"context",
		"fmt",
		"net",
		"strconv",
		"strings",
	).with(
		"aiboxd/internal/domain/command",
		"aiboxd/internal/shared/image",
		"aiboxd/internal/shared/kernel",
		"aiboxd/internal/domain/sandbox/model",

		"aiboxd/internal/adapters/outbound/runtime/kata/protocols",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
	)

	// hand-written wire code: stdlib and ttrpc, nothing else.
	transportAllowed := stdlibList(
		"bufio",
		"context",
		"errors",
		"fmt",
		"io",
		"net",
		"strings",
		"sync",
		"time",
	).with(
		"github.com/containerd/ttrpc",
		"google.golang.org/protobuf/types/known/emptypb",
	)

	readyAllowed := stdlibList(
		"context",
		"fmt",
		"time",
	).with(
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/transport",
		"aiboxd/internal/domain/sandbox/ports",
	)

	provisionAllowed := stdlibList(
		"context",
		"fmt",
	).with(
		"google.golang.org/protobuf/types/known/emptypb",
		"aiboxd/internal/adapters/outbound/runtime/kata/payload",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/transport",
		"aiboxd/internal/domain/sandbox/model",
		"aiboxd/internal/domain/sandbox/ports",
	)

	readstreamAllowed := stdlibList(
		"context",
		"fmt",
		"sync",
	).with(
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/transport",
	)

	execstreamAllowed := stdlibList(
		"context",
		"errors",
		"fmt",
		"sync",
	).with(
		"google.golang.org/protobuf/types/known/emptypb",
		"aiboxd/internal/domain/command",
		"aiboxd/internal/shared/kernel",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/readstream",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/transport",
	)

	testsAllowed := stdlibList(
		"bytes",
		"context",
		"errors",
		"fmt",
		"go/ast",
		"go/parser",
		"go/token",
		"net",
		"os",
		"path/filepath",
		"reflect",
		"sort",
		"strconv",
		"strings",
		"sync",
		"testing",
		"time",
	).with(
		"github.com/containerd/ttrpc",
		"google.golang.org/grpc/codes",
		"google.golang.org/grpc/status",
		"google.golang.org/protobuf/proto",
		"google.golang.org/protobuf/types/known/emptypb",
		"aiboxd/internal/domain/command",
		"aiboxd/internal/shared/image",
		"aiboxd/internal/shared/kernel",
		"aiboxd/internal/adapters/outbound/runtime/kata",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/ready",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/provision",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/execstream",
		"aiboxd/internal/adapters/outbound/runtime/kata/guest/readstream",
		"aiboxd/internal/adapters/outbound/runtime/kata/payload",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/transport",
		"aiboxd/internal/domain/sandbox/model",
		"aiboxd/internal/domain/sandbox/ports",
	)

	// transport/tests is the black-box test package for the hand-written wire
	// code: it reaches only transport, the generated protocol types it speaks
	// to, ttrpc, and the standard library.
	transportTestsAllowed := stdlibList(
		"context",
		"errors",
		"io",
		"net",
		"os",
		"path/filepath",
		"strings",
		"sync",
		"testing",
		"time",
	).with(
		"github.com/containerd/ttrpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc",
		"aiboxd/internal/adapters/outbound/runtime/kata/transport",
	)

	// The generated packages are asserted STDLIB-ONLY plus the generator's own
	// protobuf/ttrpc runtime. `reflect` and `sync` are emitted by protoc-gen-go
	// itself (message reflection and the protoimpl init sync); they are named
	// here so the rule stays CLOSED — a NEW stdlib import in a regenerated file
	// is still a finding, and worth seeing.
	generatedAllowed := stdlibList(
		"compress/gzip",
		"context",
		"reflect",
		"sync",
		"unsafe",
	).with(
		"github.com/containerd/ttrpc",
		"google.golang.org/protobuf/reflect/protoreflect",
		"google.golang.org/protobuf/runtime/protoimpl",
		"google.golang.org/protobuf/types/known/emptypb",
	)

	rules := map[string]struct {
		allowed allowList
		why     string
	}{
		"..": {
			rootAllowed,
			"the slice root is a FACADE: it re-exports guest.Agent and forwards NewAgent, " +
				"so its only non-stdlib import is guest/",
		},
		"../guest": {
			guestAllowed,
			"guest implements the port: it may reach the payload builders, the wire and the " +
				"slices it serves, never the facade above it",
		},
		"../guest/ready": {
			readyAllowed,
			"ready owns the WaitReady retry loop and may reach only the wire, transport and ports",
		},
		"../guest/provision": {
			provisionAllowed,
			"provision owns the provisioning sequence and may reach only payload, wire, transport and ports",
		},
		"../guest/execstream": {
			execstreamAllowed,
			"execstream owns the exec stream and may reach only readstream, command, kernel, wire and transport",
		},
		"../guest/readstream": {
			readstreamAllowed,
			"readstream owns the stream-read loop and may reach only wire and transport",
		},
		"../payload": {
			payloadAllowed,
			"payload builds request messages: it may reach the generated protocols and the " +
				"domain slices, never transport, ttrpc or guest",
		},
		"../transport": {
			transportAllowed,
			"transport is hand-written wire code; it may reach only the stdlib and ttrpc",
		},
		"../protocols": {
			generatedAllowed,
			"protocols is generated: it may reach only the stdlib and the protobuf runtime",
		},
		"../protocols/grpc": {
			generatedAllowed,
			"protocols/grpc is generated: it may reach only the stdlib and the protobuf runtime, " +
				"plus its own sibling protocols package",
		},
		"../tests": {
			testsAllowed,
			"tests is the slice's black-box test package: it may reach only the slice's public " +
				"surface, the domain slices and the test runtime",
		},
		"../transport/tests": {
			transportTestsAllowed,
			"transport/tests is the wire code's black-box test package: it may reach only " +
				"transport, the generated protocol types and the test runtime",
		},
	}

	// The adapter-shaped home is gone for good: a shim beside the new one would be
	// a second import path to the same code.
	if _, err := os.Stat(filepath.Join("..", "..", "..", "..", "..", "infra", "runtime", "kata")); !os.IsNotExist(err) {
		t.Errorf("internal/infra/runtime/kata exists again; the hexagon layout moved it to " +
			"internal/adapters/outbound/runtime/kata and a shim beside the new one is a second " +
			"import path to the same adapter")
	}

	for _, dir := range discoverPackages(t) {
		rule, ok := rules[dir]
		if !ok {
			t.Errorf("no allow-list entry for discovered package %s", dir)
			continue
		}
		checkSubpackage(t, dir, rule.allowed, forbiddenFor(dir), rule.why)
	}
}

// forbiddenFor returns the import directions the package at dir must not grow
// back toward. The facade (kata) and guest/ are forbidden where they would
// point upward, but not from the root or from tests, which legitimately import
// them.
func forbiddenFor(dir string) map[string]bool {
	f := map[string]bool{
		"aiboxd/cmd": true,
		"aiboxd/internal/adapters/outbound/network":   true,
		"aiboxd/internal/adapters/outbound/artifacts": true,
		"aiboxd/internal/adapters/outbound/fake":      true,
		"aiboxd/internal/domain/snapshot":             true,
		"aiboxd/internal/domain/guestfs":              true,
	}
	switch dir {
	case "../guest", "../transport", "../transport/tests", "../protocols", "../protocols/grpc":
		f["aiboxd/internal/adapters/outbound/runtime/kata"] = true
	case "../payload":
		f["aiboxd/internal/adapters/outbound/runtime/kata"] = true
		f["aiboxd/internal/adapters/outbound/runtime/kata/guest"] = true
	case "../guest/ready", "../guest/provision", "../guest/execstream", "../guest/readstream":
		f["aiboxd/internal/adapters/outbound/runtime/kata"] = true
		f["aiboxd/internal/adapters/outbound/runtime/kata/guest"] = true
	}
	return f
}

// discoverPackages walks the whole kata tree and returns every directory that
// contains at least one .go file, relative to the tests directory. It is the
// source of truth for what the allow-list guard must cover: a new subpackage
// cannot slip in without an explicit rule.
func discoverPackages(t *testing.T) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
				dirs = append(dirs, path)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk ..: %v", err)
	}
	sort.Strings(dirs)
	return dirs
}

// allowList is a set of import paths a package may use. It exists so each walk
// below can state its rule as one value, with the standard library listed
// explicitly rather than waved through: a new stdlib import is still a finding.
type allowList map[string]bool

// stdlibList builds an allow-list containing exactly paths, plus the stdlib
// packages the arbitrated list below it names. The construction is deliberately
// a function call and not a map literal at each site: the closedness of the
// rule is the point, so it must be impossible to add a path by accident.
func stdlibList(paths ...string) allowList {
	out := make(allowList, len(paths)+4)
	for _, p := range paths {
		out[p] = true
	}
	return out
}

// with returns the list extended by paths (the module's own slices and the
// third-party runtime).
func (l allowList) with(paths ...string) allowList {
	out := make(allowList, len(l)+len(paths))
	for k, v := range l {
		out[k] = v
	}
	for _, p := range paths {
		out[p] = true
	}
	return out
}

// checkSubpackage applies the closed allow-list to ONE subdirectory, refusing
// every import path the list does not name.
func checkSubpackage(t *testing.T, dir string, allowed allowList, forbidden map[string]bool, why string) {
	t.Helper()
	seen, ok := importsIn(t, dir, isTestDir(dir))
	if !ok {
		t.Errorf("%s: found no imports at all, so its allow-list would pass vacuously", dir)
		return
	}
	for _, path := range sortedKeys(seen) {
		if forbidden[path] {
			t.Errorf("forbidden import %q in %s (%v)", path, dir, seen[path])
			continue
		}
		if allowed[path] {
			continue
		}
		if path == "aiboxd/internal/adapters/outbound/runtime/kata/protocols" &&
			dir == "../protocols/grpc" {
			continue
		}
		t.Errorf("%s imports %q in %v, which is not on the allow-list (%s)",
			dir, path, seen[path], why)
	}
}

// isTestDir reports whether dir is a test-only package directory: the slice's
// tests/ or a subpackage's tests/.
func isTestDir(dir string) bool {
	return dir == "../tests" || strings.HasSuffix(dir, "/tests")
}

// importsIn parses the .go files of dir and returns import path → the files
// that import it. includeTests includes _test.go files, which only the test
// directories need; production packages are checked without them. The bool is
// false when nothing was found, which is the distinction between "a clean
// package" and "the wrong directory".
func importsIn(t *testing.T, dir string, includeTests bool) (map[string][]string, bool) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	seen := map[string][]string{}
	files := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		if !includeTests && strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", filepath.Join(dir, name), err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", name, imp.Path.Value, err)
			}
			seen[path] = append(seen[path], name)
		}
	}
	return seen, files > 0 && len(seen) > 0
}

// TestKataSubpackageWalksAreNotEmpty proves each walk above looks at a real
// package rather than at a directory that does not exist.
//
// A walk over a missing directory yields zero imports and iterates zero times,
// which passes every allow-list check vacuously — the failure mode a widened
// guard introduces, because the paths were out of scope before it was widened.
func TestKataSubpackageWalksAreNotEmpty(t *testing.T) {
	dirs := discoverPackages(t)
	foundTests, foundGrpc, foundTransportTests := false, false, false
	for _, dir := range dirs {
		switch dir {
		case "../tests":
			foundTests = true
		case "../protocols/grpc":
			foundGrpc = true
		case "../transport/tests":
			foundTransportTests = true
		}
		seen, ok := importsIn(t, dir, isTestDir(dir))
		if !ok {
			t.Errorf("no imports found under %s: the walk is looking in the wrong directory, "+
				"so its allow-list would pass vacuously", dir)
			continue
		}
		if len(seen) == 0 {
			t.Errorf("%s yielded no import paths", dir)
		}
	}
	if !foundTests || !foundGrpc || !foundTransportTests {
		t.Errorf("discovery missed ../tests (%v), ../protocols/grpc (%v) or ../transport/tests (%v)",
			foundTests, foundGrpc, foundTransportTests)
	}
	for _, dir := range []string{"../tests", "../protocols/grpc", "../transport/tests"} {
		seen, ok := importsIn(t, dir, isTestDir(dir))
		if !ok || len(seen) == 0 {
			t.Errorf("%s yielded no imports", dir)
		}
	}
}

// TestKataHasNoInPackageTests pins the test layout: every test in this slice
// lives in a tests/ directory as package tests. A test placed beside the
// production code would see package-private details and quietly re-couple the
// split.
func TestKataHasNoInPackageTests(t *testing.T) {
	exempt := map[string]bool{
		"../tests":           true,
		"../transport/tests": true,
	}
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if exempt[path] {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), "_test.go") {
			t.Errorf("in-package test %s: tests must live in a tests/ directory "+
				"(package tests)", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk ..: %v", err)
	}
}

// TestKataProductionFilesStayUnder350Lines keeps the production Go files small
// enough to hold in one reading. Generated protobuf files are exempt, as is
// everything under ../tests; non-Go assets are not production code.
func TestKataProductionFilesStayUnder350Lines(t *testing.T) {
	entries, err := os.ReadDir("..")
	if err != nil {
		t.Fatalf("read ..: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		checkProductionFileLines(t, filepath.Join("..", e.Name()))
	}
	for _, root := range []string{"../guest", "../payload", "../transport", "../protocols"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			checkProductionFileLines(t, path)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}

func checkProductionFileLines(t *testing.T, path string) {
	t.Helper()
	name := filepath.Base(path)
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".pb.go") {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines := bytes.Count(data, []byte("\n"))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	if lines > 350 {
		t.Errorf("%s has %d lines, want at most 350", path, lines)
	}
}

func sortedKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
