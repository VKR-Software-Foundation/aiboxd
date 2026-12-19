package ports

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// approvedDirectDeps is the entire set of modules this module may require
// directly. Adding one is a decision, not an accident; each entry states what
// the module is used for and what the alternative was, so a later reader can
// judge whether a NEW use is still inside the justification. The next shortcut
// deserves the same scrutiny.
//
// github.com/moby/sys/userns is here for the same reason as containerd's
// archive package: it answers "is this process in a user namespace", which is
// the condition under which archive.Apply silently drops device nodes. Writing
// that check by hand means re-reading /proc/self/uid_map and getting the
// single-id mapping edge cases wrong; it also must be the SAME predicate
// containerd consults, or our reporting and its skipping could disagree.
var approvedDirectDeps = map[string]bool{
	"github.com/containerd/ttrpc": true,
	"google.golang.org/protobuf":  true,
	// Extracting OCI layers (image/artifact materialisation). Used for
	// containerd/v2/pkg/archive ONLY — a library that applies a diff tar with
	// whiteouts, hardlinks, device nodes, xattrs and ownership. The alternative
	// is a hand-written tar extractor, which is a security-sensitive
	// reimplementation of all of those against untrusted image content.
	// NOT for containerd/v2/client: no daemon, no CRI, no containerd socket.
	"github.com/containerd/containerd/v2": true,
	// Pulling OCI images. Used for registry authentication and token exchange,
	// manifest-list selection for the host platform, and digest verification of
	// every blob. The alternative is a hand-written registry client that
	// implements the token protocol and performs its own digest checking.
	"github.com/google/go-containerregistry": true,
	// Detecting the user namespace, the condition under which archive.Apply
	// drops block/char entries without an error. See the note above.
	"github.com/moby/sys/userns": true,
	// Decompressing the kata release archive. Used by internal/assetscmd ONLY,
	// for zstd.NewReader over kata-static-<v>-amd64.tar.zst, which is a .tar.zst
	// with no gzip fallback. It was already an indirect dependency (pulled in
	// by containerd), so promoting it changes no build graph; the alternative
	// is shelling out to a zstd binary, which makes asset provisioning depend
	// on a tool the operator may not have and cannot pin.
	"github.com/klauspost/compress": true,
}

// TestDirectDependenciesAreOnTheApprovedList is the dependency guard: it reads
// go.mod and fails if any direct require is outside the approved set.
//
// Indirect requires are deliberately not asserted on. They are resolved by the
// toolchain from the direct graph, so pinning them here would break on a
// dependency bump that changed nothing this module chose.
func TestDirectDependenciesAreOnTheApprovedList(t *testing.T) {
	path := filepath.Join("..", "..", "go.mod")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	direct := parseDirectRequires(f)
	if len(direct) == 0 {
		// A guard that passes on an empty parse is decoration: it would also
		// pass if the parser silently found nothing.
		t.Fatal("no direct requires parsed from go.mod; the guard cannot be trusted")
	}

	for _, mod := range direct {
		if !approvedDirectDeps[mod] {
			t.Errorf("direct dependency %q is not on the approved list %v; "+
				"either drop it or add it here with a reason", mod, approvedNames())
		}
	}
}

// parseDirectRequires returns the module paths of every direct require,
// honouring both the single-line and the parenthesised block form and skipping
// entries marked `// indirect`.
func parseDirectRequires(r io.Reader) []string {
	var (
		out     []string
		inBlock bool
	)
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "//"):
			continue
		case !inBlock && line == "require (":
			inBlock = true
			continue
		case inBlock && line == ")":
			inBlock = false
			continue
		case !inBlock && strings.HasPrefix(line, "require "):
			line = strings.TrimPrefix(line, "require ")
		case !inBlock:
			continue
		}
		if mod, ok := directModule(line); ok {
			out = append(out, mod)
		}
	}
	return out
}

// directModule extracts the module path from one require entry, reporting
// false for an `// indirect` entry.
func directModule(entry string) (string, bool) {
	if i := strings.Index(entry, "//"); i >= 0 {
		comment := entry[i:]
		if strings.Contains(comment, "indirect") {
			return "", false
		}
		entry = entry[:i]
	}
	fields := strings.Fields(entry)
	if len(fields) < 2 {
		return "", false
	}
	return fields[0], true
}

func approvedNames() []string {
	out := make([]string, 0, len(approvedDirectDeps))
	for name := range approvedDirectDeps {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
