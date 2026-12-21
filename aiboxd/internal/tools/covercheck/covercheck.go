// Package covercheck reads a `go test -coverprofile` file and enforces the
// repository's aggregate statement-coverage floor.
//
// The profile is produced with -coverpkg over every production package, which
// makes each test binary emit a block for every instrumented package. The same
// block therefore appears once per test binary; ReadProfile merges duplicates
// by block identity before summing statements, so the denominator is the
// package's statements once, not once per test binary.
package covercheck

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Result is the merged statement coverage of a profile.
type Result struct {
	Covered int64
	Total   int64
}

// Percent is Covered/Total as a percentage in [0, 100].
func (r Result) Percent() float64 {
	if r.Total == 0 {
		return 0
	}
	return 100 * float64(r.Covered) / float64(r.Total)
}

type block struct {
	stmts int64
	count int64
}

// ReadProfile parses a coverprofile, merging duplicate blocks by their
// file:range identity. A missing mode line, a malformed line, or a profile
// with no statements is an error: a gate that silently measured nothing would
// pass vacuously.
func ReadProfile(r io.Reader) (Result, error) {
	sc := bufio.NewScanner(r)
	seen := map[string]*block{}
	sawMode := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "mode:") {
			sawMode = true
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return Result{}, fmt.Errorf("covercheck: malformed profile line %q: want 3 fields", line)
		}
		stmts, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || stmts < 0 {
			return Result{}, fmt.Errorf("covercheck: malformed statement count in %q", line)
		}
		count, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || count < 0 {
			return Result{}, fmt.Errorf("covercheck: malformed execution count in %q", line)
		}
		b := seen[fields[0]]
		if b == nil {
			seen[fields[0]] = &block{stmts: stmts, count: count}
			continue
		}
		if b.stmts != stmts {
			return Result{}, fmt.Errorf("covercheck: duplicate block %s has statement counts %d and %d", fields[0], b.stmts, stmts)
		}
		b.count += count
	}
	if err := sc.Err(); err != nil {
		return Result{}, fmt.Errorf("covercheck: read profile: %w", err)
	}
	if !sawMode {
		return Result{}, errors.New("covercheck: profile has no mode: line")
	}
	var res Result
	for _, b := range seen {
		res.Total += b.stmts
		if b.count > 0 {
			res.Covered += b.stmts
		}
	}
	if res.Total == 0 {
		return Result{}, errors.New("covercheck: profile has no statements")
	}
	return res, nil
}

// Run is the command-line entry point: -profile PATH -floor PERCENT. It returns
// 0 when the measured total is at or above the floor, 1 when it is below, and
// 2 on usage or I/O/parse errors.
func Run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("covercheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	profile := fs.String("profile", "", "path to a go test -coverprofile file")
	floor := fs.Float64("floor", 0, "minimum aggregate statement coverage percent")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *profile == "" {
		fmt.Fprintln(stderr, "covercheck: -profile is required")
		return 2
	}
	if *floor < 0 || *floor > 100 {
		fmt.Fprintln(stderr, "covercheck: -floor must be between 0 and 100")
		return 2
	}
	f, err := os.Open(*profile)
	if err != nil {
		fmt.Fprintf(stderr, "covercheck: open profile: %v\n", err)
		return 2
	}
	defer f.Close()
	res, err := ReadProfile(f)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 2
	}
	pct := res.Percent()
	fmt.Fprintf(stdout, "coverage: %.1f%% (%d/%d statements), floor %.1f%%\n",
		pct, res.Covered, res.Total, *floor)
	if pct < *floor {
		fmt.Fprintf(stderr, "FAILED: aggregate statement coverage %.1f%% is below the floor %.1f%%; "+
			"raise the floor in Makefile COVER_FLOOR and CONSTRAINTS.md only after improving coverage\n",
			pct, *floor)
		return 1
	}
	return 0
}
