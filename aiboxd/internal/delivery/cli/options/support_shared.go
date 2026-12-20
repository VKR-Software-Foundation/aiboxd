package options

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"aiboxd/internal/shared/config"
) // This file is the SHARED support every verb package and the root dispatcher
// draw on: the usage error format, the exit-code decision, the sentinel that
// marks a command-line fault, and the flag defaults a page needs.
//
// It lives in options because options is the one package every verb imports;
// putting these here is what keeps a verb from importing another verb (or the
// root) just to reach the exit-code discipline.

// UsageError prints the usage refusal and returns the usage exit code.
//
// `what` is the offending token, quoted so a typo is visible. It is printed on
// STDERR because it was not asked for: stdout is for output a pipe would want.
func UsageError(stderr io.Writer, what, why string) int {
	if what != "" {
		if why != "" {
			fmt.Fprintf(stderr, "aiboxd: %s: %s\n\n", what, why)
		} else {
			fmt.Fprintf(stderr, "aiboxd: no such command %q\n\n", what)
		}
	}
	fmt.Fprint(stderr, UsageText())
	return ExitUsage
}

// ErrUsage marks an error that is the COMMAND LINE's fault, so the dispatcher
// can answer with exit 2 rather than 1.
//
// It IS internal/shared/config's sentinel, not a second one: the configuration chain is
// what parses flags, so its refusals (an unknown flag, a stray argument) are the
// commonest usage errors this package ever sees. Two distinct sentinels would
// make errors.Is miss across the boundary and a mistyped flag would exit 1.
var ErrUsage = config.UsageError

// UsageErr wraps err so ExitFor reports it as a usage failure.
func UsageErr(err error) error { return fmt.Errorf("%w: %v", ErrUsage, err) }

// ExitFor prints err and returns the exit code its kind calls for: 2 when the
// COMMAND LINE was wrong (an unknown flag, a stray argument), 1 when the command
// ran and failed (a missing asset, a refused bind).
//
// The distinction is decided once, here, from the error's identity, so no
// command can return 2 for a failure or 1 for a typo by accident.
func ExitFor(stderr io.Writer, err error) int {
	if errors.Is(err, ErrUsage) {
		fmt.Fprintf(stderr, "aiboxd: %v\n", err)
		return ExitUsage
	}
	fmt.Fprintf(stderr, "FAILED: %v\n", err)
	return ExitFail
}

// Fail is the one OPERATIONAL failure format: "FAILED: <err>" on stderr, exit 1.
func Fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "FAILED: %v\n", err)
	return ExitFail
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

// FlagList is the daemon's flags, so requiredness can be decided from the
// registration (the default) rather than from a second list of names.
func FlagList() []*flag.Flag {
	fs := NewFlagSet()
	RegisterFlags(fs)
	var out []*flag.Flag
	fs.VisitAll(func(f *flag.Flag) { out = append(out, f) })
	return out
}

// NewFlagSetOptions is the options a flag set registered by registerFlags
// parsed, used to ask the real backend which paths it needs.
func NewFlagSetOptions() *Options {
	o := RegisterFlags(NewFlagSet())
	// The four asset paths have no registration-time default; they are absolute
	// only after resolution, so a caller asking "does this flag have a usable
	// default" must see the resolved value, not the empty one.
	_ = o.ResolveDefaultAssets()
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

// descriptionBudget is how many characters of a flag's description fit before
// the OPTIONS column, and therefore the point past which a description is prose
// rather than a phrase.
const descriptionBudget = 60

// CheckDescription reports what is wrong with a flag's one-line description, or
// "" when it is still a phrase. It lives beside the renderer so the budget and
// the banned patterns have one definition, and the tests assert through it.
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
