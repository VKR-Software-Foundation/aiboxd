package configcmd

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/configwrite"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file is `aiboxd config`: validate one config file and print the values it
// PARSED, without applying the environment, the run flags or any host read — and,
// when the first positional is set|get|unset|keys, ROUTE to configwrite's verbs.
//
// The validator half is read-only in the same strong sense as `status`: it opens
// the config file (and the working directory, to resolve a relative -assets-dir
// exactly as `run` does) and nothing else. It does not stat the assets, read
// resolv.conf, resolve the uid policy from the cwd, open the log, or touch the
// token file.
//
// The path is REQUIRED and there is no default and no AIBOXD_CONFIG fallback: a
// validation command that silently validated a different file than the one the
// operator named would be worse than no command at all.

// options.JSONFlagName is `config`'s own flag. -config is the ROOT's flag (config_resolve.go)
// and is accepted on either side of the command name through splitRootConfig.
// options.JSONFlagName itself is declared once, in sandbox.go.

// authTokenRedacted is what every report prints in place of the credential. The
// value itself is never printed, in any output or error.
const authTokenRedacted = "(redacted)"

// Usage is `config -h`: the command's own page. It carries BOTH faces — the
// validator's usage and the four editing verbs — because they are one command
// from the operator's side, and a page that showed only half of it would hide
// the verbs from everyone who never reads past `-h`.
//
// The verb table comes from configwrite.VerbSections, so the four verbs are
// described once and rendered here.
func Usage() string {
	fs := options.NewFlagSet()
	fs.String(options.ConfigFlagName(), "", "TOML settings file to validate")
	fs.Bool(options.JSONFlagName, false, "emit the parsed values as JSON")
	sections := append([]ui.Section{
		{Header: "NAME", Lines: []string{"  aiboxd config - " + configSummary}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd config [OPTIONS]              validate and print the parsed values",
			"  aiboxd config VERB [OPTIONS] [ARGS]  edit one key: " + verbNamesList(),
		}},
		{Header: "DESCRIPTION", Lines: ui.WrapParagraph(configDescription)},
		ui.OptionsSection("OPTIONS", ui.OptionEntries(fs, nil)),
	}, configwrite.VerbSections()...)
	sections = append(sections,
		ui.Section{Header: "EXIT STATUS", Lines: ui.ExitStatusLines()},
		ui.Section{Header: "EXAMPLES", Lines: configExamples},
		ui.Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
	return options.ManualPage(sections...)
}

// configSummary is the command's one-line description, from ONE string: the NAME
// line, the root page's COMMANDS row and the router's own words.
const configSummary = "validate a config file and print its parsed values, or edit one key"

// configDescription is the prose half of the page: what the bare form does and
// what the verbs do, in the same paragraph.
const configDescription = "With no verb, validate a config file and print the values it PARSED: " +
	"the file's own words, not the defaults, with the auth token always redacted. " +
	"-config is required and there is no default path and no environment fallback. " +
	"With a verb, edit ONE key of an existing file in place and report whether the " +
	"running daemon needs a reload or a restart. The verbs never create a file."

// configExamples is the EXAMPLES block: one line per face of the command.
var configExamples = []string{
	"  aiboxd -config /etc/aiboxd/config.toml config",
	"  aiboxd config -config /etc/aiboxd/config.toml -json",
	"  aiboxd -config /etc/aiboxd/config.toml config set max-sandboxes 8",
	"  aiboxd config set -json -reload max-sandboxes 8",
	"  aiboxd config get http    aiboxd config unset dns    aiboxd config keys",
}

// verbNamesList is the four verb names as the SYNOPSIS line spells them.
func verbNamesList() string { return strings.Join(configwrite.VerbNames(), "|") }

// firstPositionalIsVerb reports whether argv's first non-flag word is one of the
// four editing verbs. A flag's VALUE is skipped: `-config` is already split off,
// but -json (if it ever takes a value) must not be mistaken for a verb.
func firstPositionalIsVerb(argv []string) bool {
	for _, a := range argv {
		if strings.HasPrefix(a, "-") && a != "-" {
			continue
		}
		return configwrite.IsVerb(a)
	}
	return false
}

// configCmd is `config`'s body: a ROUTER. A first POSITIONAL of set|get|unset|keys
// is an editing verb and the whole argv goes to configwrite, which owns the verb
// pages, the flags and the arity rules. Anything else falls through to the
// validator, whose behavior is byte-for-byte what it was before the verbs
// existed. It returns the process exit code; a usage error is 2, a failed
// validation is 1, and success is 0.
func Run(args []string, stdout, stderr io.Writer) int {
	rootArgs, cmdArgs := options.SplitRootConfig(args)

	// The verb is the FIRST POSITIONAL, not cmdArgs[0]: -config is already gone
	// (split above), and -json may precede the verb, so `config -json set ...`
	// still reaches the verb.
	//
	// The verb check comes BEFORE the help check, because a -h that belongs to a
	// verb is the verb's page (`config set -h`), not the group's.
	if firstPositionalIsVerb(cmdArgs) {
		return configwrite.RunWith(args, stdout, stderr, nil)
	}

	// A help request is a page and a 0, like every flat command. cliMain answers
	// this for a registered flat command; it is handled here too so the command
	// behaves the same when called directly.
	for _, a := range cmdArgs {
		if a == "-h" || a == "-help" || a == "--help" {
			fmt.Fprint(stdout, Usage())
			return options.ExitOK
		}
	}

	var asJSON bool
	fs := options.NewFlagSet()
	fs.BoolVar(&asJSON, options.JSONFlagName, false, "")
	if err := fs.Parse(cmdArgs); err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	if fs.NArg() > 0 {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"unexpected argument %q; config takes only -%s and -%s",
			fs.Arg(0), options.ConfigFlagName(), options.JSONFlagName)))
	}

	root, err := options.ParseRootFlag(rootArgs)
	if err != nil {
		return options.ExitFor(stderr, err)
	}
	if root.ConfigPath() == "" {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"-%s <path> is required; config has no default path and does not read %s",
			options.ConfigFlagName(), options.ConfigEnvName())))
	}

	_, _, doc, err := options.ResolveConfigFile(root.ConfigPath())
	if err != nil {
		return options.ExitFor(stderr, err)
	}

	if asJSON {
		if err := writeConfigJSON(stdout, root.ConfigPath(), doc); err != nil {
			return options.ExitFor(stderr, err)
		}
		return options.ExitOK
	}
	writeConfigHuman(stdout, root.ConfigPath(), doc)
	return options.ExitOK
}

// writeConfigHuman is the human report: the path, then every parsed file value,
// sorted, then the [log] table's keys as `log.<key>`. Values are the file's, never
// the defaults, so the operator sees what the file actually said.
func writeConfigHuman(w io.Writer, path string, doc *options.Doc) {
	fmt.Fprintf(w, "config: %s\n", path)
	for _, key := range doc.TopKeys() {
		fmt.Fprintf(w, "%s: %s\n", key, configValueText(key, doc.Top[key]))
	}
	log, ok := doc.Tables["log"]
	if !ok {
		return
	}
	if len(log) == 0 {
		fmt.Fprintln(w, "log: {}")
		return
	}
	keys := make([]string, 0, len(log))
	for k := range log {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "log.%s: %s\n", k, configValueText(k, log[k]))
	}
}

// configValueText renders one value as it appears on the human report: strings
// Go-quoted, arrays as quoted lists, integers decimal. The auth token is always
// the redaction marker, regardless of what the file holds.
func configValueText(key string, v options.Value) string {
	if key == options.AuthTokenFlagName() {
		return authTokenRedacted
	}
	switch v.Kind {
	case options.KindInt:
		return strconv.FormatInt(v.Int, 10)
	case options.KindArray:
		parts := make([]string, len(v.Array))
		for i, s := range v.Array {
			parts[i] = strconv.Quote(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case options.KindBool:
		return strconv.FormatBool(v.Bool)
	default:
		return strconv.Quote(v.Str)
	}
}

// configJSONReport is the -json document: config, the typed values, and the [log]
// table. Log is a pointer so an empty table renders as {} while an ABSENT table is
// omitted, which omitempty on an empty map cannot express.
type configJSONReport struct {
	Config string             `json:"config"`
	Values map[string]any     `json:"values"`
	Log    *map[string]string `json:"log,omitempty"`
}

// writeConfigJSON emits the -json document. Values keep their parsed type, so an
// integer is a number and an array is an array; the token is redacted like the
// human report.
func writeConfigJSON(w io.Writer, path string, doc *options.Doc) error {
	rep := configJSONReport{Config: path, Values: map[string]any{}}
	for _, key := range doc.TopKeys() {
		rep.Values[key] = configJSONValue(key, doc.Top[key])
	}
	if log, ok := doc.Tables["log"]; ok {
		m := make(map[string]string, len(log))
		for k, v := range log {
			m[k] = v.Text()
		}
		rep.Log = &m
	}
	return options.WriteJSON(w, rep)
}

// configJSONValue is one value's JSON form: its parsed type, except the token.
func configJSONValue(key string, v options.Value) any {
	if key == options.AuthTokenFlagName() {
		return authTokenRedacted
	}
	switch v.Kind {
	case options.KindInt:
		return v.Int
	case options.KindArray:
		return v.Array
	case options.KindBool:
		return v.Bool
	default:
		return v.Str
	}
}
