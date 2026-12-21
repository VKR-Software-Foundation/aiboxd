package resumespike

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// state carries what the probe observed across the two VM boot cycles, so the
// measurement is reportable even when an assertion fails.
type State struct {
	WritablePath string
	MarkerFirst  string
	MarkerSecond string
	BootIDFirst  string
	BootIDSecond string
	ExecOut      string
	RootfsOut    string
	ResolvFirst  string
	ResolvSecond string
	// SyncOut is "ok" or "failed", the guest's answer to the pre-stop flush;
	// SyncErr carries the diagnostic so a failure is reported as a failure and
	// not as a missing-word.
	SyncOut string
	SyncErr error
}

// Report prints what was measured, then the stable PASS line.
func (s *State) Report(w io.Writer) {
	fmt.Fprintf(w, "observed marker-before=%q marker-after=%q\n", s.MarkerFirst, s.MarkerSecond)
	fmt.Fprintf(w, "observed boot-id-before=%q boot-id-after=%q\n", s.BootIDFirst, s.BootIDSecond)
	fmt.Fprintf(w, "observed sync=%s\n", s.SyncOutDesc())
	fmt.Fprintf(w, "observed exec=%q container-rootfs=%q\n",
		strings.TrimSpace(s.ExecOut), firstLine(s.RootfsOut))
	fmt.Fprintf(w, "observed resolv-conf-before=%q resolv-conf-after=%q\n",
		firstLine(s.ResolvFirst), firstLine(s.ResolvSecond))
	fmt.Fprintln(w, PassLine)
}

// SyncOutDesc renders the guest flush for the report. The error is carried on a
// FAIL line so an operator who sees an empty marker can tell "the guest would
// not flush" from "the disk lost it anyway".
func (s *State) SyncOutDesc() string {
	switch {
	case s.SyncErr != nil:
		return "failed (" + s.SyncErr.Error() + ")"
	case s.SyncOut == "":
		return "not-attempted"
	default:
		return s.SyncOut
	}
}

// Check turns the measurements into the PASS/FAIL decision. It is one function
// so the claims are readable together and a test can drive each failure without
// a VM.
func (s *State) Check() error {
	switch {
	case strings.TrimSpace(s.MarkerFirst) != "" && s.MarkerSecond != s.MarkerFirst:
		return fmt.Errorf("marker did not survive resume: %q then %q", s.MarkerFirst, s.MarkerSecond)
	case strings.TrimSpace(s.MarkerFirst) == "":
		return errors.New("the marker was not written in lifetime 1")
	case s.SyncErr != nil:
		// The data was never flushed, so a lost marker from here on proves
		// nothing about the disk. Say that instead of blaming the resume.
		return fmt.Errorf("the guest filesystem was not flushed before stop: %w", s.SyncErr)
	case s.SyncOut != "ok":
		return fmt.Errorf("the guest filesystem flush did not report ok (%s)", s.SyncOutDesc())
	case s.BootIDFirst == "":
		return errors.New("boot id was empty in lifetime 1")
	case s.BootIDFirst == s.BootIDSecond:
		return fmt.Errorf("boot id did not change (%q): the second VM is not fresh", s.BootIDFirst)
	case strings.TrimSpace(s.ExecOut) != "ok":
		return fmt.Errorf("exec in lifetime 2 answered %q, want ok", s.ExecOut)
	case strings.TrimSpace(s.RootfsOut) == "":
		return errors.New("the container rootfs is empty in lifetime 2")
	case strings.TrimSpace(s.ResolvSecond) == "":
		return errors.New("the container's resolv.conf is empty in lifetime 2")
	}
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
