package tests

import (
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
// (ttrpc, protobuf, grpc status, docker/docker for spec assembly), the four
// slices whose ports it implements, and its own subpackages.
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
//   - payload/ builds the kata-agent request messages and is a pure function
//     of domain values: no transport, no ttrpc, no I/O. It may NOT import
//     guest, because a builder that reached back into the implementation would
//     make the two packages one package with a directory boundary.
//   - transport/, protocols/ and protocols/grpc/ are unchanged.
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
	// These are the directions the slice must not grow back toward, from ANY
	// of its hand-written packages.
	forbidden := map[string]bool{
		"aiboxd/internal/adapters":  true,
		"aiboxd/cmd":                true,
		"aiboxd/internal/network":   true,
		"aiboxd/internal/artifacts": true,
		"aiboxd/internal/fake":      true,
		"aiboxd/internal/snapshot":  true,
		"aiboxd/internal/guestfs":   true,
	}

	// The facade: guest only, plus the standard library a re-export needs.
	rootAllowed := stdlibList(
		"time",
	).with(
		"aiboxd/internal/runtime/kata/guest",
	)

	// The implementation: the payload builders, the wire, and the ports it
	// implements.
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

		"aiboxd/internal/command",
		"aiboxd/internal/image",
		"aiboxd/internal/kernel",
		"aiboxd/internal/sandbox/model",
		"aiboxd/internal/sandbox/ports",

		"aiboxd/internal/runtime/kata/payload",
		"aiboxd/internal/runtime/kata/protocols",
		"aiboxd/internal/runtime/kata/protocols/grpc",
		"aiboxd/internal/runtime/kata/transport",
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
		"aiboxd/internal/command",
		"aiboxd/internal/image",
		"aiboxd/internal/kernel",
		"aiboxd/internal/sandbox/model",

		"aiboxd/internal/runtime/kata/protocols",
		"aiboxd/internal/runtime/kata/protocols/grpc",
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

	// The adapter-shaped home is gone for good: a shim beside the new one would be
	// a second import path to the same code.
	if _, err := os.Stat(filepath.Join("..", "..", "..", "adapters", "kata")); !os.IsNotExist(err) {
		t.Errorf("internal/adapters/kata exists again; P4 moved it to " +
			"internal/runtime/kata and a shim beside the new one is a second " +
			"import path to the same adapter")
	}

	checkSubpackage(t, "..", rootAllowed, forbidden,
		"the slice root is a FACADE: it re-exports guest.Agent and forwards NewAgent, "+
			"so its only non-stdlib import is guest/")
	checkSubpackage(t, "../guest", guestAllowed, forbidden,
		"guest implements the port: it may reach the payload builders, the wire and the "+
			"slices it serves, never the facade above it")
	checkSubpackage(t, "../payload", payloadAllowed, forbidden,
		"payload builds request messages: it may reach the generated protocols and the "+
			"domain slices, never transport, ttrpc or guest")
	checkSubpackage(t, "../transport", transportAllowed, forbidden,
		"transport is hand-written wire code; it may reach only the stdlib and ttrpc")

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
	checkSubpackage(t, "../protocols", generatedAllowed, forbidden,
		"protocols is generated: it may reach only the stdlib and the protobuf runtime")
	checkSubpackage(t, "../protocols/grpc", generatedAllowed, forbidden,
		"protocols/grpc is generated: it may reach only the stdlib and the protobuf runtime, "+
			"plus its own sibling protocols package")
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
	seen, ok := importsIn(t, dir)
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
		if path == "aiboxd/internal/runtime/kata/protocols" &&
			dir == "../protocols/grpc" {
			continue
		}
		t.Errorf("%s imports %q in %v, which is not on the allow-list (%s)",
			dir, path, seen[path], why)
	}
}

// importsIn parses the non-test .go files of dir and returns import path →
// the files that import it. The bool is false when nothing was found, which is
// the distinction between "a clean package" and "the wrong directory".
func importsIn(t *testing.T, dir string) (map[string][]string, bool) {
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
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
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

// TestKataSubpackageWalksAreNotEmpty proves each additional walk above looks at
// a real package rather than at a directory that does not exist.
//
// A walk over a missing directory yields zero imports and iterates zero times,
// which passes every allow-list check vacuously — the failure mode a widened
// guard introduces, because the paths were out of scope before it was widened.
func TestKataSubpackageWalksAreNotEmpty(t *testing.T) {
	for _, dir := range []string{"..", "../guest", "../payload", "../transport", "../protocols", "../protocols/grpc"} {
		seen, ok := importsIn(t, dir)
		if !ok {
			t.Errorf("no imports found under %s: the walk is looking in the wrong directory, "+
				"so its allow-list would pass vacuously", dir)
			continue
		}
		if len(seen) == 0 {
			t.Errorf("%s yielded no import paths", dir)
		}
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
