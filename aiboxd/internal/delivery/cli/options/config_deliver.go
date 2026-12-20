package options

import (
	"flag"
	"fmt"

	"aiboxd/internal/shared/config"
)

// This file is the RULE that delivers one config-file value to the flag it names:
// a *dnsValue takes an array and is told the FILE supplied it, a *GIDPolicyValue
// takes a string, and everything else is set with the text the flag would have been
// given, after a kind check against its declared zero value.
//
// It is separate from config.go because it is the one place a file value becomes a
// flag value, and the kind rules read as a unit.

// deliverFileValue is the original applyKey, unchanged in behaviour: a *dnsValue
// takes an array and is told the FILE supplied it, a *GIDPolicyValue takes a
// string, and everything else is set with the text the flag would have been given,
// after a kind check against its declared zero value.
func deliverFileValue(f *flag.Flag, v config.Value) error {
	switch typed := f.Value.(type) {
	case *dnsValue:
		if v.Kind != config.KindArray {
			return fmt.Errorf("%s must be an array of strings, e.g. [\"203.0.113.9\"]", f.Name)
		}
		for _, s := range v.Array {
			if err := typed.Set(s); err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
		}
		// Set recorded sourceFlag; the file is what actually set it.
		typed.carried(sourceConfig)
		return nil
	case *GIDPolicyValue:
		if v.Kind != config.KindString {
			return fmt.Errorf("%s must be a string", f.Name)
		}
		typed.set(v.Str, sourceConfig)
		return nil
	}

	switch v.Kind {
	case config.KindString:
		if isIntFlag(f) {
			return fmt.Errorf("%s must be an integer, got the string %q", f.Name, v.Str)
		}
		if err := f.Value.Set(v.Str); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	case config.KindInt:
		if !isIntFlag(f) {
			return fmt.Errorf("%s must be a string, got the integer %d", f.Name, v.Int)
		}
		if err := f.Value.Set(fmt.Sprintf("%d", v.Int)); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	case config.KindArray:
		return fmt.Errorf("%s does not take an array", f.Name)
	case config.KindBool:
		return fmt.Errorf("%s does not take true/false; the accepted keys are the flags of `run`", f.Name)
	}
	if tracked, ok := f.Value.(carriedValue); ok {
		tracked.Carried(sourceConfig)
	}
	return nil
}

// isIntFlag reports whether f was registered as an integer, by asking its declared
// zero value. flag has no type query, and the alternative — a table of integer flag
// names — is exactly the second list that drifts.
func isIntFlag(f *flag.Flag) bool {
	v, ok := f.Value.(interface{ Get() any })
	if !ok {
		return false
	}
	switch v.Get().(type) {
	case int, int64, uint, uint64:
		return true
	}
	return false
}
