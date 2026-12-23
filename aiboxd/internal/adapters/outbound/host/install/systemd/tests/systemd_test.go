package tests

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"aiboxd/contrib"
	"aiboxd/internal/adapters/outbound/host/install/options"
	"aiboxd/internal/adapters/outbound/host/install/systemd"
)

func TestRenderUnitSubstitutesPlaceholders(t *testing.T) {
	opts := options.DefaultOpts()
	opts.Prefix = "/opt/aiboxd"
	opts.ConfigDir = "/etc/x"
	unit, execStart, code := systemd.RenderUnit(opts, "/assets", &bytes.Buffer{})
	if code != options.ExitOK {
		t.Fatalf("RenderUnit code = %d, want %d", code, options.ExitOK)
	}
	if execStart != "/opt/aiboxd/bin/aiboxd" {
		t.Errorf("execStart = %q, want /opt/aiboxd/bin/aiboxd", execStart)
	}
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if strings.Contains(unit, placeholder) {
			t.Errorf("rendered unit still contains %s", placeholder)
		}
	}
	for _, want := range []string{
		"ExecStart=/opt/aiboxd/bin/aiboxd",
		"ExecReload=/bin/kill -HUP $MAINPID",
		"-config /etc/x/config.toml",
		"-assets-dir=/assets",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("rendered unit missing %q", want)
		}
	}
}

func TestRenderUnitRefusesMissingPlaceholder(t *testing.T) {
	old := contrib.ServiceUnit
	contrib.ServiceUnit = "no placeholders here\n"
	defer func() { contrib.ServiceUnit = old }()
	var stderr bytes.Buffer
	_, _, code := systemd.RenderUnit(options.DefaultOpts(), "/assets", &stderr)
	if code != options.ExitFail {
		t.Fatalf("RenderUnit code = %d, want %d", code, options.ExitFail)
	}
	if !strings.Contains(stderr.String(), "embedded aiboxd.service has no <BINARY> placeholder") {
		t.Errorf("stderr = %q, want the missing-placeholder diagnostic", stderr.String())
	}
}

func TestActivateUnitSkipsWhenSystemctlMissing(t *testing.T) {
	opts := &options.Opts{Systemd: func(args ...string) error { return exec.ErrNotFound }}
	var stderr bytes.Buffer
	code := systemd.ActivateUnit(opts, "/unit", &stderr)
	if code != options.ExitOK {
		t.Errorf("ActivateUnit code = %d, want %d", code, options.ExitOK)
	}
	if !strings.Contains(stderr.String(), "systemctl not found") {
		t.Errorf("stderr = %q, want a systemctl-not-found warning", stderr.String())
	}
}

func TestActivateUnitFailsOnOtherError(t *testing.T) {
	opts := &options.Opts{Systemd: func(args ...string) error { return errors.New("boom") }}
	var stderr bytes.Buffer
	code := systemd.ActivateUnit(opts, "/unit", &stderr)
	if code != options.ExitFail {
		t.Errorf("ActivateUnit code = %d, want %d", code, options.ExitFail)
	}
	if !strings.Contains(stderr.String(), "boom") {
		t.Errorf("stderr = %q, want the systemctl error", stderr.String())
	}
}

// TestSignalReloadSendsSIGHUP is the reload seam `config set -reload` uses: the
// daemon's own SIGHUP handler (daemonrun/reload.go) is what applies a reloadable
// key, so the call must be `systemctl kill -HUP aiboxd.service` — exactly one
// call, exactly those args. A `daemon-reload` here would only re-read unit files
// and never reach the process.
//
// MUTATION: point configwrite at ReloadUnit → red, the recorded args are
// ["daemon-reload"].
// MUTATION: drop "-HUP" → red, systemctl would then kill the unit outright.
func TestSignalReloadSendsSIGHUP(t *testing.T) {
	var got [][]string
	opts := &options.Opts{Systemd: func(args ...string) error {
		got = append(got, append([]string(nil), args...))
		return nil
	}}
	var stderr bytes.Buffer
	if code := systemd.SignalReload(opts, &stderr); code != options.ExitOK {
		t.Fatalf("SignalReload code = %d, want %d; stderr=%q", code, options.ExitOK, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty on success", stderr.String())
	}
	if len(got) != 1 {
		t.Fatalf("systemctl calls = %d (%v), want exactly 1", len(got), got)
	}
	if joined, want := strings.Join(got[0], " "), "kill -HUP aiboxd.service"; joined != want {
		t.Errorf("systemctl args = %q, want %q", joined, want)
	}
}

// TestSignalReloadClassifiesErrors: SignalReload goes through runSystemdSteps, so
// it inherits the same classification. A host without systemd running is a
// warning and a 0; any other failure is a 1 naming the call.
func TestSignalReloadClassifiesErrors(t *testing.T) {
	skipped := &options.Opts{Systemd: func(...string) error { return exec.ErrNotFound }}
	var stderr bytes.Buffer
	if code := systemd.SignalReload(skipped, &stderr); code != options.ExitOK {
		t.Errorf("SignalReload without systemctl code = %d, want %d", code, options.ExitOK)
	}
	if !strings.Contains(stderr.String(), "systemctl not found") {
		t.Errorf("stderr = %q, want the skip warning", stderr.String())
	}

	failed := &options.Opts{Systemd: func(...string) error { return errors.New("boom") }}
	stderr.Reset()
	if code := systemd.SignalReload(failed, &stderr); code != options.ExitFail {
		t.Errorf("SignalReload on a real failure code = %d, want %d", code, options.ExitFail)
	}
	if !strings.Contains(stderr.String(), "boom") {
		t.Errorf("stderr = %q, want the systemctl error", stderr.String())
	}
}
