package assets

import (
	"fmt"
	"io"

	"aiboxd/internal/adapters/outbound/host/assets/cli"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// cmdVerify hashes every asset and writes nothing. Exit non-zero on any
// mismatch or absence.
func cmdVerify(dir string, args []string, stdout, stderr io.Writer) int {
	_, help, code := cli.ParseArgs("verify", nil, args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, cli.VerbUsage("verify"))
		return cli.ExitOK
	}
	if refuseArch(stderr) {
		return 1
	}

	bad := 0
	for _, a := range fetch.Plan(dir) {
		state, actual, err := fetch.Inspect(a)
		if state != fetch.StateOK {
			bad++
			fmt.Fprintf(stdout, "%-10s %s: %v\n", state, a.Path, err)
			continue
		}
		fmt.Fprintf(stdout, "ok         %s %s\n", a.Path, actual)
	}
	if bad > 0 {
		fmt.Fprintf(stderr, "FAILED: %d of %d assets failed verification\n", bad, len(fetch.Plan(dir)))
		return 1
	}
	fmt.Fprintf(stdout, "all %d assets present and verified\n", len(fetch.Plan(dir)))
	return 0
}
