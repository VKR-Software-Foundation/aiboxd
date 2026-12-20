package config

import (
	"flag"
	"fmt"

	"aiboxd/internal/adapters/inbound/cli/options/model"
	sharedconfig "aiboxd/internal/shared/config"
)

func deliverFileValue(f *flag.Flag, v sharedconfig.Value) error {
	switch typed := f.Value.(type) {
	case *model.DNSValue:
		if v.Kind != sharedconfig.KindArray {
			return fmt.Errorf("%s must be an array of strings, e.g. [\"203.0.113.9\"]", f.Name)
		}
		for _, s := range v.Array {
			if err := typed.Set(s); err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
		}
		model.CarryDNS(typed, model.SourceConfig)
		return nil
	case *model.GIDPolicyValue:
		if v.Kind != sharedconfig.KindString {
			return fmt.Errorf("%s must be a string", f.Name)
		}
		model.SetGIDPolicy(typed, v.Str, model.SourceConfig)
		return nil
	}

	switch v.Kind {
	case sharedconfig.KindString:
		if isIntFlag(f) {
			return fmt.Errorf("%s must be an integer, got the string %q", f.Name, v.Str)
		}
		if err := f.Value.Set(v.Str); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	case sharedconfig.KindInt:
		if !isIntFlag(f) {
			return fmt.Errorf("%s must be a string, got the integer %d", f.Name, v.Int)
		}
		if err := f.Value.Set(fmt.Sprintf("%d", v.Int)); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	case sharedconfig.KindArray:
		return fmt.Errorf("%s does not take an array", f.Name)
	case sharedconfig.KindBool:
		return fmt.Errorf("%s does not take true/false; the accepted keys are the flags of `run`", f.Name)
	}
	if tracked, ok := f.Value.(sharedconfig.Carried); ok {
		tracked.Carried(sharedconfig.SourceConfig)
	}
	return nil
}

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
