package tests

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/tools/covercheck"
)

// The aggregate coverage gate: parse a `go test -coverprofile` output, merge
// duplicate blocks (the profile emitted with -coverpkg repeats a block once per
// test binary), print the total, and fail below the documented floor.

func TestReadProfileMergesDuplicateBlocksAndCountsStatements(t *testing.T) {
	// -coverpkg profiles repeat the same block for every test binary. Counting
	// each line separately would inflate the denominator and make the total
	// meaningless, so duplicates are merged by block identity.
	const profile = `mode: set
aiboxd/internal/x/a.go:1.1,2.2 4 0
aiboxd/internal/x/a.go:1.1,2.2 4 1
aiboxd/internal/x/a.go:3.1,4.2 6 0
aiboxd/internal/x/b.go:1.1,1.2 2 3
`
	got, err := covercheck.ReadProfile(strings.NewReader(profile))
	if err != nil {
		t.Fatalf("ReadProfile: %v", err)
	}
	if got.Covered != 6 || got.Total != 12 {
		t.Fatalf("ReadProfile = %d/%d statements, want 6/12", got.Covered, got.Total)
	}
	if pct := got.Percent(); math.Abs(pct-50.0) > 1e-9 {
		t.Fatalf("Percent() = %v, want 50.0", pct)
	}
}

func TestReadProfileRejectsMalformedInput(t *testing.T) {
	for name, profile := range map[string]string{
		"missing mode line": "aiboxd/internal/x/a.go:1.1,2.2 4 1\n",
		"bad line":          "mode: set\naiboxd/internal/x/a.go:1.1,2.2 not-a-number 1\n",
		"wrong field count": "mode: set\naiboxd/internal/x/a.go:1.1,2.2 4\n",
		"no statements":     "mode: set\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := covercheck.ReadProfile(strings.NewReader(profile)); err == nil {
				t.Fatalf("ReadProfile(%s) = nil error, want a refusal", name)
			}
		})
	}
}

func TestRunEnforcesTheFloor(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "cover.out")
	const data = "mode: set\naiboxd/internal/x/a.go:1.1,2.2 1 1\naiboxd/internal/x/a.go:3.1,4.2 1 0\n"
	if err := os.WriteFile(profile, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("passes at the floor", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := covercheck.Run([]string{"-profile", profile, "-floor", "50.0"}, &out, &errOut)
		if code != 0 {
			t.Fatalf("Run at floor = %d, want 0 (stdout=%q stderr=%q)", code, out.String(), errOut.String())
		}
		if !strings.Contains(out.String(), "50.0%") || !strings.Contains(out.String(), "floor 50.0%") {
			t.Fatalf("Run output = %q, want the measured total and the floor", out.String())
		}
	})

	t.Run("fails below the floor", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := covercheck.Run([]string{"-profile", profile, "-floor", "50.1"}, &out, &errOut)
		if code != 1 {
			t.Fatalf("Run below floor = %d, want 1 (stdout=%q stderr=%q)", code, out.String(), errOut.String())
		}
		if !strings.Contains(errOut.String(), "50.0%") || !strings.Contains(errOut.String(), "50.1%") {
			t.Fatalf("Run error = %q, want it to name the measured total and the floor", errOut.String())
		}
	})

	t.Run("usage errors exit 2", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if code := covercheck.Run([]string{"-floor", "50"}, &out, &errOut); code != 2 {
			t.Fatalf("Run without -profile = %d, want 2", code)
		}
		missing := filepath.Join(dir, "absent.out")
		out.Reset()
		errOut.Reset()
		if code := covercheck.Run([]string{"-profile", missing, "-floor", "50"}, &out, &errOut); code != 2 {
			t.Fatalf("Run with missing profile = %d, want 2", code)
		}
	})
}
