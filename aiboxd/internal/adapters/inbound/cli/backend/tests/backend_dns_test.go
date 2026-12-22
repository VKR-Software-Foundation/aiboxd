package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// This file is the resolver half of egress: -dns, its AIBOXD_DNS fallback and
// the derivation from the host's /etc/resolv.conf.
//
// THE FAILURE IT EXISTS FOR: the guest was configured with a hardcoded
// 1.1.1.1 (internal/adapters/outbound/runtime/kata/payload/payload_sandbox.go:14), so the resolver was unreachable-or-not by luck
// and the only symptom was `wget: bad address 'httpbin.org'` five rounds in.
// The obvious "fix" — copy the host's resolv.conf — is WORSE on this host,
// where it holds `nameserver 127.0.0.53`: systemd-options.ResolveConfig's stub listens on
// the host's loopback and every network namespace has its own, so a guest
// pointed at it resolves nothing while looking perfectly configured. That is
// why the stub is a NAMED error here rather than a silently filtered value.

// resolveDNSForTest resolves the guest resolver the way main does, from argv
// and the environment.
//
// It goes through options.ResolveConfig, the single resolver the daemon uses, for the
// same reason resolveAuthTokenForTest does: "was -dns set?" is the registered
// flag's own state, and the flag, the environment and the file must be options.ResolveConfig
// in one place or a test measures a chain the binary does not have. The
// resolv.conf is never the host's: resolvConfPath is injected, which is what
// makes derivation testable at all (and what keeps this test green on a host with
// no resolv.conf at all).
func resolveDNSForTest(t *testing.T, env, resolvConfPath string, args ...string) ([]string, error) {
	t.Helper()
	return resolveDNSWithFallbackForTest(t, env, resolvConfPath, "", args...)
}

// resolveDNSWithFallbackForTest is resolveDNSForTest with an explicit fallback
// resolv.conf path. An empty fallbackPath isolates the seam to a missing temp
// file so this host's real /run/systemd/resolve/resolv.conf cannot leak in.
func resolveDNSWithFallbackForTest(t *testing.T, env, resolvConfPath, fallbackPath string, args ...string) ([]string, error) {
	t.Helper()
	if fallbackPath == "" {
		fallbackPath = filepath.Join(t.TempDir(), "resolv.conf")
	}
	t.Cleanup(options.SetTestSystemdResolvedUpstreamPath(fallbackPath))
	o, _, err := options.ResolveConfig(nil, args, testhelp.EnvLookup(map[string]string{options.DNSEnvName(): env}))
	if err != nil {
		return nil, err
	}
	return o.DNSServerList(resolvConfPath)
}

// writeResolvConf writes a resolv.conf-shaped file into a temp dir and returns
// its path.
func writeResolvConf(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// --- precedence: flag, then env, then the host ------------------------------

// TestDNSFlagWinsOverEnvAndHost is resolution step 1.
//
// MUTATION it exists to catch: reading the environment before the flag (or
// deriving always, ignoring both). Either mutation makes the list below the
// env's or the resolv.conf's, and the assertion on `got` goes red.
//
// The host's resolv.conf here holds a DIFFERENT usable server on purpose: if
// the flag were dropped, the derived value would still be non-empty and a
// sloppier test would pass.
func TestDNSFlagWinsOverEnvAndHost(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 203.0.113.9\n")
	got, err := resolveDNSForTest(t, "192.0.2.80", conf, "-dns=198.51.100.7")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"198.51.100.7"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want the flag's %v; the flag must win over %s and over the "+
			"host's resolv.conf", got, want, options.DNSEnvName())
	}
}

// TestDNSEnvWinsOverHost is resolution step 2.
//
// MUTATION: always deriving from resolv.conf (dropping the env step). The result
// becomes 203.0.113.9 and the assertion reddens.
func TestDNSEnvWinsOverHost(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 203.0.113.9\n")
	got, err := resolveDNSForTest(t, "192.0.2.80 192.0.2.81", conf)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"192.0.2.80", "192.0.2.81"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want %s's %v", got, options.DNSEnvName(), want)
	}
}

// TestDNSIsDerivedFromTheHostWhenNeitherIsGiven is resolution step 3.
//
// MUTATION: returning an error (or an empty list) when no flag and no env were
// given, i.e. requiring -dns explicitly. Derivation is the default the
// operator asked for: a working host should produce a working guest with no
// flags at all.
func TestDNSIsDerivedFromTheHostWhenNeitherIsGiven(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 203.0.113.9\nnameserver 203.0.113.10\n")
	got, err := resolveDNSForTest(t, "", conf)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"203.0.113.9", "203.0.113.10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want the host's nameservers %v in order", got, want)
	}
}

// --- the stub is a named error, from every source ---------------------------

// TestDNSRejectsTheSystemdResolvedStubFromTheFlag: an explicit -dns of the stub
// is refused at startup.
//
// MUTATION: removing the validation (or filtering the stub out of the FLAG
// silently). Filtering would turn this into an empty list that starts a sandbox
// with no resolver at all; accepting it starts one that cannot resolve. Both
// are broken sandboxes that look healthy, so this must be a REFUSAL.
func TestDNSRejectsTheSystemdResolvedStubFromTheFlag(t *testing.T) {
	_, err := resolveDNSForTest(t, "", "", "-dns=127.0.0.53")
	if err == nil {
		t.Fatal("-dns=127.0.0.53 was accepted; that is systemd-options.ResolveConfig's stub, bound to " +
			"the host's loopback and unreachable from a sandbox network namespace")
	}
	if !errors.Is(err, options.ErrSystemdResolvedStub) {
		t.Fatalf("err = %v, want it to wrap options.ErrSystemdResolvedStub: the operator needs the "+
			"failure NAMED, not a generic \"invalid address\"", err)
	}
	assertStubMessageNamesTheNamespace(t, err)
}

// TestDNSRejectsTheSystemdResolvedStubFromTheEnv: the same refusal from
// AIBOXD_DNS. A deployment that sets the variable is exactly the case that
// would otherwise be discovered by a guest's failed name lookup.
//
// MUTATION: validating only the flag (e.g. checking o.DNSList() before the env
// fallback). The env path then reaches the guest and this goes red.
func TestDNSRejectsTheSystemdResolvedStubFromTheEnv(t *testing.T) {
	_, err := resolveDNSForTest(t, "127.0.0.53", "")
	if !errors.Is(err, options.ErrSystemdResolvedStub) {
		t.Fatalf("AIBOXD_DNS=127.0.0.53: err = %v, want options.ErrSystemdResolvedStub", err)
	}
	assertStubMessageNamesTheNamespace(t, err)
}

// TestDNSRejectsTheSystemdResolvedStubFromAnyAddressInAList: the stub is
// refused even when it is one of several, so a copied resolv.conf cannot smuggle
// it in half-valid.
//
// MUTATION: validating only the FIRST address.
func TestDNSRejectsTheSystemdResolvedStubFromAnyAddressInAList(t *testing.T) {
	_, err := resolveDNSForTest(t, "", "", "-dns=203.0.113.9,127.0.0.53")
	if !errors.Is(err, options.ErrSystemdResolvedStub) {
		t.Fatalf("-dns=203.0.113.9,127.0.0.53: err = %v, want options.ErrSystemdResolvedStub: a list "+
			"carrying the stub is still a guest that cannot resolve", err)
	}
}

// TestDNSDerivationSkipsTheSystemdResolvedStub is the derivation half of the
// same rule.
//
// MUTATION: removing the stub skip from the derivation — the derived list then
// begins with 127.0.0.53, exactly the value that cannot work, and the
// assertion on `got` reddens. (This is the mutation the brief names: derivation
// must not forward the stub.)
func TestDNSDerivationSkipsTheSystemdResolvedStub(t *testing.T) {
	conf := writeResolvConf(t, strings.Join([]string{
		"# Generated by NetworkManager",
		"nameserver 127.0.0.53",
		"nameserver 203.0.113.9",
		"",
	}, "\n"))
	got, err := resolveDNSForTest(t, "", conf)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"203.0.113.9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want %v: the systemd-options.ResolveConfig stub on 127.0.0.53 is bound to the "+
			"host's loopback and cannot be reached from a sandbox network namespace", got, want)
	}
}

// TestDNSDerivationSkipsEveryLoopbackAddress: the skip is the whole 127.0.0.0/8,
// not one literal. A host whose resolver is 127.0.0.1 is just as unreachable
// from the namespace.
//
// MUTATION: skipping only "127.0.0.53" by string comparison. 127.0.0.1 and
// 127.0.1.1 then survive into the guest and this reddens.
func TestDNSDerivationSkipsEveryLoopbackAddress(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.1\nnameserver 127.10.20.30\nnameserver 203.0.113.9\n")
	got, err := resolveDNSForTest(t, "", conf)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if want := []string{"203.0.113.9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want %v: no 127.0.0.0/8 address can reach a resolver from a "+
			"sandbox namespace", got, want)
	}
}

// TestDNSDerivationOfAStubOnlyResolvConfIsAStartupError is the "nothing usable
// remains" case, and it is the shape of THIS host.
//
// MUTATION: returning an empty list (an unconfigured sandbox that boots Ready
// and fails at the first name lookup), or falling back to a hardcoded public
// resolver (a default the operator did not choose, and the very design this
// change removes).
func TestDNSDerivationOfAStubOnlyResolvConfIsAStartupError(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.53\n")
	got, err := resolveDNSForTest(t, "", conf)
	if err == nil {
		t.Fatalf("a resolv.conf naming only the stub yielded %v and no error; a sandbox with "+
			"DNS pointing at an unreachable stub is a broken sandbox that looks healthy", got)
	}
	assertDNSStartupErrorNamesTheFix(t, err)
}

// TestDNSDerivationOfAnEmptyResolvConfIsAStartupError is the same refusal with no
// candidate at all (an empty file, or comments only).
//
// MUTATION: treating "no nameserver lines" as "fine, use nothing".
func TestDNSDerivationOfAnEmptyResolvConfIsAStartupError(t *testing.T) {
	conf := writeResolvConf(t, "# nothing here\n")
	if _, err := resolveDNSForTest(t, "", conf); err == nil {
		t.Fatal("an empty resolv.conf was accepted; the guest would have no resolver")
	} else {
		assertDNSStartupErrorNamesTheFix(t, err)
	}
}

// TestDNSDerivationOfAMissingResolvConfIsAStartupError: a host with no
// /etc/resolv.conf must fail startup naming the file, not panic and not proceed.
//
// MUTATION: ignoring the read error.
func TestDNSDerivationOfAMissingResolvConfIsAStartupError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "resolv.conf")
	_, err := resolveDNSForTest(t, "", missing)
	if err == nil {
		t.Fatal("a missing resolv.conf was accepted")
	}
	assertDNSStartupErrorNamesTheFix(t, err)
}

// --- systemd-resolved upstream fallback ------------------------------------

// TestDNSDerivationFallsBackToTheSystemdResolvedUpstreamFile: a primary
// resolv.conf holding only the stub falls back to the upstream file.
func TestDNSDerivationFallsBackToTheSystemdResolvedUpstreamFile(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.53\n")
	fallback := writeResolvConf(t, "nameserver 212.230.135.2\nnameserver 212.230.135.1\n")
	got, err := resolveDNSWithFallbackForTest(t, "", conf, fallback)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"212.230.135.2", "212.230.135.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want the systemd-resolved upstream nameservers %v", got, want)
	}
}

// TestDNSDerivationFallbackSkipsLoopbackEntries: the fallback file is filtered
// the same way as the primary; loopback entries never reach the guest.
func TestDNSDerivationFallbackSkipsLoopbackEntries(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.53\n")
	fallback := writeResolvConf(t, "nameserver 127.0.0.1\nnameserver 198.51.100.53\nnameserver 127.0.0.53\n")
	got, err := resolveDNSWithFallbackForTest(t, "", conf, fallback)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"198.51.100.53"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want only the non-loopback fallback entry %v", got, want)
	}
}

// TestDNSDerivationFallbackLoopbackOnlyKeepsThePrimaryStubError: a fallback
// that also names only loopback must not mask the primary error wording.
func TestDNSDerivationFallbackLoopbackOnlyKeepsThePrimaryStubError(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.53\n")
	fallback := writeResolvConf(t, "nameserver 127.0.0.1\nnameserver 127.0.0.53\n")
	got, err := resolveDNSWithFallbackForTest(t, "", conf, fallback)
	if err == nil {
		t.Fatalf("loopback-only fallback yielded %v and no error", got)
	}
	assertPrimaryStubError(t, err, conf, []string{"127.0.0.53"})
	if strings.Contains(err.Error(), fallback) {
		t.Errorf("error %q names the fallback file %q; the primary error must not be masked", err, fallback)
	}
}

// TestDNSDerivationMissingFallbackKeepsThePrimaryStubError: a missing fallback
// file returns the primary stub-only error, not the fallback read error.
func TestDNSDerivationMissingFallbackKeepsThePrimaryStubError(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.53\n")
	missing := filepath.Join(t.TempDir(), "resolv.conf")
	got, err := resolveDNSWithFallbackForTest(t, "", conf, missing)
	if err == nil {
		t.Fatalf("missing fallback yielded %v and no error", got)
	}
	assertPrimaryStubError(t, err, conf, []string{"127.0.0.53"})
	if strings.Contains(err.Error(), missing) {
		t.Errorf("error %q names the missing fallback file %q; the primary error must not be masked", err, missing)
	}
}

// TestDNSDerivationDoesNotFallBackWhenPrimaryIsEmptyOrMissing: fallback is
// triggered only when the primary had >=1 nameserver, all loopback.
func TestDNSDerivationDoesNotFallBackWhenPrimaryIsEmptyOrMissing(t *testing.T) {
	fallback := writeResolvConf(t, "nameserver 198.51.100.53\n")
	t.Run("empty", func(t *testing.T) {
		conf := writeResolvConf(t, "# nothing here\n")
		got, err := resolveDNSWithFallbackForTest(t, "", conf, fallback)
		if err == nil {
			t.Fatalf("empty primary fell back to %v", got)
		}
		assertDNSStartupErrorNamesTheFix(t, err)
		if !strings.Contains(err.Error(), conf) {
			t.Errorf("error %q does not name the primary path %q", err, conf)
		}
	})
	t.Run("missing", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "resolv.conf")
		got, err := resolveDNSWithFallbackForTest(t, "", missing, fallback)
		if err == nil {
			t.Fatalf("missing primary fell back to %v", got)
		}
		assertDNSStartupErrorNamesTheFix(t, err)
		if !strings.Contains(err.Error(), missing) {
			t.Errorf("error %q does not name the primary path %q", err, missing)
		}
	})
}

// TestDNSDerivationUsesPrimaryWhenItHasAUsableNameserver: a mixed primary with
// at least one non-loopback entry never consults the fallback.
func TestDNSDerivationUsesPrimaryWhenItHasAUsableNameserver(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.53\nnameserver 203.0.113.9\n")
	fallback := writeResolvConf(t, "nameserver 198.51.100.53\n")
	got, err := resolveDNSWithFallbackForTest(t, "", conf, fallback)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"203.0.113.9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want the primary's usable %v, not the fallback", got, want)
	}
}

// TestDNSExplicitLoopbackIsRefusedDespiteAUsableFallback: an explicit loopback
// from -dns, AIBOXD_DNS or config is refused even when the fallback is usable.
func TestDNSExplicitLoopbackIsRefusedDespiteAUsableFallback(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 127.0.0.53\n")
	fallback := writeResolvConf(t, "nameserver 198.51.100.53\n")
	t.Run("flag", func(t *testing.T) {
		_, err := resolveDNSWithFallbackForTest(t, "", conf, fallback, "-dns=127.0.0.53")
		if !errors.Is(err, options.ErrSystemdResolvedStub) {
			t.Fatalf("-dns=127.0.0.53: err = %v, want options.ErrSystemdResolvedStub", err)
		}
		assertStubMessageNamesTheNamespace(t, err)
	})
	t.Run("env", func(t *testing.T) {
		_, err := resolveDNSWithFallbackForTest(t, "127.0.0.53", conf, fallback)
		if !errors.Is(err, options.ErrSystemdResolvedStub) {
			t.Fatalf("AIBOXD_DNS=127.0.0.53: err = %v, want options.ErrSystemdResolvedStub", err)
		}
		assertStubMessageNamesTheNamespace(t, err)
	})
	t.Run("config", func(t *testing.T) {
		t.Cleanup(options.SetTestSystemdResolvedUpstreamPath(fallback))
		cfg := testhelp.ConfigFile(t, "dns = [\"127.0.0.53\"]\n")
		o, _, err := options.ResolveConfig([]string{"-config", cfg}, nil, testhelp.EnvLookup(map[string]string{}))
		if err == nil {
			_, err = o.DNSServerList(conf)
		}
		if !errors.Is(err, options.ErrSystemdResolvedStub) {
			t.Fatalf("config dns=127.0.0.53: err = %v, want options.ErrSystemdResolvedStub", err)
		}
		assertStubMessageNamesTheNamespace(t, err)
	})
}

// --- lists and malformed input ---------------------------------------------

// TestDNSFlagAcceptsACommaSeparatedListInOrder: every address is passed through
// verbatim and in the order given, because resolv.conf is order-sensitive (the
// guest tries them in turn).
//
// MUTATION: keeping only the first element (the pre-change singular shape), or
// sorting/deduplicating the list.
func TestDNSFlagAcceptsACommaSeparatedListInOrder(t *testing.T) {
	got, err := resolveDNSForTest(t, "", "", "-dns=203.0.113.9,198.51.100.7,192.0.2.1")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"203.0.113.9", "198.51.100.7", "192.0.2.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want %v in the given order", got, want)
	}
}

// TestDNSFlagAcceptsRepeatedOccurrences: `-dns A -dns B` accumulates, which is
// what a repeated flag means everywhere else.
//
// MUTATION: the flags.Duration/last-wins shape (a plain StringVar would keep
// only the LAST occurrence, so the list becomes [B]).
func TestDNSFlagAcceptsRepeatedOccurrences(t *testing.T) {
	got, err := resolveDNSForTest(t, "", "", "-dns=203.0.113.9", "-dns=198.51.100.7")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := []string{"203.0.113.9", "198.51.100.7"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dns = %v, want %v: repeated -dns accumulates", got, want)
	}
}

// TestDNSRejectsAMalformedAddress covers the flag, the env and the derivation:
// a value that is not an IP is refused, and the message names the value so the
// operator can see the typo.
//
// MUTATION: dropping the net.ParseIP check — "resolver.example" and "1.2.3.4.5"
// are then forwarded into resolv.conf as unusable nameserver lines.
func TestDNSRejectsAMalformedAddress(t *testing.T) {
	for _, tt := range []struct {
		name string
		env  string
		conf string
		args []string
		bad  string
	}{
		{name: "flag", args: []string{"-dns=resolver.example"}, bad: "resolver.example"},
		{name: "flag last of a list", args: []string{"-dns=203.0.113.9,1.2.3.4.5"}, bad: "1.2.3.4.5"},
		{name: "env", env: "not-an-ip", bad: "not-an-ip"},
		{name: "derived", conf: "nameserver 203.0.113.9\nnameserver bogus\n", bad: "bogus"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conf := ""
			if tt.conf != "" {
				conf = writeResolvConf(t, tt.conf)
			}
			_, err := resolveDNSForTest(t, tt.env, conf, tt.args...)
			if err == nil {
				t.Fatalf("%q was accepted as a resolver", tt.bad)
			}
			if !strings.Contains(err.Error(), tt.bad) {
				t.Errorf("error %q does not name the offending value %q", err, tt.bad)
			}
		})
	}
}

// TestDNSRejectsAnEmptyExplicitFlag: -dns= is an ERROR, not "fall back".
//
// MUTATION: treating an explicitly empty flag as absent, so the environment (or
// the host's resolv.conf) silently supplies a resolver the operator just
// cleared. resolveAuthToken makes the same call for the same reason.
func TestDNSRejectsAnEmptyExplicitFlag(t *testing.T) {
	if _, err := resolveDNSForTest(t, "203.0.113.9", "", "-dns="); err == nil {
		t.Fatal("-dns= (empty) fell back to the environment; an explicit empty flag is a " +
			"refusal, not a request to derive")
	}
}

// --- the flag's own registration -------------------------------------------

// TestDNSFlagIsRegisteredWithAnInformativeHelp pins that the flag exists, has no
// default (there is no hardcoded resolver any more), documents the environment
// fallback and the stub refusal.
//
// MUTATION: registering a default, or a help text that leaves the operator to
// guess why 127.0.0.53 is refused.
func TestDNSFlagIsRegisteredWithAnInformativeHelp(t *testing.T) {
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
	f := fs.Lookup(options.DNSFlagName())
	if f == nil {
		t.Fatalf("no -%s flag registered", options.DNSFlagName())
	}
	// A dnsValue has no default TOKEN: it accumulates and its empty state is the
	// absence of a value. DefValue is what `-h` shows as the default, so the
	// assertion is also a statement about what the help page promises.
	if f.DefValue != "" {
		t.Errorf("-%s has a default (%q); there is no resolver default any more — "+
			"it is derived from the host or supplied by the operator", options.DNSFlagName(), f.DefValue)
	}
	help := f.Usage
	for _, want := range []string{options.DNSEnvName()} {
		if !strings.Contains(help, want) {
			t.Errorf("-%s help does not mention %q: %q", options.DNSFlagName(), want, help)
		}
	}

	// The stub refusal is a rule, and rules live in a prose options.Section now that an
	// OPTIONS line is a phrase. It must still be stated where `run` documents
	// itself, or the operator meets 127.0.0.53 for the first time as an error.
	runHelp := options.RunUsage()
	prose := testhelp.SectionBody(t, runHelp, "DNS")
	for _, want := range []string{"127.0.0.53", "network namespace"} {
		if !strings.Contains(prose, want) {
			t.Errorf("run -h's DNS options.Section does not mention %q; the stub refusal is "+
				"undocumented:\n%s", want, prose)
		}
	}
}

// TestDNSDoesNotDependOnTheRealResolvConf is the anti-fragility guard the brief
// asks for: the derivation must take its input as a parameter, so no test (and
// no caller) is silently bound to this host's /etc/resolv.conf.
//
// MUTATION: reading the hardcoded defaultResolvConfPath inside the resolver,
// which makes the case below return THIS host's servers instead of the file it
// names.
func TestDNSDoesNotDependOnTheRealResolvConf(t *testing.T) {
	conf := writeResolvConf(t, "nameserver 203.0.113.9\n")
	got, err := resolveDNSForTest(t, "", conf)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !reflect.DeepEqual(got, []string{"203.0.113.9"}) {
		t.Fatalf("dns = %v, want the injected file's nameserver; the path must be an input, "+
			"not a constant read inside the resolver", got)
	}
}

// assertStubMessageNamesTheNamespace requires the named error to say what is
// wrong and why, because "invalid address" would send the operator looking for a
// typo.
func assertStubMessageNamesTheNamespace(t *testing.T, err error) {
	t.Helper()
	msg := err.Error()
	for _, want := range []string{"127.0.0.53", "network namespace"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the stub refusal %q does not say %q; the whole point is that this "+
				"failure cost five rounds of debugging", msg, want)
		}
	}
}

// assertDNSStartupErrorNamesTheFix requires the "nothing usable" error to name
// the flag that fixes it.
func assertDNSStartupErrorNamesTheFix(t *testing.T, err error) {
	t.Helper()
	msg := err.Error()
	for _, want := range []string{"-" + options.DNSFlagName(), options.DNSEnvName()} {
		if !strings.Contains(msg, want) {
			t.Errorf("the startup error %q does not mention %s; the operator's fix is to "+
				"pass it", msg, want)
		}
	}
}

// assertPrimaryStubError pins the exact primary stub-only error wording.
func assertPrimaryStubError(t *testing.T, err error, primaryPath string, names []string) {
	t.Helper()
	want := fmt.Sprintf("%s names no usable nameserver (only %s): the "+
		"systemd-resolved stub is reachable only from the host's own network namespace, so a "+
		"guest pointed at it cannot resolve anything. Pass -%s with the upstream nameserver(s) "+
		"the guest should use, set %s, or put dns = [\"...\"] in the config file",
		primaryPath, strings.Join(names, ", "), options.DNSFlagName(), options.DNSEnvName())
	if err.Error() != want {
		t.Fatalf("err = %q, want the exact primary error %q", err.Error(), want)
	}
}
