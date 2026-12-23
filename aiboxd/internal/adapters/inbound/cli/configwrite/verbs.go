package configwrite

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
	installconfig "aiboxd/internal/adapters/outbound/host/install/config"
	installopts "aiboxd/internal/adapters/outbound/host/install/options"
	"aiboxd/internal/adapters/outbound/host/install/systemd"
)

// This file is the four verbs. Each takes a *string path so a -config after the
// verb can override the root's, and each returns the process exit code: 0 on
// success, 1 on a refusal or a failed write, 2 on a usage error.

// runSet rewrites one existing key, validates the candidate, and only then
// writes it atomically.
func runSet(path *string, args []string, stdout, stderr io.Writer, opts *installopts.Opts) int {
	var asJSON, reload bool
	rest, err := parseVerbFlags(args, map[string]*bool{
		options.JSONFlagName: &asJSON,
		"reload":             &reload,
	}, path)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	if len(rest) != 2 {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"set takes KEY VALUE; got %d argument(s)", len(rest))))
	}
	key, value := rest[0], rest[1]
	if !options.ConfigKeys()[key] {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"%q is not a config key; see `aiboxd run -h`", key)))
	}

	body, err := readExisting(*path)
	if err != nil {
		return options.Fail(stderr, err)
	}
	next, previous, had, changed := setKey(body, key, value)
	if !had && !changed {
		return options.Fail(stderr, fmt.Errorf(
			"%s: no top-level %q line to rewrite; config never adds one", *path, key))
	}

	// The candidate is validated as a WHOLE FILE before anything is written: a
	// value that would make the file invalid is refused and the file untouched.
	if err := validateBody(*path, next); err != nil {
		return options.Fail(stderr, fmt.Errorf("refused %q: %w", key, err))
	}
	// A no-op set is still a success, but it must not touch the mtime.
	if changed {
		if err := writeAtomic(*path, next); err != nil {
			return options.Fail(stderr, err)
		}
	}

	class := ClassOf(key)
	// The reload is the daemon's own SIGHUP: `systemctl kill -HUP`, never
	// `daemon-reload`, which would leave the running process on old values
	// while this command printed "reload will apply".
	if reload {
		if class != ClassReload {
			fmt.Fprintf(stderr, "aiboxd config set: %s needs a restart; -reload not sent "+
				"(reloadable keys: %s)\n", key, sortedKeys(reloadable))
		} else if code := systemd.SignalReload(opts, stderr); code != 0 {
			return code
		}
	}

	if asJSON {
		rep := map[string]any{
			"key":      key,
			"value":    value,
			"previous": previous,
			"changed":  changed,
			"reload":   class.String(),
		}
		if err := options.WriteJSON(stdout, rep); err != nil {
			return options.ExitFor(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintln(stdout, class.String())
	return options.ExitOK
}

// runGet prints one key's value exactly as the file holds it, unquoted.
func runGet(path *string, args []string, stdout, stderr io.Writer) int {
	rest, err := parseVerbFlags(args, nil, path)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	if len(rest) != 1 {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"get takes KEY; got %d argument(s)", len(rest))))
	}
	body, err := readExisting(*path)
	if err != nil {
		return options.Fail(stderr, err)
	}
	v, ok := installconfig.TopLevelValue(body, rest[0])
	if !ok {
		return options.Fail(stderr, fmt.Errorf("%q is not set in %s", rest[0], *path))
	}
	fmt.Fprintln(stdout, v)
	return options.ExitOK
}

// runUnset removes one top-level key, leaving every other line untouched.
func runUnset(path *string, args []string, stdout, stderr io.Writer) int {
	rest, err := parseVerbFlags(args, nil, path)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	if len(rest) != 1 {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"unset takes KEY; got %d argument(s)", len(rest))))
	}
	key := rest[0]
	body, err := readExisting(*path)
	if err != nil {
		return options.Fail(stderr, err)
	}
	if _, ok := installconfig.TopLevelValue(body, key); !ok {
		return options.Fail(stderr, fmt.Errorf("%q is not set in %s", key, *path))
	}
	next, changed := removeKey(body, key)
	if !changed {
		return options.Fail(stderr, fmt.Errorf("%s: no top-level %q line to remove", *path, key))
	}
	if err := validateBody(*path, next); err != nil {
		return options.Fail(stderr, fmt.Errorf("refused unset %q: %w", key, err))
	}
	if err := writeAtomic(*path, next); err != nil {
		return options.Fail(stderr, err)
	}
	fmt.Fprintln(stdout, key+" unset")
	return options.ExitOK
}

// runKeys lists the file's top-level keys, sorted, one per line.
func runKeys(path *string, args []string, stdout, stderr io.Writer) int {
	rest, err := parseVerbFlags(args, nil, path)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	if len(rest) != 0 {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"keys takes no argument; got %q", rest[0])))
	}
	body, err := readExisting(*path)
	if err != nil {
		return options.Fail(stderr, err)
	}
	keys := topKeys(body)
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintln(stdout, k)
	}
	return options.ExitOK
}

// parseVerbFlags pulls a verb's own boolean flags out of its argv, leaving
// positionals. -config is the ROOT flag and is accepted after the verb too, so
// it lands in the path the caller already resolved.
func parseVerbFlags(args []string, bools map[string]*bool, path *string) ([]string, error) {
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		val := ""
		hasVal := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name, val, hasVal = name[:eq], name[eq+1:], true
		}
		switch name {
		case options.ConfigFlagName():
			if !hasVal {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("-%s needs a path", name)
				}
				i++
				val = args[i]
			}
			*path = val
		case options.JSONFlagName, "reload":
			if bools == nil || bools[name] == nil {
				return nil, fmt.Errorf("-%s is not accepted by this verb", name)
			}
			switch {
			case !hasVal, val == "true", val == "1":
				*bools[name] = true
			case val == "false", val == "0":
				*bools[name] = false
			default:
				return nil, fmt.Errorf("-%s: %q is not a boolean", name, val)
			}
		default:
			return nil, fmt.Errorf("unknown flag -%s", name)
		}
	}
	return positional, nil
}
