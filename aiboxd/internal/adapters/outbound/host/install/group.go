package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
)

// groupName is the group that grants client commands read access to the token.
const groupName = "aiboxd"

// defaultLookupGroup resolves a group name through the system group database.
func defaultLookupGroup(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return 0, fmt.Errorf("group %s has non-numeric gid %q: %w", name, g.Gid, err)
	}
	return gid, nil
}

// defaultGroupAdd creates a group with groupadd, directly and with no shell. A
// missing groupadd returns exec.ErrNotFound so the caller can warn and skip.
func defaultGroupAdd(name string) error {
	path, err := exec.LookPath("groupadd")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return exec.ErrNotFound
		}
		return err
	}
	return exec.Command(path, "--force", name).Run()
}

// lookupGroup resolves the group lookup dependency, defaulting to os/user.
func (o *Opts) lookupGroup() func(string) (int, error) {
	if o.LookupGroup != nil {
		return o.LookupGroup
	}
	return defaultLookupGroup
}

// groupAdd resolves the group creation dependency, defaulting to groupadd.
func (o *Opts) groupAdd() func(string) error {
	if o.GroupAdd != nil {
		return o.GroupAdd
	}
	return defaultGroupAdd
}

// ensureGroup makes the aiboxd group exist for a live install and returns its
// gid plus whether group access is available. A missing groupadd warns and
// continues without group access; any other groupadd failure is fatal.
func ensureGroup(opts *Opts, stderr io.Writer) (int, bool, int) {
	if opts.DestDir != "" {
		return 0, false, ExitOK
	}
	lookup := opts.lookupGroup()
	gid, err := lookup(groupName)
	if err == nil {
		return gid, true, ExitOK
	}
	if !isMissingGroupError(err) {
		fmt.Fprintf(stderr, "aiboxd install: look up group %s: %v\n", groupName, err)
		return 0, false, ExitFail
	}
	if err := opts.groupAdd()(groupName); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			fmt.Fprintf(stderr, "aiboxd install: warning: groupadd not found; skipped creating the %s group\n", groupName)
			return 0, false, ExitOK
		}
		fmt.Fprintf(stderr, "aiboxd install: groupadd %s: %v\n", groupName, err)
		return 0, false, ExitFail
	}
	gid, err = lookup(groupName)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: look up group %s after groupadd: %v\n", groupName, err)
		return 0, false, ExitFail
	}
	return gid, true, ExitOK
}

// isMissingGroupError reports whether a group lookup failed because the group
// does not exist (the only case that should trigger groupadd).
func isMissingGroupError(err error) bool {
	var unknown user.UnknownGroupError
	if errors.As(err, &unknown) {
		return true
	}
	return errors.Is(err, os.ErrNotExist)
}

// groupInstructionUser names SUDO_USER when it is a real user, otherwise the
// literal $USER so the operator's shell expands it.
func groupInstructionUser() string {
	u := os.Getenv("SUDO_USER")
	if u != "" && u != "root" {
		return u
	}
	return "$USER"
}

// printGroupInstruction prints the one-time Docker-style instruction for
// joining the aiboxd group; it never adds a user itself.
func printGroupInstruction(stdout io.Writer) {
	fmt.Fprintln(stdout, "aiboxd group access: add your user with")
	fmt.Fprintf(stdout, "  sudo usermod -aG %s %s\n", groupName, groupInstructionUser())
	fmt.Fprintf(stdout, "then re-login (or run `newgrp %s`) so client commands work without sudo.\n", groupName)
	fmt.Fprintln(stdout, "warning: members of the aiboxd group can read the daemon's bearer credential; treat group membership as API access.")
}
