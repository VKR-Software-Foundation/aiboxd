package dns

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/model"
)

const (
	dnsFlag = model.DNSFlag
	dnsEnv  = model.DNSEnv

	defaultResolvConfPath = "/etc/resolv.conf"
	systemdResolvedStub   = "127.0.0.53"
)

// DNSFlagName is the -dns flag name.
func DNSFlagName() string { return dnsFlag }

// DNSEnvName is the environment variable consulted when -dns was not passed.
func DNSEnvName() string { return dnsEnv }

// ResolvConfPathVar is the path the PRODUCTION resolver reads, and the one seam a test uses.
var ResolvConfPathVar = defaultResolvConfPath

// SystemdResolvedUpstreamPathVar is the fallback resolv.conf read when the
// primary file names only loopback nameservers.
var SystemdResolvedUpstreamPathVar = "/run/systemd/resolve/resolv.conf"

// ErrSystemdResolvedStub is the NAMED failure for any nameserver in 127.0.0.0/8.
var ErrSystemdResolvedStub = errors.New("a nameserver in 127.0.0.0/8 cannot reach a resolver " +
	"from a sandbox network namespace: " + systemdResolvedStub + " is systemd-resolved's stub, " +
	"which listens only on the HOST's loopback, and every sandbox has its own lo. Point -dns " +
	"at an upstream nameserver instead")

// DNSServerList resolves the guest's nameservers.
func DNSServerList(o *model.Options, resolvConfPath string) ([]string, error) {
	return DNSServerListWithFallback(o, resolvConfPath, "")
}

// DNSServerListWithFallback resolves the guest's nameservers, falling back to
// fallbackPath only when the primary names at least one nameserver and all of
// them are loopback.
func DNSServerListWithFallback(o *model.Options, resolvConfPath, fallbackPath string) ([]string, error) {
	if o.DNS.IsSet {
		return ParseDNSList(o.DNS.Raw, OriginOf(o.DNS.Source))
	}

	if resolvConfPath == "" {
		resolvConfPath = defaultResolvConfPath
	}
	servers, err := nameserversFromResolvConf(resolvConfPath)
	if err != nil {
		return nil, err
	}
	usable := nonLoopbackNameservers(servers)
	if len(servers) > 0 && len(usable) == 0 && fallbackPath != "" {
		if fallbackServers, ferr := nameserversFromResolvConf(fallbackPath); ferr == nil {
			if fbUsable := nonLoopbackNameservers(fallbackServers); len(fbUsable) > 0 {
				return ParseDNSList(fbUsable, fallbackPath)
			}
		}
	}
	if len(usable) == 0 {
		return nil, fmt.Errorf("%s names no usable nameserver (only %s): the "+
			"systemd-resolved stub is reachable only from the host's own network namespace, so a "+
			"guest pointed at it cannot resolve anything. Pass -%s with the upstream nameserver(s) "+
			"the guest should use, set %s, or put dns = [\"...\"] in the config file",
			resolvConfPath, strings.Join(servers, ", "), dnsFlag, dnsEnv)
	}
	return ParseDNSList(usable, resolvConfPath)
}

func nonLoopbackNameservers(servers []string) []string {
	usable := make([]string, 0, len(servers))
	for _, s := range servers {
		ip := net.ParseIP(s)
		if ip != nil && ip.IsLoopback() {
			continue
		}
		usable = append(usable, s)
	}
	return usable
}

// OriginOf names where a refused list came from, for the validation error.
func OriginOf(s model.Source) string {
	switch s {
	case model.SourceFlag:
		return "-" + dnsFlag
	case model.SourceEnv:
		return dnsEnv
	case model.SourceConfig:
		return "the config file's dns"
	}
	return "-" + dnsFlag
}

// ParseDNSList splits, validates and returns the nameservers in source.
func ParseDNSList(source []string, origin string) ([]string, error) {
	var out []string
	for _, entry := range source {
		for _, field := range strings.FieldsFunc(entry, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n'
		}) {
			ip := net.ParseIP(field)
			if ip == nil {
				return nil, fmt.Errorf("%s: %q is not an IP address; each nameserver must be "+
					"one address (hostnames are not accepted: the guest cannot resolve the "+
					"name of its resolver)", origin, field)
			}
			if ip.IsLoopback() {
				return nil, fmt.Errorf("%s: %q: %w", origin, field, ErrSystemdResolvedStub)
			}
			out = append(out, field)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s supplied no nameserver", origin)
	}
	return out, nil
}

func nameserversFromResolvConf(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s to derive the guest's nameserver(s): %w. Pass -%s with "+
			"the upstream nameserver(s) the guest should use, or set %s", path, err, dnsFlag, dnsEnv)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		out = append(out, fields[1])
	}
	return out, nil
}

// RegisterDNSFlag binds -dns onto fs.
func RegisterDNSFlag(fs *flag.FlagSet, target *model.DNSValue) {
	fs.Var(target, dnsFlag,
		"guest nameservers; AIBOXD_DNS falls back")
}
