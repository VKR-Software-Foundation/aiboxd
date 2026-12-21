package assets

import (
	"fmt"
	"io"

	"aiboxd/internal/adapters/outbound/host/assets/cli"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// cmdStatus prints one line per asset: state, actual hash, pinned hash and
// source. Exit 0 only when every asset is present and correct — this is the
// command that answers "is my tree usable", so a non-zero exit is the answer.
func cmdStatus(dir string, args []string, stdout, stderr io.Writer) int {
	_, help, code := cli.ParseArgs("status", nil, args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, cli.VerbUsage("status"))
		return cli.ExitOK
	}
	if refuseArch(stderr) {
		return 1
	}

	fmt.Fprintf(stdout, "assets: %s\n", dir)
	bad := 0
	for _, a := range fetch.Plan(dir) {
		state, actual, err := fetch.Inspect(a)
		if err != nil || state != fetch.StateOK {
			bad++
		}
		pin := fetch.PinFor(a)
		if pin == "" {
			pin = "(none pinned)"
		}
		source := a.URL
		if source == "" {
			source = "carved from " + fetch.KataDiskImage
		}
		fmt.Fprintf(stdout, "  %-8s %s\n", state, a.Name)
		fmt.Fprintf(stdout, "           path:   %s\n", a.Path)
		fmt.Fprintf(stdout, "           actual: %s\n", actual)
		fmt.Fprintf(stdout, "           pinned: %s\n", pin)
		fmt.Fprintf(stdout, "           source: %s\n", source)
		if err != nil {
			fmt.Fprintf(stdout, "           error:  %v\n", err)
		}
	}
	if bad > 0 {
		fmt.Fprintf(stderr, "FAILED: %d of %d assets are missing or do not match their pin\n", bad, len(fetch.Plan(dir)))
		return 1
	}
	fmt.Fprintf(stdout, "all %d assets present and verified\n", len(fetch.Plan(dir)))
	return 0
}
