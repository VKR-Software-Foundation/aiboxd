package configcmd

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// This file is `aiboxd config`: validate one config file and print the values it
// PARSED, without applying the environment, the run flags or any host read.
//
// It is read-only in the same strong sense as `status`: it opens the config file
// (and the working directory, to resolve a relative -assets-dir exactly as `run`
// does) and nothing else. It does not stat the assets, read resolv.conf, resolve
// the uid policy from the cwd, open the log, or touch the token file.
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

// configUsage is `config -h`: the command's own page, with only the flags it
// accepts — the root's -config and its own -json.
func Usage() string {
	fs := options.NewFlagSet()
	fs.String(options.ConfigFlagName(), "", "TOML settings file to validate")
	fs.Bool(options.JSONFlagName, false, "emit the parsed values as JSON")
	return options.PlainCommandPage("config",
		"Validate a config file and print its parsed values.",
		fs,
		[]string{
			"  aiboxd -config /etc/aiboxd/config.toml config",
			"  aiboxd config -config /etc/aiboxd/config.toml -json",
		})
}

// configCmd is `config`'s body. It returns the process exit code; a usage error is
// 2, a failed validation is 1, and success is 0.
func Run(args []string, stdout, stderr io.Writer) int {
	rootArgs, cmdArgs := options.SplitRootConfig(args)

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
