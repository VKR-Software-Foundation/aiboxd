package tests

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/options/dns"
)

func writeResolvConf(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// TestDNSDefaultPathsAreConstants: the production resolv.conf paths are
// read-only accessors, not mutable package globals.
func TestDNSDefaultPathsAreConstants(t *testing.T) {
	if got := options.DefaultResolvConfPath(); got != "/etc/resolv.conf" {
		t.Errorf("options.DefaultResolvConfPath() = %q, want /etc/resolv.conf", got)
	}
	if got := dns.DefaultResolvConfPath(); got != "/etc/resolv.conf" {
		t.Errorf("dns.DefaultResolvConfPath() = %q, want /etc/resolv.conf", got)
	}
	if got := options.SystemdResolvedUpstreamPath(); got != "/run/systemd/resolve/resolv.conf" {
		t.Errorf("options.SystemdResolvedUpstreamPath() = %q, want /run/systemd/resolve/resolv.conf", got)
	}
	if got := dns.SystemdResolvedUpstreamPath(); got != "/run/systemd/resolve/resolv.conf" {
		t.Errorf("dns.SystemdResolvedUpstreamPath() = %q, want /run/systemd/resolve/resolv.conf", got)
	}
}

// TestDNSServerListTakesBothPathsExplicitly: the primary and fallback paths
// are parameters, so a test never redirects a package global.
func TestDNSServerListTakesBothPathsExplicitly(t *testing.T) {
	o, _, err := options.ResolveConfig(nil, nil, nil)
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}

	t.Run("usable primary wins over usable fallback", func(t *testing.T) {
		primary := writeResolvConf(t, "nameserver 203.0.113.9\n")
		fallback := writeResolvConf(t, "nameserver 198.51.100.53\n")
		got, err := o.DNSServerList(primary, fallback)
		if err != nil {
			t.Fatalf("DNSServerList: %v", err)
		}
		if want := []string{"203.0.113.9"}; !reflect.DeepEqual(got, want) {
			t.Errorf("dns = %v, want %v", got, want)
		}
	})

	t.Run("loopback primary falls back to the given fallback", func(t *testing.T) {
		primary := writeResolvConf(t, "nameserver 127.0.0.53\n")
		fallback := writeResolvConf(t, "nameserver 198.51.100.53\n")
		got, err := o.DNSServerList(primary, fallback)
		if err != nil {
			t.Fatalf("DNSServerList: %v", err)
		}
		if want := []string{"198.51.100.53"}; !reflect.DeepEqual(got, want) {
			t.Errorf("dns = %v, want %v", got, want)
		}
	})

	t.Run("empty fallback disables the fallback", func(t *testing.T) {
		primary := writeResolvConf(t, "nameserver 127.0.0.53\n")
		_, err := o.DNSServerList(primary, "")
		if err == nil || !strings.Contains(err.Error(), "names no usable nameserver") {
			t.Errorf("DNSServerList(loopback, \"\") err = %v, want a no-usable-nameserver error", err)
		}
	})
}
