package resumespike

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// state carries what the probe observed across the two VM boot cycles, so the
// measurement is reportable even when an assertion fails.
type state struct {
	writablePath string
	markerFirst  string
	markerSecond string
	bootIDFirst  string
	bootIDSecond string
	execOut      string
	rootfsOut    string
	resolvFirst  string
	resolvSecond string
	// syncOut is "ok" or "failed", the guest's answer to the pre-stop flush;
	// syncErr carries the diagnostic so a failure is reported as a failure and
	// not as a missing-word.
	syncOut string
	syncErr error
}

// report prints what was measured, then the stable PASS line.
func (s *state) report(w io.Writer) {
	fmt.Fprintf(w, "observed marker-before=%q marker-after=%q\n", s.markerFirst, s.markerSecond)
	fmt.Fprintf(w, "observed boot-id-before=%q boot-id-after=%q\n", s.bootIDFirst, s.bootIDSecond)
	fmt.Fprintf(w, "observed sync=%s\n", s.syncOutDesc())
	fmt.Fprintf(w, "observed exec=%q container-rootfs=%q\n",
		strings.TrimSpace(s.execOut), firstLine(s.rootfsOut))
	fmt.Fprintf(w, "observed resolv-conf-before=%q resolv-conf-after=%q\n",
		firstLine(s.resolvFirst), firstLine(s.resolvSecond))
	fmt.Fprintln(w, passLine)
}

// syncOutDesc renders the guest flush for the report. The error is carried on a
// FAIL line so an operator who sees an empty marker can tell "the guest would
// not flush" from "the disk lost it anyway".
func (s *state) syncOutDesc() string {
	switch {
	case s.syncErr != nil:
		return "failed (" + s.syncErr.Error() + ")"
	case s.syncOut == "":
		return "not-attempted"
	default:
		return s.syncOut
	}
}

// check turns the measurements into the PASS/FAIL decision. It is one function
// so the claims are readable together and a test can drive each failure without
// a VM.
func (s *state) check() error {
	switch {
	case strings.TrimSpace(s.markerFirst) != "" && s.markerSecond != s.markerFirst:
		return fmt.Errorf("marker did not survive resume: %q then %q", s.markerFirst, s.markerSecond)
	case strings.TrimSpace(s.markerFirst) == "":
		return errors.New("the marker was not written in lifetime 1")
	case s.syncErr != nil:
		// The data was never flushed, so a lost marker from here on proves
		// nothing about the disk. Say that instead of blaming the resume.
		return fmt.Errorf("the guest filesystem was not flushed before stop: %w", s.syncErr)
	case s.syncOut != "ok":
		return fmt.Errorf("the guest filesystem flush did not report ok (%s)", s.syncOutDesc())
	case s.bootIDFirst == "":
		return errors.New("boot id was empty in lifetime 1")
	case s.bootIDFirst == s.bootIDSecond:
		return fmt.Errorf("boot id did not change (%q): the second VM is not fresh", s.bootIDFirst)
	case strings.TrimSpace(s.execOut) != "ok":
		return fmt.Errorf("exec in lifetime 2 answered %q, want ok", s.execOut)
	case strings.TrimSpace(s.rootfsOut) == "":
		return errors.New("the container rootfs is empty in lifetime 2")
	case strings.TrimSpace(s.resolvSecond) == "":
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
