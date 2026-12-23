package completion

import (
	"flag"
	"sort"
	"strings"

	dflags "aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	dhelp "aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/devcmd"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	sflags "aiboxd/internal/adapters/inbound/cli/sandboxverbs/flags"
	assetscli "aiboxd/internal/adapters/outbound/host/assets/cli"
)

type flagInfo struct {
	Name       string
	TakesValue bool
}

type commandSpec struct {
	Name     string
	Desc     string
	Flags    []flagInfo
	Group    bool
	Subverbs []string
	Subflags map[string][]flagInfo
}

type completionSpec struct {
	Commands   []commandSpec
	Aliases    map[string]string
	RootFlags  []flagInfo
	ValueFlags []string
}

type commandEntry struct {
	Name string
	Desc string
}

func buildSpec() *completionSpec {
	var names, descs []string
	if rootTable != nil {
		names, descs = rootTable()
	}
	aliases := make(map[string]string, len(rootAliases))
	for k, v := range rootAliases {
		aliases[k] = v
	}
	global := flagInfos(options.RootFlagSet())
	s := &completionSpec{Aliases: aliases, RootFlags: global}

	for i, name := range names {
		desc := ""
		if i < len(descs) {
			desc = descs[i]
		}
		cs := commandSpec{Name: name, Desc: desc}
		switch name {
		case "run":
			cs.Flags = mergeFlags(global, flagInfos(options.RunFlagSet()))
		case "status":
			fs := options.NewFlagSet()
			options.RegisterConnectionFlagsInto(fs)
			fs.Bool("quiet", false, "print nothing; report by exit status")
			cs.Flags = mergeFlags(global, flagInfos(fs))
		case "version":
			cs.Flags = mergeFlags(global)
		case "config":
			fs := options.NewFlagSet()
			fs.String(options.ConfigFlagName(), "", "TOML settings file to validate")
			fs.Bool(options.JSONFlagName, false, "emit the parsed values as JSON")
			cs.Flags = mergeFlags(global, flagInfos(fs))
		case "create", "list", "get", "exec", "stop", "start", "delete", "stdin", "logs":
			cs.Flags = mergeFlags(global, flagInfos(dflags.PageFlagSet(name)))
		case "fs":
			cs.Group = true
			cs.Subverbs = docVerbs("fs ")
			cs.Flags = mergeFlags(global, flagInfos(dflags.PageFlagSet("fs")))
			cs.Subflags = map[string][]flagInfo{}
			for _, v := range cs.Subverbs {
				cs.Subflags[v] = mergeFlags(global, flagInfos(dflags.PageFlagSet("fs "+v)))
			}
		case "sandbox":
			cs.Group = true
			cs.Subverbs = docVerbs("sandbox ")
			cs.Flags = mergeFlags(global, flagInfos(dflags.PageFlagSet("sandbox")))
			cs.Subflags = map[string][]flagInfo{}
			for _, v := range cs.Subverbs {
				cs.Subflags[v] = mergeFlags(global, flagInfos(dflags.PageFlagSet("sandbox "+v)))
			}
		case "sandbox-dev":
			cs.Group = true
			cs.Subverbs = sortedCopy(sandboxverbs.VerbNames())
			gfs, _ := sflags.GroupFlagSet()
			cs.Flags = mergeFlags(global, flagInfos(gfs))
			cs.Subflags = map[string][]flagInfo{}
			for _, v := range cs.Subverbs {
				cs.Subflags[v] = mergeFlags(global, flagInfos(sflags.VerbFlagSet(v)))
			}
		case "assets":
			cs.Group = true
			cs.Subverbs = sortedCopy(assetscli.Names())
			sets := assetscli.SubcommandFlagSets()
			groupSet := sets["status"]
			if groupSet == nil {
				for _, fs := range sets {
					groupSet = fs
					break
				}
			}
			cs.Flags = mergeFlags(global, flagInfos(groupSet))
			cs.Subflags = map[string][]flagInfo{}
			for _, v := range cs.Subverbs {
				if fs := sets[v]; fs != nil {
					cs.Subflags[v] = mergeFlags(global, flagInfos(fs))
				} else {
					cs.Subflags[v] = cs.Flags
				}
			}
		case "sdk":
			cs.Group = true
			cs.Subverbs = []string{"latest"}
			cs.Flags = mergeFlags(global)
			cs.Subflags = map[string][]flagInfo{
				"latest": mergeFlags(global,
					valueFlags("dir", "registry"),
					boolFlags("h", "help")),
			}
		case "dev":
			cs.Group = true
			cs.Subverbs = devcmd.VerbNames()
			groupFlags := valueFlags("go", "gofmt", "node", "npm", "ldflags",
				"dir-aiboxd", "dir-conformance", "dir-demo")
			cs.Flags = mergeFlags(global, groupFlags, boolFlags("h", "help"))
			cs.Subflags = map[string][]flagInfo{
				"check":       mergeFlags(global, groupFlags, valueFlags("floor"), boolFlags("h", "help")),
				"conformance": mergeFlags(global, groupFlags, boolFlags("h", "help")),
			}
		case "install":
			cs.Flags = mergeFlags(global,
				valueFlags("prefix", "destdir", "assets-prefix", "assets-dir", "unitdir",
					"configdir", "state-dir", "log-file", "backend", "binary", "config"),
				boolFlags("h", "help"))
		case "uninstall":
			cs.Flags = mergeFlags(global,
				valueFlags("prefix", "destdir", "assets-prefix", "unitdir", "configdir",
					"state-dir", "log-file", "config"),
				boolFlags("purge", "h", "help"))
		case "completion":
			cs.Flags = mergeFlags(global, boolFlags("h", "help"))
		default:
			cs.Flags = mergeFlags(global)
		}
		s.Commands = append(s.Commands, cs)
	}
	sort.Slice(s.Commands, func(i, j int) bool { return s.Commands[i].Name < s.Commands[j].Name })
	s.ValueFlags = collectValueFlags(s)
	return s
}

func docVerbs(prefix string) []string {
	var out []string
	for k := range dhelp.DocFor {
		if strings.HasPrefix(k, prefix) {
			out = append(out, strings.TrimPrefix(k, prefix))
		}
	}
	sort.Strings(out)
	return out
}

func flagInfos(fs *flag.FlagSet) []flagInfo {
	if fs == nil {
		return nil
	}
	var out []flagInfo
	fs.VisitAll(func(f *flag.Flag) {
		takes := true
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			takes = false
		}
		out = append(out, flagInfo{Name: f.Name, TakesValue: takes})
	})
	return out
}

func valueFlags(names ...string) []flagInfo {
	out := make([]flagInfo, 0, len(names))
	for _, n := range names {
		out = append(out, flagInfo{Name: n, TakesValue: true})
	}
	return out
}

func boolFlags(names ...string) []flagInfo {
	out := make([]flagInfo, 0, len(names))
	for _, n := range names {
		out = append(out, flagInfo{Name: n})
	}
	return out
}

func mergeFlags(sets ...[]flagInfo) []flagInfo {
	byName := map[string]flagInfo{}
	for _, set := range sets {
		for _, f := range set {
			if f.Name == "" {
				continue
			}
			if _, ok := byName[f.Name]; !ok {
				byName[f.Name] = f
			}
		}
	}
	out := make([]flagInfo, 0, len(byName))
	for _, f := range byName {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func collectValueFlags(s *completionSpec) []string {
	seen := map[string]bool{}
	add := func(flags []flagInfo) {
		for _, f := range flags {
			if f.TakesValue {
				seen[f.Name] = true
			}
		}
	}
	add(s.RootFlags)
	for _, c := range s.Commands {
		add(c.Flags)
		for _, fs := range c.Subflags {
			add(fs)
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func (s *completionSpec) rootEntries() []commandEntry {
	entries := make([]commandEntry, 0, len(s.Commands)+len(s.Aliases)+1)
	for _, c := range s.Commands {
		entries = append(entries, commandEntry{Name: c.Name, Desc: c.Desc})
	}
	for alias, target := range s.Aliases {
		entries = append(entries, commandEntry{Name: alias, Desc: "alias for " + target})
	}
	entries = append(entries, commandEntry{Name: "help", Desc: "print this page, or one command's page"})
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	out := entries[:0]
	seen := map[string]bool{}
	for _, e := range entries {
		if seen[e.Name] {
			continue
		}
		seen[e.Name] = true
		out = append(out, e)
	}
	return out
}

func (s *completionSpec) rootNames() []string {
	entries := s.rootEntries()
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name)
	}
	return out
}

func (s *completionSpec) aliasNames() []string {
	out := make([]string, 0, len(s.Aliases))
	for alias := range s.Aliases {
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}

func dashedFlagNames(flags []flagInfo) []string {
	out := make([]string, 0, len(flags))
	for _, f := range flags {
		out = append(out, "-"+f.Name)
	}
	return out
}

func joinFlagNames(flags []flagInfo) string {
	return strings.Join(dashedFlagNames(flags), " ")
}
