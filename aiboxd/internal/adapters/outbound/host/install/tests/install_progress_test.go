package tests

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/adapters/outbound/host/install"
)

// installProgressClock is an injectable clock so no test sleeps.
type installProgressClock struct {
	now time.Time
}

func (c *installProgressClock) Now() time.Time { return c.now }

func (c *installProgressClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// TestInstallCopyProgressTTY pins that file copies render an in-place bar on
// the configured progress writer and clear it before the install summary.
func TestInstallCopyProgressTTY(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin
	// Detection SUCCEEDS here, so the run is warning-free and stderr can be
	// asserted empty: the assertion is about progress rendering, and a host with a
	// frontend is the case that emits no warning at all.
	opts.LookPath = lookPathWith("iptables")

	var prog bytes.Buffer
	clock := &installProgressClock{now: time.Unix(1000, 0)}
	opts.Progress = fetch.ProgressConfig{Writer: &prog, Mode: fetch.ProgressTTY, Now: clock.Now}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	got := prog.String()
	for _, want := range []string{"%", "[", "]", "/s"} {
		if !strings.Contains(got, want) {
			t.Errorf("progress output missing %q:\n%q", want, got)
		}
	}
	if !strings.Contains(got, "\r") {
		t.Errorf("TTY progress did not use a carriage return:\n%q", got)
	}
	if !strings.HasSuffix(got, "\r") {
		t.Errorf("progress line was not cleared before the summary:\n%q", got)
	}
	if !strings.Contains(out.String(), "installed:") {
		t.Errorf("install summary changed:\n%s", out.String())
	}
	// install now also reports the firewall backend it wrote; this test is about
	// progress rendering, so the assertion is that nothing FAILED, not that
	// stderr is untouched.
	for _, bad := range []string{"FAIL", "failed:", "error:"} {
		if strings.Contains(errb.String(), bad) {
			t.Errorf("install reported %q on stderr during a successful run:\n%s", bad, errb.String())
		}
	}
}

// TestInstallCopyProgressPlainMode pins non-TTY output from install: plain
// lines only, no carriage return and no bar.
func TestInstallCopyProgressPlainMode(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var prog bytes.Buffer
	clock := &installProgressClock{now: time.Unix(1000, 0)}
	opts.Progress = fetch.ProgressConfig{Writer: &prog, Mode: fetch.ProgressPlain, Now: clock.Now}

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	got := prog.String()
	if strings.Contains(got, "\r") {
		t.Errorf("non-TTY progress emitted a carriage return:\n%q", got)
	}
	if strings.ContainsAny(got, "[]") {
		t.Errorf("non-TTY progress emitted a bar:\n%q", got)
	}
	for _, want := range []string{" / ", "%", "/s"} {
		if !strings.Contains(got, want) {
			t.Errorf("plain progress %q does not contain %q", got, want)
		}
	}
}

// TestInstallProgressInertForBufferStderr pins that the default install path
// writes nothing progress-like when stderr is a plain buffer.
func TestInstallProgressInertForBufferStderr(t *testing.T) {
	assets := seedInstallAssets(t)
	bin := writeStandInBinary(t)
	dest := t.TempDir()
	opts := installOptions(assets, dest)
	opts.BinarySource = bin

	var out, errb bytes.Buffer
	if code := install.Run(opts, &out, &errb); code != install.ExitOK {
		t.Fatalf("install exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())
	}
	if strings.Contains(errb.String(), "\r") || strings.ContainsAny(errb.String(), "[]") || strings.Contains(errb.String(), "%") {
		t.Errorf("default buffer stderr must be inert:\n%q", errb.String())
	}
}
