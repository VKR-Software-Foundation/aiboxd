package tests

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

// This file pins install's FIREWALL DETECTION: `aiboxd install` asks the host
// which frontend it has and writes the answer into config.toml.
//
// WHY THE INSTALLER AND NOT THE DAEMON. The daemon can probe at every start, and
// does when the setting is "auto", but writing the host's real frontend into the
// config makes the deployment self-describing: `aiboxd config get firewall-backend`
// answers with what this host has, and an operator who later swaps a frontend sees
// the file and the probe disagree instead of wondering which one ran.
//
// WHY IT NEVER FAILS THE INSTALL. A `-backend=fake` install needs no firewall at
// all (it runs no network), and a host that will get iptables later must still be
// installable now. Detection failure therefore warns and falls back to "auto",
// exactly as a missing systemctl warns and skips rather than aborting.

// lookPathWith builds the install LookPath seam: it resolves only the named
// binaries, so no assertion depends on what the test machine has installed.
func lookPathWith(present ...string) func(string) (string, error) {
	have := map[string]bool{}
	for _, p := range present {
		have[p] = true
	}
	return func(name string) (string, error) {
		if have[name] {
			return "/usr/sbin/" + name, nil
		}
		return "", errors.New("executable file not found in $PATH")
	}
}

// noFirewallFrontend is the seam every install test that does not care about
// detection uses: a host with neither frontend, so install writes
// firewall-backend = "auto" and emits its warning on every run. It keeps a test
// deterministic instead of letting the machine running it decide the bytes.
var noFirewallFrontend = lookPathWith()

// generateConfig runs a staged install with the given LookPath seam and returns the
// generated config.toml.example and config.toml bodies, both of which install
// writes from the same source.
func generateConfig(t *testing.T, look func(string) (string, error)) (example, real string, stderr string) {
	t.Helper()
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.LookPath = look

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	return string(readFile(t, filepath.Join(dest, "etc/aiboxd/config.toml.example"))),
		string(readFile(t, filepath.Join(dest, "etc/aiboxd/config.toml"))),
		errb.String()
}

// TestInstallWritesTheDetectedFirewallBackend pins the three detection outcomes in
// the generated config: both frontends → iptables (the preference, because an nft
// base-chain accept cannot override a later chain's drop), nft alone → nft,
// iptables alone → iptables.
func TestInstallWritesTheDetectedFirewallBackend(t *testing.T) {
	for _, tc := range []struct {
		name    string
		present []string
		want    string
	}{
		{name: "both frontends prefer iptables", present: []string{"iptables", "nft"}, want: `firewall-backend = "iptables"`},
		{name: "nft only", present: []string{"nft"}, want: `firewall-backend = "nft"`},
		{name: "iptables only", present: []string{"iptables"}, want: `firewall-backend = "iptables"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			example, real, stderr := generateConfig(t, lookPathWith(tc.present...))
			for name, body := range map[string]string{"config.toml.example": example, "config.toml": real} {
				if !strings.Contains(body, tc.want) {
					t.Errorf("%s does not carry %q:\n%s", name, tc.want, body)
				}
			}
			if strings.Contains(stderr, "warning") {
				t.Errorf("install warned about a firewall it detected (%s):\n%s", tc.want, stderr)
			}
		})
	}
}

// TestInstallWarnsAndUsesAutoWhenNoFrontendIsInstalled: a host with neither
// frontend still installs — a fake-backend install needs no firewall — and the
// config says "auto" so the daemon probes again at start instead of being pinned
// to a tool that is not there.
//
// MUTATION: return ExitFail when detection fails → red, and a -backend=fake
// install becomes impossible on a bare host.
func TestInstallWarnsAndUsesAutoWhenNoFrontendIsInstalled(t *testing.T) {
	example, real, stderr := generateConfig(t, lookPathWith())
	for name, body := range map[string]string{"config.toml.example": example, "config.toml": real} {
		if !strings.Contains(body, `firewall-backend = "auto"`) {
			t.Errorf("%s does not fall back to firewall-backend = \"auto\":\n%s", name, body)
		}
	}
	if !strings.Contains(stderr, "warning") || !strings.Contains(stderr, "aiboxd install") {
		t.Errorf("install did not warn about the missing firewall tools:\n%s", stderr)
	}
	for _, want := range []string{"iptables", "nft"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the warning does not name %q, so the operator is not told what to install:\n%s",
				want, stderr)
		}
	}
}

// TestInstallInsertsTheBackendIntoAnExistingConfigWithNoKey: an upgrade over a
// config written before this key existed gains it, and every other line — including
// an operator's own comments — is left byte for byte.
func TestInstallInsertsTheBackendIntoAnExistingConfigWithNoKey(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.LookPath = lookPathWith("nft")

	configPath := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	if err := os.WriteFile(configPath, []byte("# operator's own comment\nhttp = \"127.0.0.1:9999\"\n"), 0o644); err != nil {
		t.Fatalf("seed existing config: %v", err)
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	got := string(readFile(t, configPath))
	if !strings.Contains(got, `firewall-backend = "nft"`) {
		t.Errorf("install did not insert firewall-backend into an config.toml without it:\n%s", got)
	}
	for _, keep := range []string{"# operator's own comment", `http = "127.0.0.1:9999"`} {
		if !strings.Contains(got, keep) {
			t.Errorf("install lost the existing %q while inserting the key:\n%s", keep, got)
		}
	}
}

// TestInstallNeverOverwritesAnOperatorsFirewallBackend: a config that already
// names a backend keeps it, even when detection would answer differently. The
// setting is a deliberate decision about policy; an upgrade must not silently
// re-point the sandbox's firewall.
func TestInstallNeverOverwritesAnOperatorsFirewallBackend(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	// Detection would answer "iptables"; the operator wrote "nft".
	opts.LookPath = lookPathWith("iptables", "nft")

	configPath := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	if err := os.WriteFile(configPath, []byte("firewall-backend = \"nft\"\n"), 0o644); err != nil {
		t.Fatalf("seed existing config: %v", err)
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	got := string(readFile(t, configPath))
	if !strings.Contains(got, `firewall-backend = "nft"`) {
		t.Errorf("install overwrote the operator's firewall-backend:\n%s", got)
	}
	if strings.Contains(got, `firewall-backend = "iptables"`) {
		t.Errorf("install replaced a deliberate backend with the detected one:\n%s", got)
	}
	if n := strings.Count(got, "firewall-backend"); n != 1 {
		t.Errorf("config.toml holds %d firewall-backend lines, want 1:\n%s", n, got)
	}
}

// TestInstallDoesNotClaimAWriteItSkipped: the warning that says what install is
// going to write must not be printed when nothing is written.
//
// The case that makes this visible is a host with NO frontend and a config that
// already names the key: detection fails (so a warning is due), but the operator's
// value stands, the file is byte-identical, and install must not tell the operator
// it wrote something it did not. Reporting a write that did not happen is worse
// than silence: it is the line an operator quotes when the daemon later runs the
// frontend they thought had just been replaced.
func TestInstallDoesNotClaimAWriteItSkipped(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	// No frontend at all: detection fails and its warning is expected.
	opts.LookPath = lookPathWith()

	const operator = "firewall-backend = \"nft\"\nhttp = \"127.0.0.1:9999\"\n"
	configPath := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	if err := os.WriteFile(configPath, []byte(operator), 0o644); err != nil {
		t.Fatalf("seed existing config: %v", err)
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	if got := string(readFile(t, configPath)); got != operator {
		t.Fatalf("install changed a config that already named the key:\n%s", got)
	}
	if stderr := errb.String(); strings.Contains(stderr, "writing") {
		t.Errorf("install claims it wrote firewall-backend, but the file was left alone:\n%s", stderr)
	}
	// The detection failure is still reported: silence there would leave the
	// operator unaware that this host cannot NAT.
	if stderr := errb.String(); !strings.Contains(stderr, "warning") {
		t.Errorf("install did not report the failed detection:\n%s", stderr)
	}
}

// TestInstallReportsTheWriteItMade: the complementary case. A config that predates
// the key gains it, so the warning must say which value was written — the operator
// reading it needs to know the file now pins "auto", not just that probing failed.
func TestInstallReportsTheWriteItMade(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	opts.LookPath = lookPathWith()

	configPath := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	if err := os.WriteFile(configPath, []byte("http = \"127.0.0.1:9999\"\n"), 0o644); err != nil {
		t.Fatalf("seed existing config: %v", err)
	}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	if got := string(readFile(t, configPath)); !strings.Contains(got, `firewall-backend = "auto"`) {
		t.Fatalf("install did not insert the fallback value:\n%s", got)
	}
	stderr := errb.String()
	if !strings.Contains(stderr, "wrote firewall-backend") || !strings.Contains(stderr, `firewall-backend = "auto"`) {
		t.Errorf("install inserted firewall-backend but does not say what it wrote:\n%s", stderr)
	}
}
