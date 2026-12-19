package kata

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"aiboxd/internal/domain"

	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
)

// assertSpecOK builds a spec and reports the error instead of taking the test
// down, so each test can assert both the shape and the failure mode.
func buildSpec(t *testing.T, cfg domain.ImageConfig, req specRequest) (*agentgrpc.Spec, error) {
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
	cfg := domain.ImageConfig{
		Entrypoint: []string{"/bin/server"},
		Cmd:        []string{"--port", "8080"},
	}

	spec, err := buildSpec(t, cfg, specRequest{})
	if err != nil {
		t.Fatalf("containerSpec = error %v, want a runnable spec for an image with a command", err)
	}

	want := []string{"/bin/server", "--port", "8080"}
	if got := spec.Process.Args; !reflect.DeepEqual(got, want) {
		t.Fatalf("Process.Args = %v, want Entrypoint++Cmd %v", got, want)
	}

	t.Run("entrypoint_only", func(t *testing.T) {
		spec, err := buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}}, specRequest{})
		if err != nil {
			t.Fatalf("containerSpec = %v", err)
		}
		if got, want := spec.Process.Args, []string{"/bin/true"}; !reflect.DeepEqual(got, want) {
			t.Errorf("Args = %v, want %v", got, want)
		}
	})

	t.Run("cmd_only", func(t *testing.T) {
		// An image with CMD but no ENTRYPOINT runs the CMD itself.
		spec, err := buildSpec(t, domain.ImageConfig{Cmd: []string{"/bin/sh", "-c", "true"}}, specRequest{})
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
	cfg := domain.ImageConfig{
		Entrypoint: []string{"/bin/server"},
		Cmd:        []string{"--port", "8080"},
	}
	caller := []string{"/bin/sh"}

	spec, err := buildSpec(t, cfg, specRequest{Args: caller})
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
	cfg := domain.ImageConfig{
		Entrypoint: []string{"/bin/server"},
		Env:        []string{"PATH=/usr/local/bin", "IMAGE_ONLY=1", "SHARED=image"},
	}
	req := specRequest{Env: []string{"SHARED=request", "REQUEST_ONLY=2"}}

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
		spec, err := buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}, Env: []string{"A=1", "B=2"}}, specRequest{})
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
	spec, err := buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}}, specRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if got := spec.Process.Cwd; got != "/" {
		t.Errorf("Cwd = %q, want %q when WorkingDir is empty", got, "/")
	}

	spec, err = buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}, WorkingDir: "/app"}, specRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if got := spec.Process.Cwd; got != "/app" {
		t.Errorf("Cwd = %q, want the image WorkingDir %q", got, "/app")
	}
}

// TestSpecUserNumericUIDGIDIsParsed pins "USER uid:gid". Both numbers reach
// the spec unchanged; no resolution against the rootfs is needed for this form.
func TestSpecUserNumericUIDGIDIsParsed(t *testing.T) {
	tests := []struct {
		name    string
		user    string
		wantUID uint32
		wantGID uint32
	}{
		{name: "uid_and_gid", user: "1000:1001", wantUID: 1000, wantGID: 1001},
		{name: "nobody_group", user: "65534:65534", wantUID: 65534, wantGID: 65534},
		{name: "explicit_root", user: "0:0", wantUID: 0, wantGID: 0},
		{name: "empty_user_is_root", user: "", wantUID: 0, wantGID: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}, User: tt.user}, specRequest{})
			if err != nil {
				t.Fatalf("containerSpec(%q) = %v", tt.user, err)
			}
			if spec.Process.User == nil {
				t.Fatal("Process.User is nil")
			}
			if got := spec.Process.User.UID; got != tt.wantUID {
				t.Errorf("User.UID = %d, want %d", got, tt.wantUID)
			}
			if got := spec.Process.User.GID; got != tt.wantGID {
				t.Errorf("User.GID = %d, want %d", got, tt.wantGID)
			}
		})
	}
}

// TestSpecUIDOnlyGIDFollowsTheConfiguredPolicy pins that the uid-only form's
// gid is configuration, not a decision compiled into the builder.
//
// CONVENTION: "USER 1000" carries no group, so the gid comes from
// specRequest.GIDPolicy. domain.GIDRoot puts the process in the root group;
// domain.GIDFromUID reuses the uid. Both are implemented and neither is argued
// for here: the operator selects one, and DefaultUserGroupPolicy is only the
// compiled-in default. The neighbouring zero-value test covers the unset case.
func TestSpecUIDOnlyGIDFollowsTheConfiguredPolicy(t *testing.T) {
	att := testAttachment()
	cfg := domain.ImageConfig{Entrypoint: []string{"/bin/true"}, User: "1000"}

	tests := []struct {
		name    string
		req     specRequest
		wantGID uint32
	}{
		{name: "from-uid", req: specRequest{GIDPolicy: domain.GIDFromUID}, wantGID: 1000},
		{name: "root", req: specRequest{GIDPolicy: domain.GIDRoot}, wantGID: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			create, err := CreateContainerFromImage("sb", "c", att, cfg, tt.req)
			if err != nil {
				t.Fatalf("CreateContainerFromImage(%v) = %v", tt.req.GIDPolicy, err)
			}
			if create.OCI == nil || create.OCI.Process == nil || create.OCI.Process.User == nil {
				t.Fatalf("CreateContainerFromImage(%v) built no Process.User", tt.req.GIDPolicy)
			}
			if got := create.OCI.Process.User.UID; got != 1000 {
				t.Errorf("Process.User.UID = %d, want 1000; the policy only decides the gid", got)
			}
			if got := create.OCI.Process.User.GID; got != tt.wantGID {
				t.Errorf("Process.User.GID = %d, want %d under policy %v", got, tt.wantGID, tt.req.GIDPolicy)
			}
		})
	}
}

// TestSpecUIDOnlyZeroValueRequestIsTheDefaultGID pins that an unset policy is
// not a third behaviour.
//
// PauseContainer and CreateContainer construct specRequest without GIDPolicy,
// so every one of those reaches the builder as UserGroupPolicy(0). This asserts
// the observable result of that, not the constant: the same uid-only image
// through a zero-value specRequest must land in the root group, with the uid
// from the image, exactly as the default policy says.
func TestSpecUIDOnlyZeroValueRequestIsTheDefaultGID(t *testing.T) {
	spec, err := buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}, User: "1000"}, specRequest{})
	if err != nil {
		t.Fatalf("containerSpec with a zero-value specRequest = %v", err)
	}
	if spec.Process.User.UID != 1000 {
		t.Errorf("Process.User.UID = %d, want 1000 from the image", spec.Process.User.UID)
	}
	if spec.Process.User.GID != 0 {
		t.Fatalf("Process.User.GID = %d, want 0; an unset policy must be the default (root group), not another behaviour", spec.Process.User.GID)
	}
}

// TestSpecUserNameReturnsANamedErrorNotRoot is the security rule of this
// implementation.
//
// A named user ("USER nobody") needs /etc/passwd from the applied rootfs to
// become a number. This builder has no rootfs view, so it cannot resolve it.
// The defect to prevent is a fallback to 0: a container that says USER nobody
// and runs as root is a privilege escalation that produces no error anywhere.
// The spec must therefore be absent — nil — not a root spec.
func TestSpecUserNameReturnsANamedErrorNotRoot(t *testing.T) {
	for _, user := range []string{"nobody", "nobody:nogroup", "app", "app:staff"} {
		t.Run(user, func(t *testing.T) {
			spec, err := buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}, User: user}, specRequest{})
			if err == nil {
				t.Fatalf("containerSpec(User=%q) = %+v, nil; a named user must not be silently resolved", user, spec)
			}
			if spec != nil {
				t.Fatalf("containerSpec(User=%q) returned a spec alongside its error; a partially built spec is how a root spec reaches the guest: %+v", user, spec.Process.User)
			}
			if !errors.Is(err, domain.ErrUserNameNeedsRootfsResolution) {
				t.Fatalf("error %v is not errors.Is(err, domain.ErrUserNameNeedsRootfsResolution)", err)
			}
			if !strings.Contains(err.Error(), user) {
				t.Errorf("error %q does not name the user it refused", err)
			}
			if !strings.Contains(err.Error(), "/etc/passwd") {
				t.Errorf("error %q does not say what would be needed to resolve a name", err)
			}
		})
	}
}

// TestSpecCapabilitiesIgnoreTheImage pins that capabilities are ours, not the
// image's. An OCI image config carries no capability field, so a builder that
// read one — or that let a label opt in — would be honouring a field the spec
// does not define, and rustjail applies exactly what the spec names.
func TestSpecCapabilitiesIgnoreTheImage(t *testing.T) {
	// There is no Capabilities field on domain.ImageConfig by design. A
	// label that asks for one must change nothing either.
	cfg := domain.ImageConfig{
		Entrypoint: []string{"/bin/true"},
		Labels: map[string]string{
			"org.example.capabilities": "CAP_SYS_ADMIN,CAP_SYS_PTRACE",
			"caps":                     "all",
		},
		User: "0:0",
	}

	spec, err := buildSpec(t, cfg, specRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}

	caps := spec.Process.Capabilities
	if caps == nil {
		t.Fatal("Process.Capabilities is nil")
	}
	if !reflect.DeepEqual(sortedCopy(caps.Bounding), sortedCopy(wantCapabilities)) {
		t.Fatalf("Bounding = %v, want the Moby defaults %v; the image must not alter the capability set",
			caps.Bounding, wantCapabilities)
	}
	for _, banned := range []string{"CAP_SYS_ADMIN", "CAP_SYS_PTRACE"} {
		if contains(caps.Bounding, banned) {
			t.Errorf("capability %q came from the image; images do not carry capabilities", banned)
		}
	}

	// The domain type must not grow a capability field: this is the structural
	// half of the rule, and it fails on a rename too so the intent is revisited.
	typ := reflect.TypeOf(domain.ImageConfig{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if strings.Contains(strings.ToLower(f.Name), "capab") {
			t.Errorf("domain.ImageConfig grew field %q; an OCI image config has no capability field", f.Name)
		}
	}
}

// TestSpecEmptyEntrypointAndCmdIsANamedError pins the non-runnable image. An
// empty argv does not fail at build time anywhere else: it reaches the agent,
// and the guest's failure names nothing the caller can act on.
func TestSpecEmptyEntrypointAndCmdIsANamedError(t *testing.T) {
	spec, err := buildSpec(t, domain.ImageConfig{}, specRequest{})
	if err == nil {
		t.Fatalf("containerSpec(empty image config) = %+v, nil; an image with no command is not runnable", spec)
	}
	if spec != nil {
		t.Fatalf("containerSpec returned a spec alongside its error: %+v", spec.Process.Args)
	}
	if !errors.Is(err, domain.ErrEmptyCommand) {
		t.Fatalf("error %v is not errors.Is(err, domain.ErrEmptyCommand)", err)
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
	spec, err := buildSpec(t, domain.ImageConfig{Entrypoint: []string{"/bin/true"}}, specRequest{})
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
