package tests

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
)

// baseConfig is the minimal valid config every cgroup test builds on.
func baseConfig() config.Config {
	return config.Config{
		JailerPath: "/x/jailer",
		ExecPath:   "/x/firecracker",
		ChrootBase: "/var/lib/aiboxd",
		NetNSDir:   "/var/run/netns",
	}
}

func cgroupSpec(vcpus model.VCPUs, mem model.MemoryMiB) ports.BootSpec {
	return ports.BootSpec{VCPUs: vcpus, MemoryMiB: mem}
}

// TestConfigCgroupDefaultsAreOnAndV2 pins that per-VM cgroups are ON by
// default, use cgroup v2, and live under the aiboxd parent.
//
// MUTATION: make the zero value mean disabled, default to v1, or default the
// parent to something else -> this reds.
func TestConfigCgroupDefaultsAreOnAndV2(t *testing.T) {
	cfg, err := config.New(baseConfig())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !cfg.CgroupEnabled() {
		t.Fatal("CgroupEnabled() = false on a default config; cgroups must be on by default")
	}
	if cfg.Cgroup.Disabled {
		t.Fatal("Cgroup.Disabled = true on a default config; disablement must be explicit")
	}
	if cfg.Cgroup.Version != "2" {
		t.Errorf("Cgroup.Version = %q, want 2", cfg.Cgroup.Version)
	}
	if cfg.Cgroup.Parent != "aiboxd" {
		t.Errorf("Cgroup.Parent = %q, want aiboxd", cfg.Cgroup.Parent)
	}
	if cfg.Cgroup.Root != "/sys/fs/cgroup" {
		t.Errorf("Cgroup.Root = %q, want /sys/fs/cgroup", cfg.Cgroup.Root)
	}
	if cfg.Cgroup.PidsMax <= 0 {
		t.Errorf("Cgroup.PidsMax = %d, want a positive default", cfg.Cgroup.PidsMax)
	}
	if cfg.Cgroup.CPUPeriodMicros <= 0 {
		t.Errorf("Cgroup.CPUPeriodMicros = %d, want a positive default", cfg.Cgroup.CPUPeriodMicros)
	}
}

// TestConfigCgroupArgsV2 pins the exact jailer argv for cgroup v2: memory.max
// from MemoryMiB, cpu.max from VCPUs * period, pids.max from config, and
// --parent-cgroup. Order is deterministic.
func TestConfigCgroupArgsV2(t *testing.T) {
	cfg, err := config.New(baseConfig())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := cfg.CgroupArgs(cgroupSpec(2, model.MinMemoryMiB))
	if err != nil {
		t.Fatalf("CgroupArgs: %v", err)
	}
	want := []string{
		"--cgroup-version", "2",
		"--cgroup", "memory.max=268435456",
		"--cgroup", "cpu.max=200000 100000",
		"--cgroup", "pids.max=1024",
		"--parent-cgroup", "aiboxd",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CgroupArgs = %q, want %q", got, want)
	}
}

// TestConfigCgroupArgsV1 pins the legacy v1 file names.
func TestConfigCgroupArgsV1(t *testing.T) {
	c := baseConfig()
	c.Cgroup.Version = "1"
	cfg, err := config.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := cfg.CgroupArgs(cgroupSpec(2, model.MinMemoryMiB))
	if err != nil {
		t.Fatalf("CgroupArgs: %v", err)
	}
	want := []string{
		"--cgroup-version", "1",
		"--cgroup", "memory.limit_in_bytes=268435456",
		"--cgroup", "cpu.cfs_quota_us=200000",
		"--cgroup", "cpu.cfs_period_us=100000",
		"--cgroup", "pids.max=1024",
		"--parent-cgroup", "aiboxd",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CgroupArgs = %q, want %q", got, want)
	}
}

// TestConfigCgroupArgsCustomLimits pins that PidsMax, CPUPeriodMicros, Parent
// and the spec's VCPUs/MemoryMiB all reach the argv.
func TestConfigCgroupArgsCustomLimits(t *testing.T) {
	c := baseConfig()
	c.Cgroup.Parent = "aiboxd/vms"
	c.Cgroup.PidsMax = 64
	c.Cgroup.CPUPeriodMicros = 50000
	cfg, err := config.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := cfg.CgroupArgs(cgroupSpec(1, 512))
	if err != nil {
		t.Fatalf("CgroupArgs: %v", err)
	}
	want := []string{
		"--cgroup-version", "2",
		"--cgroup", "memory.max=536870912",
		"--cgroup", "cpu.max=50000 50000",
		"--cgroup", "pids.max=64",
		"--parent-cgroup", "aiboxd/vms",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CgroupArgs = %q, want %q", got, want)
	}
}

// TestConfigCgroupDisabledOmitsEverything pins the explicit opt-out.
func TestConfigCgroupDisabledOmitsEverything(t *testing.T) {
	c := baseConfig()
	c.Cgroup.Disabled = true
	// Garbage in the ignored fields must not block an explicit disable.
	c.Cgroup.Version = "bogus"
	cfg, err := config.New(c)
	if err != nil {
		t.Fatalf("New with Disabled: %v", err)
	}
	if cfg.CgroupEnabled() {
		t.Fatal("CgroupEnabled() = true with Disabled set")
	}
	args, err := cfg.CgroupArgs(cgroupSpec(2, model.MinMemoryMiB))
	if err != nil {
		t.Fatalf("CgroupArgs(disabled): %v", err)
	}
	if len(args) != 0 {
		t.Fatalf("CgroupArgs(disabled) = %q, want none", args)
	}
	paths, err := cfg.CgroupPaths("sb-1")
	if err != nil {
		t.Fatalf("CgroupPaths(disabled): %v", err)
	}
	if len(paths) != 0 {
		t.Fatalf("CgroupPaths(disabled) = %q, want none", paths)
	}
}

// TestConfigCgroupRejectsInvalidSettings pins that a bad cgroup configuration
// fails construction rather than silently launching with a broken hierarchy.
func TestConfigCgroupRejectsInvalidSettings(t *testing.T) {
	for name, mutate := range map[string]func(*config.Config){
		"version 3":       func(c *config.Config) { c.Cgroup.Version = "3" },
		"parent absolute": func(c *config.Config) { c.Cgroup.Parent = "/aiboxd" },
		"parent escapes":  func(c *config.Config) { c.Cgroup.Parent = "../escape" },
		"parent unclean":  func(c *config.Config) { c.Cgroup.Parent = "a/../b" },
		"parent dot":      func(c *config.Config) { c.Cgroup.Parent = "." },
		"root relative":   func(c *config.Config) { c.Cgroup.Root = "sys/fs/cgroup" },
		"root unclean":    func(c *config.Config) { c.Cgroup.Root = "/sys/fs/../cgroup" },
		"negative pids":   func(c *config.Config) { c.Cgroup.PidsMax = -1 },
		"negative period": func(c *config.Config) { c.Cgroup.CPUPeriodMicros = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			c := baseConfig()
			mutate(&c)
			_, err := config.New(c)
			if err == nil {
				t.Fatal("New = nil, want an ErrInvalidSpec error")
			}
			if !errors.Is(err, config.ErrInvalidSpec) {
				t.Fatalf("New err = %v, want errors.Is(_, ErrInvalidSpec)", err)
			}
		})
	}
}

// TestConfigCgroupArgsRejectsInvalidLimits pins that invalid resource values
// are a hard error, not a zero-valued limit written into a cgroup file.
func TestConfigCgroupArgsRejectsInvalidLimits(t *testing.T) {
	cfg, err := config.New(baseConfig())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for name, spec := range map[string]ports.BootSpec{
		"zero vcpus":  cgroupSpec(0, model.MinMemoryMiB),
		"zero memory": cgroupSpec(2, 0),
		"low memory":  cgroupSpec(2, model.MinMemoryMiB-1),
	} {
		t.Run(name, func(t *testing.T) {
			args, err := cfg.CgroupArgs(spec)
			if err == nil {
				t.Fatalf("CgroupArgs = %q, want an error", args)
			}
			if !errors.Is(err, config.ErrInvalidSpec) {
				t.Fatalf("CgroupArgs err = %v, want errors.Is(_, ErrInvalidSpec)", err)
			}
		})
	}
}

// TestConfigCgroupPathsAreDeterministicAndNeverTheParent pins the cleanup
// paths: one leaf under <root>/<parent> for v2, controller leaves for v1, and
// never the parent itself.
func TestConfigCgroupPathsAreDeterministicAndNeverTheParent(t *testing.T) {
	c := baseConfig()
	c.Cgroup.Root = "/tmp/cgroup-test"
	cfg, err := config.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := cfg.CgroupPaths("sb-1")
	if err != nil {
		t.Fatalf("CgroupPaths: %v", err)
	}
	want := []string{"/tmp/cgroup-test/aiboxd/sb-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CgroupPaths = %q, want %q", got, want)
	}

	c1 := baseConfig()
	c1.Cgroup.Version = "1"
	c1.Cgroup.Root = "/tmp/cgroup-test"
	cfg1, err := config.New(c1)
	if err != nil {
		t.Fatalf("New v1: %v", err)
	}
	paths1, err := cfg1.CgroupPaths("sb-1")
	if err != nil {
		t.Fatalf("CgroupPaths v1: %v", err)
	}
	if len(paths1) == 0 {
		t.Fatal("CgroupPaths v1 returned no paths")
	}
	for _, p := range paths1 {
		if p == "/tmp/cgroup-test/aiboxd" || strings.HasSuffix(p, "/aiboxd") {
			t.Fatalf("CgroupPaths v1 returned the parent cgroup %q", p)
		}
		if !strings.HasSuffix(p, "/aiboxd/sb-1") {
			t.Errorf("CgroupPaths v1 = %q, want a leaf ending /aiboxd/sb-1", p)
		}
	}

	for _, bad := range []string{"", ".", "..", "../escape", "a/b", `a\b`} {
		if _, err := cfg.CgroupPaths(bad); err == nil {
			t.Errorf("CgroupPaths(%q) = nil error, want refusal", bad)
		}
	}
}

// TestCgroupParentForSelf pins the derivation from /proc/self/cgroup: a
// daemon in a systemd unit's delegated cgroup must create its parent cgroup
// inside that subtree, not at the host-wide /sys/fs/cgroup/aiboxd root.
func TestCgroupParentForSelf(t *testing.T) {
	for name, tc := range map[string]struct{ self, want string }{
		"systemd unit":            {"1:net_cls:/\n0::/system.slice/aiboxd.service\n", "system.slice/aiboxd.service/aiboxd"},
		"delegate subgroup":       {"0::/system.slice/aiboxd.service/daemon\n", "system.slice/aiboxd.service/aiboxd"},
		"delegate subgroup slash": {"0::/system.slice/aiboxd.service/daemon/\n", "system.slice/aiboxd.service/aiboxd"},
		"subgroup only":           {"0::/daemon\n", ""},
		"user scope":              {"0::/user.slice/user-1000.slice/session-1.scope\n", "user.slice/user-1000.slice/session-1.scope/aiboxd"},
		"trailing slash":          {"0::/system.slice/aiboxd.service/\n", "system.slice/aiboxd.service/aiboxd"},
		"root cgroup":             {"0::/\n", ""},
		"no v2 line":              {"12:memory:/\n", ""},
		"empty":                   {"", ""},
		"relative":                {"0::system.slice/aiboxd.service\n", ""},
		"parent escape":           {"0::/system.slice/../aiboxd.service\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := config.CgroupParentForSelf(tc.self); got != tc.want {
				t.Errorf("CgroupParentForSelf(%q) = %q, want %q", tc.self, got, tc.want)
			}
		})
	}
}

// TestCgroupDelegateSubgroup pins the unit's DelegateSubgroup name so the
// contrib unit and the derivation cannot drift.
func TestCgroupDelegateSubgroup(t *testing.T) {
	if config.DelegateSubgroup != "daemon" {
		t.Errorf("DelegateSubgroup = %q, want %q", config.DelegateSubgroup, "daemon")
	}
}

// TestConfigCgroupDerivedParentFlowsToArgsAndPaths pins that a derived parent
// reaches both the jailer's --parent-cgroup flag and CgroupPaths, so boot and
// cleanup agree on the delegated leaf path. The input is the real unit path
// with DelegateSubgroup=daemon appended by systemd.
func TestConfigCgroupDerivedParentFlowsToArgsAndPaths(t *testing.T) {
	const wantParent = "system.slice/aiboxd.service/aiboxd"
	c := baseConfig()
	c.Cgroup.Parent = config.CgroupParentForSelf("0::/system.slice/aiboxd.service/daemon\n")
	c.Cgroup.Root = "/tmp/cgroup-test"
	cfg, err := config.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	args, err := cfg.CgroupArgs(cgroupSpec(2, model.MinMemoryMiB))
	if err != nil {
		t.Fatalf("CgroupArgs: %v", err)
	}
	found := false
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--parent-cgroup" {
			found = true
			if args[i+1] != wantParent {
				t.Errorf("--parent-cgroup = %q, want %q", args[i+1], wantParent)
			}
		}
	}
	if !found {
		t.Fatalf("CgroupArgs = %q, want --parent-cgroup", args)
	}
	paths, err := cfg.CgroupPaths("sb-1")
	if err != nil {
		t.Fatalf("CgroupPaths: %v", err)
	}
	want := []string{"/tmp/cgroup-test/" + wantParent + "/sb-1"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("CgroupPaths = %q, want %q", paths, want)
	}
}

// TestSelfCgroupConfigMatchesProcSelfCgroup pins that the adapter-level helper
// the composition root calls reads /proc/self/cgroup and carries the same
// derived parent, or the zero config when no non-root v2 path exists.
func TestSelfCgroupConfigMatchesProcSelfCgroup(t *testing.T) {
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skipf("/proc/self/cgroup unavailable: %v", err)
	}
	cfg := firecracker.SelfCgroupConfig()
	want := config.CgroupParentForSelf(string(raw))
	if cfg.Parent != want {
		t.Errorf("SelfCgroupConfig().Parent = %q, want %q", cfg.Parent, want)
	}
}
