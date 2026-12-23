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
