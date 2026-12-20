package options

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
)

// This file owns ONE decision: which nameserver(s) the guest is given.
//
// It lives in the composition root, not in an adapter, because it is a host and
// deployment decision made once at startup (like -auth-token and -gid-policy),
// and because a bad value must be a STARTUP FAILURE with the flag named rather
// than a guest that boots Ready and cannot resolve.
//
// THE FAILURE MODE THAT PUT THIS HERE: the resolver used to be the hardcoded
// `publicResolver = "1.1.1.1"` (internal/infra/runtime/kata/payload/payload_sandbox.go:14), and the guest's only symptom
// of it being wrong was `wget: bad address 'httpbin.org'` — five rounds of
// debugging a network that was correctly wired. The obvious fix, copying the
// host's resolv.conf, is WORSE: on a systemd-resolved host it holds
// `nameserver 127.0.0.53`, which is the host's loopback stub and is unreachable
// from any network namespace (each has its own lo). That value is therefore a
// NAMED error here, not a silently filtered one.

const (
	// dnsFlag is the flag name: one constant, so a rename cannot leave
	// flag.Visit scanning for a name that no longer exists (which would silently
	// make the host's resolv.conf always win over an explicit flag).
	dnsFlag = "dns"
	// dnsEnv is the environment variable consulted when -dns was not passed.
	// Same precedence shape as AIBOXD_AUTH_TOKEN (ResolveAuthToken) and
	// AIBOXD_GID_POLICY (ResolveGIDPolicy): the flag is consulted only when it
	// was SET.
	dnsEnv = "AIBOXD_DNS"

	// defaultResolvConfPath is where the host's own resolver list is read from
	// when neither the flag nor the variable supplies one.
	//
	// It is the DEFAULT of an injected input, never a constant read inside the
	// resolver: dnsServerList takes the path as an argument so the derivation is
	// testable without this host's /etc/resolv.conf, which on a
	// systemd-resolved host is the one file that must NOT be forwarded.
	defaultResolvConfPath = "/etc/resolv.conf"

	// systemdResolvedStub is the address systemd-resolved listens on. It is
	// named because the refusal message has to name it: an operator who sees
	// "invalid address" looks for a typo, not for a namespace.
	systemdResolvedStub = "127.0.0.53"
)

// DNSFlagName is the -dns flag name.
func DNSFlagName() string { return dnsFlag }

// DNSEnvName is the environment variable consulted when -dns was not passed.
func DNSEnvName() string { return dnsEnv }

// ResolvConfPathVar is the path the PRODUCTION resolver reads, and the one seam a
// test uses to state which host it is on.
//
// It exists because the two callers that wire a backend (daemonMain and the
// sandbox group) have no argv to take a path from, and a test that exercises them
// end to end would otherwise be bound to THIS host's /etc/resolv.conf: on a
// systemd-resolved host every such test failed inside the stub refusal, which is
// a fact about the machine rather than about the code. A test that cares about
// the derivation itself still passes its own path to dnsServerList, which takes it
// as an argument (TestDNSDoesNotDependOnTheRealResolvConf).
//
// The binary never reassigns it.
var ResolvConfPathVar = defaultResolvConfPath

// ErrSystemdResolvedStub is the NAMED failure for any nameserver in
// 127.0.0.0/8.
//
// It is a sentinel so the refusal is assertable by identity (errors.Is) and not
// only by matching text, and so every call site that produces it — the flag, the
// environment, the derived file — reports the SAME failure. The tests pin those
// three sources for exactly that reason: a validation that only covers the flag
// would leave the deployment path (the environment) free to hand the guest a
// resolver that cannot work.
var ErrSystemdResolvedStub = errors.New("a nameserver in 127.0.0.0/8 cannot reach a resolver " +
	"from a sandbox network namespace: " + systemdResolvedStub + " is systemd-resolved's stub, " +
	"which listens only on the HOST's loopback, and every sandbox has its own lo. Point -dns " +
	"at an upstream nameserver instead")

// dnsValue accumulates -dns: it accepts one or more addresses, comma-separated
// or by repetition, and it keeps them in the order given.
//
// A plain fs.StringVar would keep only the LAST occurrence, which silently drops
// the fallback resolvers an operator listed first. The order is load-bearing at
// the guest: resolv.conf is tried front to back.
type dnsValue struct {
	// raw is what was supplied, unparsed, so validation happens once, in
	// dnsServerList, with the same message for the flag, the variable and the
	// config file.
	raw []string
	// set records that a source supplied the value — by parsing the flag, by the
	// environment, or by the config file. An explicit empty value is still a
	// refusal rather than a request to fall back (same rule as -auth-token).
	set bool
	// source is which of the three set it, so dnsServerList can tell the
	// operator WHERE a refused list came from.
	source source
}

// String is what `-help` prints for the current value.
func (d *dnsValue) String() string {
	if d == nil {
		return ""
	}
	return strings.Join(d.raw, ",")
}

// Set records one occurrence of -dns.
//
// It REPLACES the accumulated list when the previous value came from a LOWER rung.
// That is the precedence rule expressed at the flag: the environment and the config
// file each supply the whole list, so the first -dns after either must discard it
// rather than append, or `-dns=198.51.100.7` over `AIBOXD_DNS=192.0.2.80` would
// parse as BOTH. A second -dns does append — that is the documented repetition
// ("comma-separated or repeated"), and it comes from the SAME rung.
func (d *dnsValue) Set(v string) error {
	if d.source < sourceFlag {
		d.raw = nil
	}
	d.set = true
	d.source = sourceFlag
	d.raw = append(d.raw, v)
	return nil
}

// carried records that a non-flag source supplied the value.
func (d *dnsValue) carried(s source) {
	d.set = true
	d.source = s
}

// carriedList replaces the accumulated list with one a non-flag source supplied.
// The environment and the config file each specify the WHOLE list, so they replace
// rather than append: appending would let a single AIBOXD_DNS value join a list
// built by two -dns flags, which nobody wrote.
func (d *dnsValue) carriedList(list []string, s source) {
	d.set = true
	d.source = s
	d.raw = append([]string(nil), list...)
}

// dnsServerList resolves the guest's nameservers: the value the precedence chain
// selected (-dns flag, else AIBOXD_DNS, else the config file), otherwise the
// host's resolv.conf at resolvConfPath.
//
// Selection is resolveConfig's; this function VALIDATES and, on the documented
// default path, derives. Every source goes through the SAME validation
// (parseDNSList), so the stub is refused identically from all of them.
//
// The "nothing usable remains" case is an ERROR that names the flag, not an
// empty list: a sandbox with DNS pointing at an unreachable stub (or at nothing)
// is a broken sandbox that looks healthy, which is the worst of both. On this
// host the derived file IS the stub, so the message is the one an operator is
// most likely to see first.
func (o *Options) DNSServerList(resolvConfPath string) ([]string, error) {
	return o.dnsServerList(resolvConfPath)
}

// dnsServerList is the derivation itself.
func (o *Options) dnsServerList(resolvConfPath string) ([]string, error) {
	// Step 1 and 2: whatever the chain selected.
	if o.dns.set {
		return parseDNSList(o.dns.raw, originOf(o.dns.source))
	}

	// Step 3: derive from the host.
	if resolvConfPath == "" {
		resolvConfPath = defaultResolvConfPath
	}
	servers, err := nameserversFromResolvConf(resolvConfPath)
	if err != nil {
		return nil, err
	}
	usable := make([]string, 0, len(servers))
	for _, s := range servers {
		ip := net.ParseIP(s)
		if ip != nil && ip.IsLoopback() {
			// The stub (and every other 127.0.0.0/8 address) is the host's
			// resolver, not the guest's. Skipping it here rather than failing is
			// deliberate: the file is the host's, and the operator did not write
			// it for the guest. If NOTHING else is left, the error below says so.
			continue
		}
		usable = append(usable, s)
	}
	if len(usable) == 0 {
		return nil, fmt.Errorf("%s names no usable nameserver (only %s): the "+
			"systemd-resolved stub is reachable only from the host's own network namespace, so a "+
			"guest pointed at it cannot resolve anything. Pass -%s with the upstream nameserver(s) "+
			"the guest should use, set %s, or put dns = [\"...\"] in the config file",
			resolvConfPath, strings.Join(servers, ", "), dnsFlag, dnsEnv)
	}
	return parseDNSList(usable, resolvConfPath)
}

// originOf names where a refused list came from, for the validation error. It is
// the source the chain recorded, never a guess about the value: a list equal to the
// environment's must still be reported as the environment's if that is who set it.
func originOf(s source) string {
	switch s {
	case sourceFlag:
		return "-" + dnsFlag
	case sourceEnv:
		return dnsEnv
	case sourceConfig:
		return "the config file's dns"
	}
	return "-" + dnsFlag
}

// parseDNSList splits, validates and returns the nameservers in source.
//
// source names where the values came from, so a rejection points at the flag or
// the file rather than at "a nameserver".
func parseDNSList(source []string, origin string) ([]string, error) {
	var out []string
	for _, entry := range source {
		// Comma-separated on the command line, whitespace-separated from an
		// environment variable ("a b") — both are what an operator would
		// naturally write, and neither splits an IPv6 literal because that
		// contains only ':'.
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

// nameserversFromResolvConf returns the `nameserver` values of a resolv.conf, in
// file order.
//
// It does NOT filter: dnsServerList decides what is usable, so the "nothing
// usable" error can report what the file actually said. Reading the file is the
// only I/O in this file, and the path is a parameter so no test reads the real
// one.
func nameserversFromResolvConf(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s to derive the guest's nameserver(s): %w. Pass -%s with "+
			"the upstream nameserver(s) the guest should use, or set %s", path, err, dnsFlag, dnsEnv)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		// A resolv.conf comment runs to the end of the line, and the directive
		// is the first field: "nameserver 203.0.113.9 # uplink".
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

// registerDNSFlag binds -dns onto fs. It is separate from registerFlags only so
// the flag's parsing shape (accumulating, comma-splitting) is declared next to
// its resolution and validation.
func RegisterDNSFlag(fs *flag.FlagSet, target *dnsValue) {
	fs.Var(target, dnsFlag,
		"guest nameservers; AIBOXD_DNS falls back")
}
