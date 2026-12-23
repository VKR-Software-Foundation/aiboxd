package fetch

import (
	"fmt"
	"io"

	"aiboxd/internal/adapters/outbound/host/assets/cli"
)

// Run downloads, extracts and carves every asset.
//
// -force re-downloads even when the installed file already matches its pin.
// -dry-run prints the plan and touches nothing: no network, no files.
func (d Deps) Run(dir string, args []string, stdout, stderr io.Writer) int {
	fs, help, code := cli.ParseVerb("fetch", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, cli.VerbUsage("fetch"))
		return cli.ExitOK
	}
	if err := d.CheckArch(); err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return 1
	}
	// Read the flags AFTER Parse: a value read while building the set is the
	// default, so -dry-run would be ignored and -force would always be false
	// (or, worse, always true, depending on the zero value).
	force := cli.BoolValue(fs, "force")
	dryRun := cli.BoolValue(fs, "dry-run")

	if dryRun {
		d.printPlan(dir, stdout)
		fmt.Fprintln(stdout, "dry run: nothing was downloaded, extracted or written")
		return 0
	}

	if d.Progress.Writer == nil {
		d.Progress.Writer = stderr
	}
	if err := d.FetchAll(dir, force, stdout); err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return 1
	}
	return 0
}

// Run is Run with the production dependencies.
func Run(dir string, args []string, stdout, stderr io.Writer) int {
	return Deps{}.Run(dir, args, stdout, stderr)
}

// printPlan is the dry-run output: every output path with its source and pin,
// as data and not as prose, so it can be diffed.
func (d Deps) printPlan(dir string, stdout io.Writer) {
	fmt.Fprintf(stdout, "assets root: %s\n", dir)
	for _, a := range d.Plan(dir) {
		state, actual, _ := d.Inspect(a)
		fmt.Fprintf(stdout, "  output: %s\n", a.Path)
		fmt.Fprintf(stdout, "  state:  %s", state)
		if actual != "-" && actual != "" {
			fmt.Fprintf(stdout, " (%s)", actual)
		}
		fmt.Fprintln(stdout)
		switch {
		case a.IsSymlink():
			fmt.Fprintf(stdout, "  action: symlink -> %s\n", a.LinkTarget)
		case a.Group == GroupKata && a.Name == "p1.erofs":
			fmt.Fprintf(stdout, "  action: download %s, extract %s, carve partition 1, verify erofs magic\n",
				a.URL, KataDiskImage)
		case a.Group == GroupKata:
			fmt.Fprintf(stdout, "  action: download %s, extract %s\n", a.URL, KataMembersDir+a.Name)
		default:
			fmt.Fprintf(stdout, "  action: download %s, extract %s\n", a.URL, a.Name)
		}
		fmt.Fprintf(stdout, "  source: %s\n", sourceLabel(a))
		fmt.Fprintf(stdout, "  pin:    %s\n", pinLabel(a))
	}
}

// sourceLabel is the URL, or "carved from ..." for the erofs, so status and
// the plan agree about where each output comes from.
func sourceLabel(a Asset) string {
	if a.Group == GroupKata && a.Name == "p1.erofs" {
		return "carved from " + KataDiskImage + " in " + a.URL
	}
	return a.URL
}

// pinLabel names the pin and whether it is published or TOFU.
func pinLabel(a Asset) string {
	if a.IsSymlink() {
		return "(symlink, no hash)"
	}
	switch {
	case a.Pin == "":
		return "(none pinned, TOFU)"
	case a.Group == GroupFirecracker:
		return a.Pin + " (published, SHA256SUMS)"
	default:
		return a.Pin + " (TOFU, observed)"
	}
}

// FetchAll is the real fetch: two archive downloads and their extraction, each
// skipped when its outputs already match their pins.
//
// The idempotence rule: a group is skipped only when EVERY output it produces
// is present and correct. A partially-installed group is repaired, which is
// what makes a second run after an interrupted first run converge instead of
// failing forever on the half-written file.
func (d Deps) FetchAll(dir string, force bool, stdout io.Writer) error {
	if err := d.CheckArch(); err != nil {
		return err
	}
	plan := d.Plan(dir)

	fc := groupAssets(plan, GroupFirecracker)
	fcDone, err := d.groupPresent(fc, force, stdout)
	if err != nil {
		return err
	}
	if !fcDone {
		if err := d.FetchFirecrackerGroup(dir, force, stdout); err != nil {
			return err
		}
	}

	kata := groupAssets(plan, GroupKata)
	kataDone, err := d.groupPresent(kata, force, stdout)
	if err != nil {
		return err
	}
	if !kataDone {
		if err := d.FetchKataGroup(dir, force, stdout); err != nil {
			return err
		}
	}

	// Final gate: everything must now be present and correct, or the run is a
	// failure even though each step reported success.
	for _, a := range plan {
		state, actual, ierr := d.Inspect(a)
		if state != StateOK {
			return fmt.Errorf("%s is %s after fetch (%v)", a.Path, state, ierr)
		}
		if !a.IsSymlink() && d.PinFor(a) != "" && actual != d.PinFor(a) {
			return fmt.Errorf("%s: sha256 %s does not match the pin %s", a.Path, actual, d.PinFor(a))
		}
	}
	fmt.Fprintf(stdout, "all %d assets present and verified under %s\n", len(plan), dir)
	return nil
}

// FetchAll is FetchAll with the production dependencies.
func FetchAll(dir string, force bool, stdout io.Writer) error {
	return Deps{}.FetchAll(dir, force, stdout)
}

// groupAssets filters the plan by group, preserving plan order.
func groupAssets(plan []Asset, group string) []Asset {
	out := make([]Asset, 0, len(plan))
	for _, a := range plan {
		if a.Group == group {
			out = append(out, a)
		}
	}
	return out
}

// groupPresent reports whether every asset in the group is present and
// correct, printing the per-asset line.
//
// A present-but-mismatched file is a HARD ERROR unless -force: silently
// re-downloading over a tampered binary would make a corrupted tree look
// repaired, and the whole point of the pin is that it is checked before
// anything is replaced.
func (d Deps) groupPresent(group []Asset, force bool, stdout io.Writer) (bool, error) {
	all := true
	for _, a := range group {
		state, _, err := d.Inspect(a)
		switch state {
		case StateOK:
			fmt.Fprintf(stdout, "verified %s\n", a.Name)
			continue
		case StateAbsent:
			all = false
			continue
		default:
			if !force {
				return false, fmt.Errorf("%s: %w (re-run with -force to replace it)", a.Path, err)
			}
			fmt.Fprintf(stdout, "replacing %s: %v\n", a.Name, err)
			all = false
		}
	}
	return all, nil
}
