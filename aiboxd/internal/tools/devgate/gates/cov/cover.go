package cov

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"aiboxd/internal/tools/devgate/gates/proc"
)

// CoverExclusions are the coverpkg patterns `make cover` skips (Makefile:408).
// They are patterns, not prefixes: `*/tests/*` has to cover the nested support
// packages too, which a `-prefix` test would miss.
var CoverExclusions = []string{"", "*/tests", "*/tests/*", "*/testkit", "*/testkit/*", "*/protocols", "*/protocols/*", "*/cli/testhelp"}

// Included reports whether one `go list` import path belongs in the coverpkg
// denominator. An empty path means the package had no Go files and is skipped
// rather than becoming an empty entry in the joined list.
//
// The match is the SHELL's, not path/filepath's: the Makefile's `case` patterns
// are globs in which `*` crosses `/`, so `*/tests` has to match
// `internal/adapters/inbound/cli/tests` AND deeper paths. filepath.Match, whose
// `*` stops at a separator, would silently keep every one of them.
func Included(path string) bool {
	if path == "" {
		return false
	}
	for _, pat := range CoverExclusions {
		if pat == "" {
			continue
		}
		if shellMatch(pat, path) {
			return false
		}
	}
	return true
}

// shellMatch is a `case`-pattern match: `*` matches any run of characters
// including `/`, and `?` one. It is the subset of glob the Makefile uses, with
// no character classes.
func shellMatch(pat, s string) bool {
	// Iterative backtracking: the classic two-pointer glob match, which is O(n)
	// in the common case and never recurses on a long path.
	var pi, si, star, mark int
	star = -1
	for si < len(s) {
		switch {
		case pi < len(pat) && (pat[pi] == '?' || pat[pi] == s[si]):
			pi++
			si++
		case pi < len(pat) && pat[pi] == '*':
			star = pi
			mark = si
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

// coverPkgList asks go for every production package under ./internal/... and
// ./cmd/... and returns the ones Included keeps, in the order go listed them.
//
// The shape is the Makefile's: `go list -f '{{if .GoFiles}}{{.ImportPath}}{{end}}'`
// so a package with no production files prints nothing at all and is dropped by
// the empty-string exclusion rather than by a second `go list` call.
func PkgList(goBin, dir string) ([]string, error) {
	cmd := proc.Command(goBin, "list", "-f", "{{if .GoFiles}}{{.ImportPath}}{{end}}", "./internal/...", "./cmd/...")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list the cover packages: %w", err)
	}
	var pkgs []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !Included(line) {
			continue
		}
		pkgs = append(pkgs, line)
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("go list named no coverable package: the denominator would be empty")
	}
	return pkgs, nil
}

// Options are the inputs `make cover` needs, as plain values: this package
// never learns the CLI's flag types.
type Options struct {
	// Go is the toolchain binary.
	Go string
	// Dir is the module directory the recipe runs in.
	Dir string
	// Floor is the coverage floor handed to cmd/covercheck.
	Floor float64
}

// FormatFloor prints the floor the way the Makefile's $(COVER_FLOOR) expands:
// 82.0, not 82. The one-decimal form is what covercheck's usage documents and
// what CONSTRAINTS.md names, so the two gates print the same number.
func FormatFloor(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }

// Run is `make cover`: build the coverpkg list, run the suite with it, and hand
// the profile to cmd/covercheck, which prints the total and enforces the floor.
// The exit code is covercheck's when it gets that far.
func Run(opts Options, stdout, stderr io.Writer) int {
	pkgs, err := PkgList(opts.Go, opts.Dir)
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: cover: %v\n", err)
		return 1
	}
	profile, err := os.CreateTemp("", "aiboxd-cover-*.out")
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: cover: create profile: %v\n", err)
		return 1
	}
	profilePath := profile.Name()
	profile.Close()
	defer os.Remove(profilePath)

	code, err := proc.Run(opts.Dir, stdout, stderr, opts.Go, "test", "-count=1",
		"-coverpkg="+strings.Join(pkgs, ","), "-coverprofile="+profilePath, "./...")
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: cover: %v\n", err)
		return 1
	}
	if code != 0 {
		return code
	}
	code, err = proc.Run(opts.Dir, stdout, stderr, opts.Go, "run", "./cmd/covercheck",
		"-profile", profilePath, "-floor", FormatFloor(opts.Floor))
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: covercheck: %v\n", err)
		return 1
	}
	return code
}
