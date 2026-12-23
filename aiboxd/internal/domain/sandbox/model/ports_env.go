package model

import (
	"fmt"
	"sort"
	"strings"
)

// ValidatePorts refuses any port outside the TCP/UDP range 1..65535, naming
// the offending value.
func ValidatePorts(ports []int) error {
	for _, p := range ports {
		if p < 1 || p > 65535 {
			return fmt.Errorf("%w: %d is not a port in 1..65535", ErrInvalidPort, p)
		}
	}
	return nil
}

// Ports returns a copy of the declared ports.
func (s *Sandbox) Ports() []int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.ports) == 0 {
		return nil
	}
	out := make([]int, len(s.ports))
	copy(out, s.ports)
	return out
}

// Env returns a copy of the declared environment.
func (s *Sandbox) Env() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneEnv(s.env)
}

// SetPorts replaces the port declaration through the mutation path so
// persistence observers fire. An empty slice clears it.
func (s *Sandbox) SetPorts(ports []int) error {
	if err := ValidatePorts(ports); err != nil {
		return err
	}
	return s.mutate(func() error {
		if len(ports) == 0 {
			s.ports = nil
			return nil
		}
		cp := make([]int, len(ports))
		copy(cp, ports)
		s.ports = cp
		return nil
	})
}

// SetEnv replaces the environment through the mutation path so persistence
// observers fire. An empty map clears it.
func (s *Sandbox) SetEnv(env map[string]string) {
	_ = s.mutate(func() error {
		s.env = cloneEnv(env)
		return nil
	})
}

func cloneEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	return out
}

// MergeEnv overlays overrides (KEY=VALUE entries) on base and returns the
// result as sorted KEY=VALUE entries. An override wins on a duplicate key; an
// empty result is nil.
func MergeEnv(base map[string]string, overrides []string) []string {
	merged := make(map[string]string, len(base)+len(overrides))
	for k, v := range base {
		merged[k] = v
	}
	for _, entry := range overrides {
		k, v := entry, ""
		if i := strings.IndexByte(entry, '='); i >= 0 {
			k, v = entry[:i], entry[i+1:]
		}
		merged[k] = v
	}
	if len(merged) == 0 {
		return nil
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}
