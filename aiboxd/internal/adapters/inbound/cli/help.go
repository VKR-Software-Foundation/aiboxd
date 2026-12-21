package cli

import (
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// RenderRootHelp is the binary's own manual page, with the dispatch table's
// command list.
func RenderRootHelp(root, runSet *flag.FlagSet) string {
	return options.RenderRootHelp(root, runSet, commandNames)
}

// HelpWrapColumn is ui's wrap column, under the name the man-page tests use.
// The VALUE is the shared renderer's, not a second constant: two copies of the
// number are two ways for a page to be wrapped at a different width.
const HelpWrapColumn = ui.WrapColumn

// commandAliases maps hidden shorthand spellings to their canonical command.
var commandAliases = map[string]string{"ps": "list", "inspect": "get"}

func canonicalCommand(name string) string {
	if target, ok := commandAliases[name]; ok {
		return target
	}
	return name
}

func suggestCommands(input string) []string {
	if len(input) < 2 {
		return nil
	}
	lower := strings.ToLower(input)
	seen := map[string]bool{}
	var names []string
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, n := range sortedCommandNames() {
		add(n)
	}
	add("help")
	for alias := range commandAliases {
		add(alias)
	}
	dist := map[string]int{}
	var matches []string
	for _, n := range names {
		limit := 2
		if len(n) <= 3 || len(lower) <= 3 {
			limit = 1
		}
		if d := levenshtein(lower, n); d <= limit {
			dist[n] = d
			matches = append(matches, n)
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if dist[matches[i]] != dist[matches[j]] {
			return dist[matches[i]] < dist[matches[j]]
		}
		return matches[i] < matches[j]
	})
	if len(matches) > 3 {
		matches = matches[:3]
	}
	return matches
}

func levenshtein(a, b string) int {
	prev, cur := make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, min(cur[j-1]+1, prev[j-1]+cost))
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func unknownCommand(stderr io.Writer, name string) int {
	fmt.Fprintf(stderr, "aiboxd: no such command %q\n\n", name)
	if suggestions := suggestCommands(name); len(suggestions) > 0 {
		fmt.Fprint(stderr, "Did you mean this?\n")
		for _, suggestion := range suggestions {
			fmt.Fprintf(stderr, "\t%s\n", suggestion)
		}
		fmt.Fprint(stderr, "\n")
	}
	fmt.Fprint(stderr, options.UsageText())
	return exitUsage
}

// helpGroupArgv builds the group argv for `help <group> <verb...>`; nil means the group page.
func helpGroupArgv(rootArgs []string, canon string, rest []string) []string {
	if rest[2] == "-h" || rest[2] == "--help" || rest[2] == "-help" || (rest[2] == "--" && len(rest) < 4) {
		return nil
	}
	mid, tail := []string{canon, rest[2], "-h"}, rest[3:]
	if rest[2] == "--" {
		mid, tail = []string{canon, "--", rest[3], "-h"}, rest[4:]
	}
	return append(append(append([]string{}, rootArgs...), mid...), tail...)
}
