package flags

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/model"
)

// ExitFor prints err and returns the exit code its kind calls for.
func ExitFor(stderr io.Writer, err error) int {
	if errors.Is(err, model.ErrUsage) {
		fmt.Fprintf(stderr, "aiboxd: %v\n", err)
		return model.ExitUsage
	}
	fmt.Fprintf(stderr, "FAILED: %v\n", err)
	return model.ExitFail
}

// Fail is the one OPERATIONAL failure format: "FAILED: <err>" on stderr, exit 1.
func Fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "FAILED: %v\n", err)
	return model.ExitFail
}

// FlagDefault is one flag's registered default, or "" for no such flag.
func FlagDefault(name string) string {
	for _, f := range FlagList() {
		if f.Name == name {
			return f.DefValue
		}
	}
	return ""
}

// FlagList is the daemon's flags.
func FlagList() []*flag.Flag {
	fs := NewFlagSet()
	RegisterFlags(fs)
	var out []*flag.Flag
	fs.VisitAll(func(f *flag.Flag) { out = append(out, f) })
	return out
}

// NewFlagSetOptions is the options a flag set registered by RegisterFlags parsed.
func NewFlagSetOptions() *model.Options {
	o := RegisterFlags(NewFlagSet())
	_ = assets.ResolveDefaultAssets(o)
	return o
}

func hasBannedProse(text string) bool {
	for _, banned := range []string{"DELIBERATELY", "REQUIRED", "MANDATORY"} {
		if strings.Contains(text, banned) {
			return true
		}
	}
	return strings.ContainsAny(text, "\u2014\u2013")
}

const descriptionBudget = 60

// CheckDescription reports what is wrong with a flag's one-line description, or "".
func CheckDescription(name, desc string) string {
	if hasBannedProse(desc) || strings.Contains(desc, ". ") || strings.HasSuffix(desc, ".") {
		return "flag -" + name + " describes more than one clause: " + desc
	}
	if n := len(desc); n > descriptionBudget {
		return "flag -" + name + " description is " + strconv.Itoa(n) +
			" characters, budget " + strconv.Itoa(descriptionBudget) + ": " + desc
	}
	return ""
}
