package completion

import "sort"

// sandboxVerbAliases maps the sandbox group's shorthand spellings to the
// canonical verb whose flags and page key they share.
var sandboxVerbAliases = map[string]string{
	"list": "ls",
	"ps":   "ls",
	"get":  "inspect",
}

func (s *completionSpec) command(name string) *commandSpec {
	for i := range s.Commands {
		if s.Commands[i].Name == name {
			return &s.Commands[i]
		}
	}
	return nil
}

func groupSubverbs(spec *commandSpec) []string {
	if spec == nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(spec.Subverbs)+len(sandboxVerbAliases)+1)
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, v := range spec.Subverbs {
		add(v)
	}
	switch spec.Name {
	case "sandbox":
		for alias := range sandboxVerbAliases {
			add(alias)
		}
	case "fs":
		add("help")
	}
	sort.Strings(out)
	return out
}

func canonicalSubverb(group, verb string) string {
	if group == "sandbox" {
		if target, ok := sandboxVerbAliases[verb]; ok {
			return target
		}
	}
	return verb
}

func flagValueCandidates(flagName string) []string {
	switch flagName {
	case "backend":
		return []string{"fake", "real"}
	default:
		return nil
	}
}

func flagPathKind(flagName string) string {
	switch flagName {
	case "config", "token-file", "log-file", "binary", "image-map",
		"source", "rootfs", "kernel", "firecracker", "jailer":
		return ":file"
	case "assets-dir", "assets-prefix", "prefix", "destdir", "unitdir",
		"configdir", "state-dir", "chroot-base", "cache-dir", "netns-dir",
		"cwd", "dir":
		return ":dir"
	default:
		return ""
	}
}

var connectionFlagNames = map[string]bool{
	"http":       true,
	"auth-token": true,
	"token-file": true,
	"config":     true,
}

func dynamicVerbAllowed(command, verb string) bool {
	switch command {
	case "get", "exec", "stop", "start", "delete", "stdin", "logs":
		return verb == ""
	case "sandbox":
		switch verb {
		case "inspect", "exec", "stop", "start", "delete", "stdin", "logs":
			return true
		}
	case "fs":
		switch verb {
		case "write", "read", "mkdir":
			return true
		}
	}
	return false
}
