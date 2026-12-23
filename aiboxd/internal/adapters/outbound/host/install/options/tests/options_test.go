package tests

import (
	"bytes"
	"os"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/adapters/outbound/host/install/options"
)

func TestDefaultOptsMatchesMakefileDefaults(t *testing.T) {
	opts := options.DefaultOpts()
	if opts.Prefix != "/usr/local" {
		t.Errorf("Prefix = %q, want /usr/local", opts.Prefix)
	}
	if opts.AssetsPrefix != options.InstalledAssetsDir {
		t.Errorf("AssetsPrefix = %q, want %q", opts.AssetsPrefix, options.InstalledAssetsDir)
	}
	if opts.AssetsPrefix != "/usr/share/aiboxd/assets" {
		t.Errorf("AssetsPrefix = %q, want /usr/share/aiboxd/assets", opts.AssetsPrefix)
	}
	if opts.ConfigDir != "/etc/aiboxd" {
		t.Errorf("ConfigDir = %q, want /etc/aiboxd", opts.ConfigDir)
	}
	if opts.StateDir != options.DefaultStateDir {
		t.Errorf("StateDir = %q, want %q", opts.StateDir, options.DefaultStateDir)
	}
	if opts.LogFile != options.DefaultLogFile {
		t.Errorf("LogFile = %q, want %q", opts.LogFile, options.DefaultLogFile)
	}
	if opts.Backend != options.BackendFake {
		t.Errorf("Backend = %q, want %q", opts.Backend, options.BackendFake)
	}
	if got := opts.ResolvedUnitDir(); got != "/usr/local/lib/systemd/system" {
		t.Errorf("ResolvedUnitDir() = %q, want /usr/local/lib/systemd/system", got)
	}
}

func TestUnderJoinsDestDir(t *testing.T) {
	opts := &options.Opts{DestDir: "/tmp/stage"}
	if got := opts.Under("/usr/local/bin/aiboxd"); got != "/tmp/stage/usr/local/bin/aiboxd" {
		t.Errorf("Under() = %q, want /tmp/stage/usr/local/bin/aiboxd", got)
	}
}

func TestResolveFSFillsNilHooks(t *testing.T) {
	fs := options.ResolveFS(&options.Opts{})
	if fs.Open == nil || fs.CreateTemp == nil || fs.Rename == nil || fs.MkdirAll == nil {
		t.Fatal("ResolveFS left a required hook nil")
	}
}

// TestResolveFSCustomCopyDoesNotJumpProgress pins L3: a custom Copy seam owns
// its own progress; ResolveFS must not synthesize a single end-of-copy Add
// (the 0 -> 100% jump).
func TestResolveFSCustomCopyDoesNotJumpProgress(t *testing.T) {
	called := false
	fs := options.ResolveFS(&options.Opts{FS: &options.FSOps{
		Copy: func(dst, src *os.File) (int64, error) {
			called = true
			return 10, nil
		},
	}})
	var prog bytes.Buffer
	p := fetch.NewProgress("x", 10, fetch.ProgressConfig{
		Writer: &prog,
		Mode:   fetch.ProgressTTY,
		Now:    func() time.Time { return time.Unix(1000, 0) },
	})
	n, err := fs.CopyProgress(nil, nil, p)
	if err != nil || n != 10 || !called {
		t.Fatalf("CopyProgress = (%d, %v), called=%v; want (10, nil), called=true", n, err, called)
	}
	if prog.Len() != 0 {
		t.Errorf("custom Copy synthesized a progress jump: %q", prog.String())
	}
}

func TestPlanAssetsMatchesDefaultAssets(t *testing.T) {
	got := options.PlanAssets(options.DefaultOpts())
	if len(got) != 5 {
		t.Errorf("PlanAssets len = %d, want 5 (%v)", len(got), got)
	}
}
