package completion

import (
	"fmt"
	"io"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
)

type parseState struct {
	cmd           string
	groupVerb     string
	positionals   []string
	pendingFlag   string
	sawDoubleDash bool
	connArgs      []string
}

// Complete implements the hidden `__complete` helper: it prints one candidate
// per line for the last argv word and always returns exit status 0.
func Complete(args []string, stdout io.Writer) (code int) {
	code = options.ExitOK
	defer func() {
		if recover() != nil {
			code = options.ExitOK
		}
	}()
	for _, candidate := range completeCandidates(args) {
		fmt.Fprintln(stdout, candidate)
	}
	return code
}

func completeCandidates(args []string) []string {
	spec := buildSpec()
	if len(args) == 0 {
		args = []string{""}
	}
	current := args[len(args)-1]
	committed := args[:len(args)-1]
	valueFlags := map[string]bool{"backend": true}
	for _, name := range spec.ValueFlags {
		valueFlags[name] = true
	}

	st := parseCommitted(spec, committed, valueFlags)
	if st.sawDoubleDash {
		return nil
	}
	if st.pendingFlag != "" {
		return flagValueCompletion(st.pendingFlag, current)
	}

	if st.cmd == "" {
		if strings.HasPrefix(current, "-") {
			return filterCandidates(dashedFlagNames(spec.RootFlags), current)
		}
		return filterEntries(spec.rootEntries(), current)
	}
	if st.cmd == "help" {
		if strings.HasPrefix(current, "-") {
			return nil
		}
		if len(st.positionals) == 0 {
			return filterEntries(spec.rootEntries(), current)
		}
		if len(st.positionals) > 1 {
			return nil
		}
		target := st.positionals[0]
		if canon, ok := spec.Aliases[target]; ok {
			target = canon
		}
		if cmd := spec.command(target); cmd != nil && cmd.Group {
			return filterCandidates(groupSubverbs(cmd), current)
		}
		return nil
	}
	cmd := spec.command(st.cmd)
	if cmd == nil {
		return nil
	}
	if strings.HasPrefix(current, "-") {
		flags := cmd.Flags
		if cmd.Group && st.groupVerb != "" && st.groupVerb != "help" {
			if sub := cmd.Subflags[st.groupVerb]; sub != nil {
				flags = sub
			}
		}
		return filterCandidates(dashedFlagNames(flags), current)
	}
	if cmd.Name == "completion" {
		if len(st.positionals) > 0 {
			return nil
		}
		return filterCandidates([]string{"bash", "zsh", "fish"}, current)
	}
	if cmd.Group {
		if st.groupVerb == "" {
			return filterCandidates(groupSubverbs(cmd), current)
		}
		if st.groupVerb == "help" {
			return filterCandidates(groupSubverbs(cmd), current)
		}
		if len(st.positionals) == 0 && dynamicVerbAllowed(cmd.Name, st.groupVerb) {
			return filterCandidates(querySandboxNames(st.connArgs), current)
		}
		return nil
	}
	if len(st.positionals) == 0 && dynamicVerbAllowed(cmd.Name, "") {
		return filterCandidates(querySandboxNames(st.connArgs), current)
	}
	return nil
}

func parseCommitted(spec *completionSpec, words []string, valueFlags map[string]bool) parseState {
	var st parseState
	for _, w := range words {
		if st.pendingFlag != "" {
			if connectionFlagNames[st.pendingFlag] {
				st.connArgs = append(st.connArgs, w)
			}
			st.pendingFlag = ""
			continue
		}
		if w == "--" {
			st.sawDoubleDash = true
			continue
		}
		if st.sawDoubleDash {
			st.positionals = append(st.positionals, w)
			continue
		}
		if strings.HasPrefix(w, "-") && w != "-" {
			name := strings.TrimLeft(w, "-")
			hasEq := false
			if i := strings.IndexByte(name, '='); i >= 0 {
				name = name[:i]
				hasEq = true
			}
			if connectionFlagNames[name] {
				st.connArgs = append(st.connArgs, w)
			}
			if !hasEq && valueFlags[name] {
				st.pendingFlag = name
			}
			continue
		}
		if st.cmd == "" {
			if target, ok := spec.Aliases[w]; ok {
				st.cmd = target
			} else {
				st.cmd = w
			}
			continue
		}
		if cmd := spec.command(st.cmd); cmd != nil && cmd.Group && st.groupVerb == "" {
			st.groupVerb = canonicalSubverb(cmd.Name, w)
			continue
		}
		st.positionals = append(st.positionals, w)
	}
	return st
}

func flagValueCompletion(flagName, current string) []string {
	if kind := flagPathKind(flagName); kind != "" {
		return []string{kind}
	}
	return filterCandidates(flagValueCandidates(flagName), current)
}

func filterCandidates(values []string, current string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.HasPrefix(v, current) {
			out = append(out, v)
		}
	}
	return out
}

func filterEntries(entries []commandEntry, current string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, current) {
			continue
		}
		if e.Desc != "" {
			out = append(out, e.Name+"\t"+e.Desc)
		} else {
			out = append(out, e.Name)
		}
	}
	return out
}
