package tests

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"aiboxd/internal/domain/guestfs"
)

type fakeStagingSource struct {
	calls []string
}

func (f *fakeStagingSource) Next(entry string) string {
	f.calls = append(f.calls, entry)
	return fmt.Sprintf("/tmp/fake-staging-%d", len(f.calls))
}

func newTestService(t *testing.T, staging guestfs.StagingNameSource) *guestfs.Service {
	t.Helper()
	return guestfs.NewService(guestfs.Deps{Staging: staging})
}

func TestServiceReadFileErrorPaths(t *testing.T) {
	svc := newTestService(t, &fakeStagingSource{})

	t.Run("nil exec", func(t *testing.T) {
		if _, err := svc.ReadFile(nil, "/x"); !errors.Is(err, guestfs.ErrNoExec) {
			t.Fatalf("err = %v, want ErrNoExec", err)
		}
	})

	t.Run("probe transport error", func(t *testing.T) {
		sentinel := errors.New("channel down")
		_, err := svc.ReadFile(func(guestfs.Command) (guestfs.ExecResult, error) {
			return guestfs.ExecResult{}, sentinel
		}, "/x")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want transport error", err)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		_, err := svc.ReadFile(func(guestfs.Command) (guestfs.ExecResult, error) {
			return guestfs.ExecResult{ExitCode: 1}, nil
		}, "/x")
		if !errors.Is(err, guestfs.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("probe refusal", func(t *testing.T) {
		_, err := svc.ReadFile(func(guestfs.Command) (guestfs.ExecResult, error) {
			return guestfs.ExecResult{ExitCode: 2, Stderr: []byte("denied")}, nil
		}, "/x")
		var gf *guestfs.GuestFailure
		if !errors.As(err, &gf) {
			t.Fatalf("err = %v, want *GuestFailure", err)
		}
		if gf.ExitCode != 2 || gf.Message != "denied" {
			t.Fatalf("guest failure = %+v, want exit 2 and message denied", gf)
		}
	})

	t.Run("cat transport error", func(t *testing.T) {
		sentinel := errors.New("cat channel down")
		calls := 0
		_, err := svc.ReadFile(func(guestfs.Command) (guestfs.ExecResult, error) {
			calls++
			if calls == 1 {
				return guestfs.ExecResult{ExitCode: 0}, nil
			}
			return guestfs.ExecResult{}, sentinel
		}, "/x")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want cat transport error", err)
		}
	})

	t.Run("cat refusal", func(t *testing.T) {
		calls := 0
		_, err := svc.ReadFile(func(guestfs.Command) (guestfs.ExecResult, error) {
			calls++
			if calls == 1 {
				return guestfs.ExecResult{ExitCode: 0}, nil
			}
			return guestfs.ExecResult{ExitCode: 5}, nil
		}, "/x")
		var gf *guestfs.GuestFailure
		if !errors.As(err, &gf) {
			t.Fatalf("err = %v, want *GuestFailure", err)
		}
		if gf.ExitCode != 5 || gf.Message != "no output" {
			t.Fatalf("guest failure = %+v, want exit 5 and no output", gf)
		}
	})

	t.Run("success returns bytes", func(t *testing.T) {
		calls := 0
		got, err := svc.ReadFile(func(cmd guestfs.Command) (guestfs.ExecResult, error) {
			calls++
			if calls == 1 {
				return guestfs.ExecResult{ExitCode: 0}, nil
			}
			if cmd.Path != "cat" {
				t.Fatalf("second command path = %q, want cat", cmd.Path)
			}
			return guestfs.ExecResult{ExitCode: 0, Stdout: []byte{0x00, 0xff}}, nil
		}, "/x")
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if len(got) != 2 || got[0] != 0x00 || got[1] != 0xff {
			t.Fatalf("ReadFile bytes = %v, want [0 255]", got)
		}
	})
}

func TestServiceMkdirErrorPaths(t *testing.T) {
	svc := newTestService(t, &fakeStagingSource{})

	t.Run("nil exec", func(t *testing.T) {
		if err := svc.Mkdir(nil, "/d"); !errors.Is(err, guestfs.ErrNoExec) {
			t.Fatalf("err = %v, want ErrNoExec", err)
		}
	})

	t.Run("transport error", func(t *testing.T) {
		sentinel := errors.New("channel down")
		err := svc.Mkdir(func(guestfs.Command) (guestfs.ExecResult, error) {
			return guestfs.ExecResult{}, sentinel
		}, "/d")
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want transport error", err)
		}
	})

	t.Run("guest refusal", func(t *testing.T) {
		err := svc.Mkdir(func(guestfs.Command) (guestfs.ExecResult, error) {
			return guestfs.ExecResult{ExitCode: 3, Stderr: []byte("exists")}, nil
		}, "/d")
		var gf *guestfs.GuestFailure
		if !errors.As(err, &gf) {
			t.Fatalf("err = %v, want *GuestFailure", err)
		}
		if gf.ExitCode != 3 || gf.Message != "exists" {
			t.Fatalf("guest failure = %+v, want exit 3 and exists", gf)
		}
	})

	t.Run("success", func(t *testing.T) {
		var got guestfs.Command
		err := svc.Mkdir(func(cmd guestfs.Command) (guestfs.ExecResult, error) {
			got = cmd
			return guestfs.ExecResult{ExitCode: 0}, nil
		}, "/d")
		if err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if got.Path != "mkdir" || strings.Join(got.Args, " ") != "-p /d" {
			t.Fatalf("mkdir command = %+v, want mkdir -p /d", got)
		}
	})
}

func TestServiceFileWriteCommandsUsesStagingSource(t *testing.T) {
	staging := &fakeStagingSource{}
	svc := newTestService(t, staging)
	f := guestfs.GuestFile{Path: "/vercel/sandbox/a.txt", Mode: 0o644, Content: []byte("x")}

	cmds, tmp, err := svc.FileWriteCommands(f)
	if err != nil {
		t.Fatalf("FileWriteCommands: %v", err)
	}
	if tmp != "/tmp/fake-staging-1" {
		t.Fatalf("staging = %q, want the source's next name", tmp)
	}
	if len(staging.calls) != 1 || staging.calls[0] != f.Path {
		t.Fatalf("staging source calls = %v, want one call for %q", staging.calls, f.Path)
	}
	if len(cmds) != 3 {
		t.Fatalf("commands = %d, want open + append + install", len(cmds))
	}
	for i, cmd := range cmds {
		if !strings.Contains(strings.Join(cmd.Args, " "), tmp) {
			t.Fatalf("command %d does not address staging %q: %v", i, tmp, cmd.Args)
		}
	}

	dirStaging := &fakeStagingSource{}
	dirSvc := newTestService(t, dirStaging)
	dirCmds, dirTmp, err := dirSvc.FileWriteCommands(guestfs.GuestFile{
		Path: "/vercel/sandbox/dir", Mode: 0o755, Dir: true,
	})
	if err != nil {
		t.Fatalf("FileWriteCommands for directory: %v", err)
	}
	if dirTmp != "" {
		t.Fatalf("directory staging = %q, want empty", dirTmp)
	}
	if len(dirStaging.calls) != 0 {
		t.Fatalf("directory consumed staging names: %v", dirStaging.calls)
	}
	if len(dirCmds) != 1 {
		t.Fatalf("directory commands = %d, want one mkdir/chmod command", len(dirCmds))
	}
}

func TestServiceFileWriteCommandsValidationDoesNotConsumeStaging(t *testing.T) {
	for _, tc := range []struct {
		name string
		file guestfs.GuestFile
		want error
	}{
		{
			name: "path too long",
			file: guestfs.GuestFile{
				Path: "/" + strings.Repeat("a", 4095), Mode: 0o644, Content: []byte("x"),
			},
			want: guestfs.ErrBadPath,
		},
		{
			name: "unwritable name",
			file: guestfs.GuestFile{Path: "/", Mode: 0o644, Content: []byte("x")},
			want: guestfs.ErrUnwritableName,
		},
		{
			name: "content too large",
			file: guestfs.GuestFile{
				Path: "/vercel/sandbox/big", Mode: 0o644,
				Content: make([]byte, guestfs.MaxEntry+1),
			},
			want: guestfs.ErrTooLarge,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			staging := &fakeStagingSource{}
			svc := newTestService(t, staging)
			_, _, err := svc.FileWriteCommands(tc.file)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(staging.calls) != 0 {
				t.Fatalf("refused file consumed staging names: %v", staging.calls)
			}
		})
	}
}

func TestServiceChunkTmpDelegatesToStagingSource(t *testing.T) {
	staging := &fakeStagingSource{}
	svc := newTestService(t, staging)
	if got := svc.ChunkTmp("/a/b"); got != "/tmp/fake-staging-1" {
		t.Fatalf("ChunkTmp = %q, want the staging source's next name", got)
	}
	if len(staging.calls) != 1 || staging.calls[0] != "/a/b" {
		t.Fatalf("staging source calls = %v, want one call for /a/b", staging.calls)
	}
}

func TestServiceStagingNamesAreUniquePerCall(t *testing.T) {
	svc := newTestService(t, guestfs.NewStagingNames())
	first := svc.ChunkTmp("/vercel/sandbox/same.txt")
	second := svc.ChunkTmp("/vercel/sandbox/same.txt")
	if first == second {
		t.Fatalf("two staging names for the same entry collide at %q", first)
	}
	for _, name := range []string{first, second} {
		if !strings.HasPrefix(name, "/tmp/") {
			t.Fatalf("staging name %q is not under /tmp", name)
		}
		if len(name) != 83 {
			t.Fatalf("staging name %q is %d bytes, want fixed 83", name, len(name))
		}
	}
}

func TestServicePanicsWithoutStagingSource(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("NewService accepted a nil Staging source")
		}
		err, ok := r.(error)
		if !ok || !errors.Is(err, guestfs.ErrMisconfigured) {
			t.Fatalf("panic = %v, want an error wrapping ErrMisconfigured", r)
		}
	}()
	guestfs.NewService(guestfs.Deps{})
}
