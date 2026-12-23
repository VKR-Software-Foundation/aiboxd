package configwrite

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file is the verbs' pages. `aiboxd config -h` is configcmd's page and
// carries the table below, because the group is configcmd's command; the pages
// here are per-verb, so `aiboxd config set -h` documents set alone.
//
// -config is the ROOT's flag and -json is the command's, both accepted on either
// side of the verb; -reload is set's alone.

// verbList is the four verbs in page order, with the one-line summary a group
// page puts beside each name.
var verbList = []struct{ name, summary, operand, example string }{
	{"set", "rewrite one key; refuse a value that makes the file invalid", "KEY VALUE", "aiboxd config set -json -reload max-sandboxes 8"},
	{"get", "print one key's value, unquoted", "KEY", "aiboxd config get http"},
	{"unset", "remove one key's line", "KEY", "aiboxd config unset dns"},
	{"keys", "list the top-level keys, sorted", "", "aiboxd config keys"},
}

// VerbNames is the four verb names, in page order. configcmd's router uses it to
// decide whether the first argument is a verb or the validator's path.
func VerbNames() []string {
	names := make([]string, 0, len(verbList))
	for _, v := range verbList {
		names = append(names, v.name)
	}
	return names
}

// IsVerb reports whether name is one of the four verbs.
func IsVerb(name string) bool {
	for _, v := range verbList {
		if v.name == name {
			return true
		}
	}
	return false
}

// VerbSections is the VERBS and RELOAD material configcmd puts on the group
// page, so the four verbs are described in one place and rendered wherever the
// command documents them.
func VerbSections() []ui.Section {
	labels := make([]string, 0, len(verbList))
	descs := make([]string, 0, len(verbList))
	for _, v := range verbList {
		labels = append(labels, v.name)
		descs = append(descs, v.summary)
	}
	return []ui.Section{
		{Header: "VERBS", Lines: ui.Columns(labels, descs)},
		{Header: "RELOAD", Lines: []string{
			"  reload will apply  " + sortedKeys(reloadable),
			"  restart required   " + sortedKeys(restartRequired),
		}},
	}
}

// VerbUsage is `<verb> -h`: the verb's own page, with the flags that verb
// actually parses. `set` takes -json and -reload; the read verbs take neither,
// so their pages do not mention them.
func VerbUsage(verb string) string {
	fs := options.NewFlagSet()
	fs.String(options.ConfigFlagName(), DefaultPath, "TOML settings file to edit")
	if verb == "set" {
		fs.Bool(options.JSONFlagName, false, "emit key, value, previous, changed and reload")
		fs.Bool("reload", false, "send the running daemon a SIGHUP after a reloadable key")
	}
	e := entryOf(verb)
	sections := []ui.Section{
		{Header: "NAME", Lines: []string{"  aiboxd config " + verb + " - " + e.summary}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd config " + verb + " [OPTIONS]" + operandSuffix(e.operand),
		}},
		ui.OptionsSection("OPTIONS", ui.OptionEntries(fs, nil)),
	}
	if verb == "set" {
		sections = append(sections, VerbSections()[1])
	}
	sections = append(sections,
		ui.Section{Header: "EXIT STATUS", Lines: ui.ExitStatusLines()},
		ui.Section{Header: "EXAMPLES", Lines: []string{"  " + e.example}},
		ui.Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8), aiboxd-config(8)"}},
	)
	return options.ManualPage(sections...)
}

// entryOf is one verb's table row; the caller has already checked IsVerb.
func entryOf(verb string) struct{ name, summary, operand, example string } {
	for _, v := range verbList {
		if v.name == verb {
			return v
		}
	}
	return verbList[0]
}

// operandSuffix is the SYNOPSIS tail for a verb whose operands exist.
func operandSuffix(operand string) string {
	if operand == "" {
		return ""
	}
	return " " + operand
}
