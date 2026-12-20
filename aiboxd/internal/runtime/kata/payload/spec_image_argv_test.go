package payload

import (
	"aiboxd/internal/image"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The payload tests assert the exact protobuf the adapter emits, and the spec
// tests pin the container spec built from the image config — both are reached
// through package-private builders (defaultContainerArgs, buildSpec,
// defaultEnv). They are grouped here by behaviour, not by source file.

// ==== from spec_image_test.go ====
// assertSpecOK builds a spec and reports the error instead of taking the test
// down, so each test can assert both the shape and the failure mode.

// The container spec's argv, env, cwd and the named error for an image that describes no command.

func buildSpec(t *testing.T, cfg image.ImageConfig, req SpecRequest) (*agentgrpc.Spec, error) {
	t.Helper()
	return containerSpec(cfg, req)
}

// TestSpecUsesImageEntrypointThenCmd pins the argv an image's own config
// describes. Docker's rule is that CMD is appended to ENTRYPOINT (Dockerfile
// reference, "CMD ... will be used as arguments to the ENTRYPOINT"), and by the
// time runc sees the spec the join has already happened: Process.Args is one
// list. So the spec must carry Entrypoint ++ Cmd in that order. Reversing or
// dropping either half changes what the image means without any visible error.
func TestSpecUsesImageEntrypointThenCmd(t *testing.T) {
	cfg := image.ImageConfig{
		Entrypoint: []string{"/bin/server"},
		Cmd:        []string{"--port", "8080"},
	}

	spec, err := buildSpec(t, cfg, SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = error %v, want a runnable spec for an image with a command", err)
	}

	want := []string{"/bin/server", "--port", "8080"}
	if got := spec.Process.Args; !reflect.DeepEqual(got, want) {
		t.Fatalf("Process.Args = %v, want Entrypoint++Cmd %v", got, want)
	}

	t.Run("entrypoint_only", func(t *testing.T) {
		spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}}, SpecRequest{})
		if err != nil {
			t.Fatalf("containerSpec = %v", err)
		}
		if got, want := spec.Process.Args, []string{"/bin/true"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Args = %v, want %v", got, want)
		}
	})

	t.Run("cmd_only", func(t *testing.T) {
		// An image with CMD but no ENTRYPOINT runs the CMD itself.
		spec, err := buildSpec(t, image.ImageConfig{Cmd: []string{"/bin/sh", "-c", "true"}}, SpecRequest{})
		if err != nil {
			t.Fatalf("containerSpec = %v", err)
		}
		if got, want := spec.Process.Args, []string{"/bin/sh", "-c", "true"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Args = %v, want %v", got, want)
		}
	})
}

// TestSpecExplicitArgsReplaceEntrypointAndCmd pins the rule that makes
// `sandbox exec`-style overrides work: an explicit argv REPLACES both image
// lists, it does not append. Appending would turn `docker run img ls` into
// "/bin/server --port 8080 ls".
func TestSpecExplicitArgsReplaceEntrypointAndCmd(t *testing.T) {
	cfg := image.ImageConfig{
		Entrypoint: []string{"/bin/server"},
		Cmd:        []string{"--port", "8080"},
	}
	caller := []string{"/bin/sh"}

	spec, err := buildSpec(t, cfg, SpecRequest{Args: caller})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}

	want := []string{"/bin/sh"}
	if got := spec.Process.Args; !reflect.DeepEqual(got, want) {
		t.Fatalf("Process.Args = %v, want the caller's argv alone %v", got, want)
	}
	// The caller's slice must be copied: a spec that aliases the caller's
	// argv lets a later mutation change an already-built payload.
	caller[0] = "/bin/mutated"
	if got := spec.Process.Args[0]; got != "/bin/sh" {
		t.Errorf("Process.Args[0] = %q after mutating the caller slice; the spec must own its argv", got)
	}

	t.Run("append_would_differ", func(t *testing.T) {
		// The negative half: under an append rule the argv would be
		// entrypoint ++ cmd ++ caller, which is a different program. Proving
		// that here means this test cannot pass under either rule.
		appended := append(append(append([]string{}, cfg.Entrypoint...), cfg.Cmd...), caller...)
		if reflect.DeepEqual(appended, spec.Process.Args) {
			t.Fatalf("append rule and replace rule produce the same argv %v; the test cannot distinguish them", appended)
		}
		if got, want := spec.Process.Args, appended; reflect.DeepEqual(got, want) {
			t.Errorf("Args = %v equals the appended argv %v; explicit args must REPLACE the image command", got, want)
		}
	})
}

// TestSpecEnvMergesImageThenRequestWithRequestWinning pins the environment
// merge. Order is load-bearing: the guest resolves a bare command name through
// PATH entries in order, so the image's environment must come first and the
// caller's additions after it — but on a duplicate KEY the caller wins, which
// means the merged slice may hold the key only once.
func TestSpecEnvMergesImageThenRequestWithRequestWinning(t *testing.T) {
	cfg := image.ImageConfig{
		Entrypoint: []string{"/bin/server"},
		Env:        []string{"PATH=/usr/local/bin", "IMAGE_ONLY=1", "SHARED=image"},
	}
	req := SpecRequest{Env: []string{"SHARED=request", "REQUEST_ONLY=2"}}

	spec, err := buildSpec(t, cfg, req)
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}

	want := []string{
		"PATH=/usr/local/bin",
		"IMAGE_ONLY=1",
		"SHARED=request",
		"REQUEST_ONLY=2",
	}
	if got := spec.Process.Env; !reflect.DeepEqual(got, want) {
		t.Fatalf("Process.Env = %v\nwant %v\n(image entries first, in image order, caller winning on a duplicate key)", got, want)
	}

	// The duplicate must appear once. Two SHARED entries would leave the
	// winner up to whoever reads the environment last.
	var shared int
	for _, kv := range spec.Process.Env {
		if key, _, ok := strings.Cut(kv, "="); ok && key == "SHARED" {
			shared++
		}
	}
	if shared != 1 {
		t.Errorf("SHARED appears %d times; a merged environment must carry one entry per key", shared)
	}

	t.Run("image_env_alone", func(t *testing.T) {
		// No caller env must mean the image env verbatim, not the demo
		// defaults shadowing it.
		spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}, Env: []string{"A=1", "B=2"}}, SpecRequest{})
		if err != nil {
			t.Fatalf("containerSpec = %v", err)
		}
		if got, want := spec.Process.Env, []string{"A=1", "B=2"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Env = %v, want the image env %v", got, want)
		}
	})
}

// TestSpecCwdFallsBackToRootWhenWorkingDirEmpty pins the default working
// directory. The OCI default is "/" and an empty Process.Cwd is not "no cwd":
// it is a value the runtime has to guess at.
func TestSpecCwdFallsBackToRootWhenWorkingDirEmpty(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}}, SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if got := spec.Process.Cwd; got != "/" {
		t.Errorf("Cwd = %q, want %q when WorkingDir is empty", got, "/")
	}

	spec, err = buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}, WorkingDir: "/app"}, SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if got := spec.Process.Cwd; got != "/app" {
		t.Errorf("Cwd = %q, want the image WorkingDir %q", got, "/app")
	}
}

// TestSpecEmptyEntrypointAndCmdIsANamedError pins the non-runnable image. An
// empty argv does not fail at build time anywhere else: it reaches the agent,
// and the guest's failure names nothing the caller can act on.
func TestSpecEmptyEntrypointAndCmdIsANamedError(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{}, SpecRequest{})
	if err == nil {
		t.Fatalf("containerSpec(empty image config) = %+v, nil; an image with no command is not runnable", spec)
	}
	if spec != nil {
		t.Fatalf("containerSpec returned a spec alongside its error: %+v", spec.Process.Args)
	}
	if !errors.Is(err, image.ErrEmptyCommand) {
		t.Fatalf("error %v is not errors.Is(err, image.ErrEmptyCommand)", err)
	}
	if !strings.Contains(err.Error(), "Entrypoint") || !strings.Contains(err.Error(), "Cmd") {
		t.Errorf("error %q does not name the image fields that were empty", err)
	}
}

// TestSpecMountsMatchTheProvenDemoSet compares the spec's mounts and namespaces
// against demo/agent-probe/spec.go, which has actually talked to kata-agent
// 4.4.0. The expected values are mountList and namespaceList in
// spec_image_shared_test.go, transcribed literally from that file:
//
//	demo/agent-probe/spec.go, buildContainerSpec, Mounts — six entries in this
//	order, with these options:
//	  /proc  proc   proc
//	  /sys   sysfs  sysfs
//	  /dev   tmpfs  tmpfs
//	  /dev/pts  devpts devpts
//	  /dev/shm  shm  tmpfs
//	  /dev/mqueue  mqueue  mqueue
//	demo/agent-probe/spec.go, buildContainerSpec, Linux.Namespaces:
//	  mount, ipc, uts
//
// A mount set is not something to re-derive: it is either the proven one or a
// deliberate change, and a deliberate change has to be made in both places.
func TestSpecMountsMatchTheProvenDemoSet(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}}, SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}

	if len(spec.Mounts) != len(mountList) {
		t.Fatalf("len(Mounts) = %d, want the demo's %d", len(spec.Mounts), len(mountList))
	}
	for i, want := range mountList {
		got := spec.Mounts[i]
		if got.Destination != want.Destination || got.Source != want.Source || got.Type != want.Type {
			t.Errorf("Mounts[%d] = {%s %s %s}, want {%s %s %s}",
				i, got.Destination, got.Source, got.Type, want.Destination, want.Source, want.Type)
		}
		if !reflect.DeepEqual(got.Options, want.Options) {
			t.Errorf("Mounts[%d].Options = %v, want %v", i, got.Options, want.Options)
		}
	}

	if spec.Linux == nil {
		t.Fatal("Linux is nil; the demo sets the mount/ipc/uts namespaces")
	}
	var gotNS []string
	for _, ns := range spec.Linux.Namespaces {
		gotNS = append(gotNS, ns.Type)
	}
	if !reflect.DeepEqual(gotNS, namespaceList) {
		t.Errorf("Namespaces = %v, want the demo's %v", gotNS, namespaceList)
	}

	// And no pid namespace: SandboxPidns on the request injects one, and a
	// pathless pid namespace here is what made exec fail.
	for _, ns := range gotNS {
		if ns == "pid" {
			t.Errorf("the spec names a pid namespace; the agent must inject the sandbox one")
		}
	}
}

// TestSpecEnvWithNoImageAndNoCallerUsesTheDemoDefaults keeps the proven demo
// environment reachable: the demo sent a fixed PATH/HOME/TERM set because
// nothing read an image config. With both sides empty, that set is still what
// an image-less container gets.
func TestSpecEnvWithNoImageAndNoCallerUsesTheDemoDefaults(t *testing.T) {
	spec, err := containerSpec(image.ImageConfig{Entrypoint: []string{"/bin/true"}}, SpecRequest{})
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

// ==== from spec_image_shared_test.go ====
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
