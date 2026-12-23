package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/ui"
	wireclient "aiboxd/internal/adapters/outbound/client"
)

// This file is the two READ verbs against a running daemon, `create` and the
// `list`/`get` pair.
//
// create is here rather than with the mutating verbs because its body is a
// single request whose answer is printed, exactly like list and get: it holds no
// session and resumes nothing. exec, start and stop — which act on a session that
// outlives the invocation — are in exec.go and startstop.go.

// human line goes to stderr, where it is read and not parsed.
func CreateCmd(args []string, stdout, stderr io.Writer) int {
	return CreateCmdAs("create", args, stdout, stderr)
}

// CreateCmdAs is CreateCmd under the verb key verb, so the `sandbox` group's
// create has its own page and usage text.
func CreateCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	req, sourceDesc, err := createRequestFor(verb, inv.Flags)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	sb, err := inv.Client.Create(context.Background(), req)
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if inv.Flags.JSON {
		if err := options.WriteJSON(stdout, sb); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintln(stdout, sb.Name)
	fmt.Fprintf(stderr, "created %s: session=%s status=%s %s=%s\n",
		sb.Name, sb.CurrentSessionID, sb.Status, sourceDesc.kind, sourceDesc.value)
	return options.ExitOK
}

// createSource is what the create request was built FROM, for the human line.
type createSource struct {
	kind  string
	value string
}

// createRequestFor turns the verb's flags into the create body.
//
// -image and -source-snapshot are ALTERNATIVE sources, and both together is a
// usage error rather than a precedence rule: the route refuses an image beside a
// source, and a CLI that silently picked one would send a create the operator did
// not ask for.
//
// A snapshot create sends `source` and NO image at all, because the route's check
// is on the image STRING: an empty `image:""` key is still a second source to a
// server that keys on presence, and the SDK's own create sends image only when
// the caller set one (api-client.js:169-198).
func createRequestFor(verb string, vf *flags.Flags) (wireclient.CreateRequest, createSource, error) {
	req := wireclient.CreateRequest{ProjectID: vf.Project, Env: vf.Env}
	snapshotID := strings.TrimSpace(vf.SourceSnapshot)
	image := strings.TrimSpace(vf.Image)

	// WRITTEN-BUT-EMPTY is a usage error, whichever flag it is. The check is on
	// SourceSnapshotSet, not on the trimmed value: an empty -source-snapshot
	// would otherwise skip the snapshot branch below and fall through to the
	// default image, launching a sandbox the operator did not ask for.
	if vf.SourceSnapshotSet && snapshotID == "" {
		return wireclient.CreateRequest{}, createSource{},
			fmt.Errorf("%s's -source-snapshot needs a snapshot id; an empty value would "+
				"launch the default image (%s) instead of a snapshot", verb, flags.DefaultCreateImage)
	}
	if snapshotID != "" {
		// The mutual exclusion is decided by whether -image was WRITTEN, not by
		// its value: vf.Image is seeded with the default, so comparing values
		// would refuse `create -image alpine:3.20 -source-snapshot x` while
		// accepting `create -image "" -source-snapshot x`. ImageSet is what the
		// flag package's Visit reports.
		if vf.ImageSet {
			return wireclient.CreateRequest{}, createSource{},
				fmt.Errorf("%s takes one source: -image and -source-snapshot %q were both "+
					"given", verb, snapshotID)
		}
		req.Source = &wireclient.CreateSource{Type: "snapshot", SnapshotID: snapshotID}
		return req, createSource{kind: "source-snapshot", value: snapshotID}, nil
	}
	if vf.ImageSet && image == "" {
		// The same mistake on -image: an explicitly empty image names nothing,
		// and the flag's default would otherwise be sent as if unwritten.
		return wireclient.CreateRequest{}, createSource{},
			fmt.Errorf("%s's -image needs an image reference; an empty value names no image", verb)
	}
	if image == "" {
		return wireclient.CreateRequest{}, createSource{},
			fmt.Errorf("%s needs a source: -image IMAGE, or -source-snapshot SNAPSHOT", verb)
	}
	req.Image = image
	return req, createSource{kind: "image", value: image}, nil
}

// --- list ---------------------------------------------------------------------

// ListCmd is `aiboxd list`: every sandbox the daemon holds.
//
// THE EMPTY ANSWER goes to stderr and leaves stdout empty, mirroring the
// in-process list's emptyListNote: a bare header reads as a bug, and a script's
// pipeline must stay empty because there is nothing to carry.
func ListCmd(args []string, stdout, stderr io.Writer) int {
	return ListCmdAs("list", args, stdout, stderr)
}

// ListCmdAs is ListCmd under the verb key verb.
func ListCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	sandboxes, err := inv.Client.List(context.Background())
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}

	if inv.Flags.JSON {
		if sandboxes == nil {
			sandboxes = []wireclient.Sandbox{}
		}
		if err := options.WriteJSON(stdout, sandboxes); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	if inv.Flags.Quiet {
		for _, sb := range sandboxes {
			fmt.Fprintln(stdout, sb.Name)
		}
		if len(sandboxes) == 0 {
			fmt.Fprintln(stderr, emptyDaemonListNote)
		}
		return options.ExitOK
	}
	if len(sandboxes) == 0 {
		fmt.Fprintln(stderr, emptyDaemonListNote)
		return options.ExitOK
	}

	rows := make([][]string, 0, len(sandboxes))
	for _, sb := range sandboxes {
		rows = append(rows, []string{sb.Name, sb.Status, sb.CurrentSessionID})
	}
	fmt.Fprint(stdout, ui.Table{
		Headers: daemonListHeader,
		Align:   daemonListAlign,
		Rows:    rows,
	}.Render(sandboxverbs.PainterForStdout(stdout)))
	return options.ExitOK
}

// emptyDaemonListNote is what an empty list says instead of nothing.
const emptyDaemonListNote = "no sandboxes"

// daemonListHeader is the human table's column set. SESSION rather than memory or
// image: the session id is what a following `exec` or `stop` addresses, and it is
// the one field an operator cannot derive from the name.
var daemonListHeader = []string{"NAME", "STATUS", "SESSION"}

// daemonListAlign is daemonListHeader's alignment: three text columns, all Left,
// because none of them is numeric.
var daemonListAlign = []ui.Align{ui.Left, ui.Left, ui.Left}

// --- get ----------------------------------------------------------------------

// GetCmd is `aiboxd get NAME`: one sandbox's detail.
func GetCmd(args []string, stdout, stderr io.Writer) int {
	return GetCmdAs("get", args, stdout, stderr)
}

// GetCmdAs is GetCmd under the verb key verb.
func GetCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	if len(inv.Args) != 1 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd "+verb+" NAME")))
	}
	name := inv.Args[0]
	sb, err := inv.Client.Get(context.Background(), name)
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if inv.Flags.JSON {
		if err := options.WriteJSON(stdout, sb); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	pairs := [][2]string{
		{"NAME", sb.Name},
		{"STATUS", sb.Status},
		{"SESSION", sb.CurrentSessionID},
	}
	// The snapshot rows exist ONLY when the daemon reported them. A sandbox that
	// was never snapshotted has no snapshot, and a row with an empty value there
	// would read as "snapshotted into nothing" — so the block's shape is a
	// function of the record, not a fixed template.
	if sb.CurrentSnapshotID != "" {
		pairs = append(pairs, [2]string{"SNAPSHOT", sb.CurrentSnapshotID})
	}
	pairs = append(pairs, sessionSnapshotPairs(sb.Session)...)
	pairs = append(pairs,
		[2]string{"PERSISTENT", strconv.FormatBool(sb.Persistent)},
		[2]string{"CREATED", strconv.FormatInt(sb.CreatedAt, 10)},
		[2]string{"UPDATED", strconv.FormatInt(sb.UpdatedAt, 10)},
	)
	fmt.Fprint(stdout, ui.KV{Pairs: pairs}.Render(sandboxverbs.PainterForStdout(stdout)))
	return options.ExitOK
}
