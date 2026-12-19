package kata

import (
	"testing"

	"aiboxd/internal/domain"
)

// mountList is demo/agent-probe/spec.go's Mounts block, quoted literally. The
// test that uses it (TestSpecMountsMatchTheProvenDemoSet) asserts against this
// variable rather than against the builder, so an edit on either side fails.
var mountList = []struct {
	Destination string
	Source      string
	Type        string
	Options     []string
}{
	{Destination: "/proc", Source: "proc", Type: "proc", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
	{Destination: "/sys", Source: "sysfs", Type: "sysfs", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
	{Destination: "/dev", Source: "tmpfs", Type: "tmpfs", Options: []string{"nosuid", "mode=755", "size=65536k"}},
	{Destination: "/dev/pts", Source: "devpts", Type: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
	{Destination: "/dev/shm", Source: "shm", Type: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=1777", "size=65536k"}},
	{Destination: "/dev/mqueue", Source: "mqueue", Type: "mqueue", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
}

// namespaceList is the same file's Linux.Namespaces block.
var namespaceList = []string{"mount", "ipc", "uts"}

// TestSpecEnvWithNoImageAndNoCallerUsesTheDemoDefaults keeps the proven demo
// environment reachable: the demo sent a fixed PATH/HOME/TERM set because
// nothing read an image config. With both sides empty, that set is still what
// an image-less container gets.
func TestSpecEnvWithNoImageAndNoCallerUsesTheDemoDefaults(t *testing.T) {
	spec, err := containerSpec(domain.ImageConfig{Entrypoint: []string{"/bin/true"}}, specRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	want := defaultEnv()
	if len(spec.Process.Env) != len(want) {
		t.Fatalf("Env = %v, want the demo defaults %v", spec.Process.Env, want)
	}
	for i := range want {
		if spec.Process.Env[i] != want[i] {
			t.Fatalf("Env[%d] = %q, want %q", i, spec.Process.Env[i], want[i])
		}
	}
}
