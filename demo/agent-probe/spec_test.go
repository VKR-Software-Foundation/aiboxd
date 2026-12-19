package main

import (
	"testing"

	agentgrpc "kata-agent-probe/internal/kata/protocols/grpc"
)

func TestBuildContainerSpecMinimal(t *testing.T) {
	spec := buildContainerSpec([]string{"/bin/sh", "-c", "echo hi"}, nil)

	if spec.Root == nil || spec.Root.Path == "" {
		t.Fatal("Root must point at the storage mount point")
	}
	if spec.Root.Path != containerRootfsMount {
		t.Fatalf("Root.Path = %q, want %q", spec.Root.Path, containerRootfsMount)
	}
	if spec.Process == nil {
		t.Fatal("Process missing")
	}
	if got := spec.Process.Cwd; got != "/" {
		t.Fatalf("Cwd = %q, want /", got)
	}
	if spec.Process.User == nil || spec.Process.User.UID != 0 || spec.Process.User.GID != 0 {
		t.Fatalf("User = %+v, want UID0 GID0", spec.Process.User)
	}
	if len(spec.Process.Args) != 3 || spec.Process.Args[0] != "/bin/sh" {
		t.Fatalf("Args = %v", spec.Process.Args)
	}
	if spec.Linux == nil {
		t.Fatal("Linux namespaces missing")
	}
	got := map[string]bool{}
	for _, ns := range spec.Linux.Namespaces {
		got[ns.Type] = true
	}
	// Kata's runtime strips the pid namespace before sending the spec
	// (kata_agent.go handlePidNamespace) and the agent re-adds it in
	// update_container_namespaces (rpc.rs:2158-2176). Sending our own pid ns
	// duplicates it and breaks ExecProcess with EINVAL, so it must be absent.
	if got["pid"] {
		t.Errorf("spec must NOT carry a pid namespace; the agent adds one")
	}
	for _, want := range []string{"mount", "ipc", "uts"} {
		if !got[want] {
			t.Errorf("namespace %q missing", want)
		}
	}

	mounts := map[string]bool{}
	for _, m := range spec.Mounts {
		mounts[m.Destination] = true
	}
	for _, want := range []string{"/proc", "/sys", "/dev"} {
		if !mounts[want] {
			t.Errorf("mount %q missing", want)
		}
	}
}

func TestContainerStorageUsesMMIOBlk(t *testing.T) {
	s := containerStorage()
	if s.Driver != "mmioblk" {
		t.Fatalf("driver = %q, want mmioblk", s.Driver)
	}
	if s.Source != "/dev/vdb" {
		t.Fatalf("source = %q, want /dev/vdb", s.Source)
	}
	if s.Fstype != "ext4" {
		t.Fatalf("fstype = %q, want ext4", s.Fstype)
	}
	if s.MountPoint != containerRootfsMount {
		t.Fatalf("mount_point = %q, want %q", s.MountPoint, containerRootfsMount)
	}
}

func TestExecProcessReusesSameShape(t *testing.T) {
	p := buildExecProcess("/bin/sh", []string{"-c", "id"})
	if p.Args[0] != "/bin/sh" {
		t.Fatalf("args %v", p.Args)
	}
	if p.Cwd != "/" {
		t.Fatalf("cwd %q", p.Cwd)
	}
	if p.User.UID != 0 {
		t.Fatalf("uid %d", p.User.UID)
	}
}

func TestContainerSpecHasCapabilities(t *testing.T) {
	// rustjail/src/container.rs:1010-1021 clones spec.process.capabilities when
	// the exec process has none and errors "missing process capabilities" if
	// the container process has no capabilities block at all.
	spec := buildContainerSpec([]string{"/bin/sh"}, nil)
	if spec.Process == nil || spec.Process.Capabilities == nil {
		t.Fatal("container Process.Capabilities must be set")
	}
	c := spec.Process.Capabilities
	for name, set := range map[string][]string{
		"Bounding":  c.Bounding,
		"Effective": c.Effective,
		"Permitted": c.Permitted,
	} {
		if len(set) == 0 {
			t.Errorf("%s capabilities empty", name)
		}
	}
	found := false
	for _, cap := range c.Bounding {
		if cap == "CAP_SYS_ADMIN" || cap == "CAP_CHOWN" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected baseline caps, got %v", c.Bounding)
	}
}

func TestExecProcessHasCapabilities(t *testing.T) {
	p := buildExecProcess("/bin/sh", []string{"-c", "id"})
	if p.Capabilities == nil {
		t.Fatal("exec Process.Capabilities must be set")
	}
}

var _ = (*agentgrpc.Spec)(nil)
