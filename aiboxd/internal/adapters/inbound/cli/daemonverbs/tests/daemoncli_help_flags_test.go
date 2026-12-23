package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"flag"
	"os"
	"strings"
	"testing"
)

// These tests pin the per-command page flag sets: a verb's page documents the
// connection flags plus the verb's own flags, and not the daemon's start
// settings. The parser still accepts the full set (the shared config chain
// binds it), but a client verb's page must not claim -backend or -dns changes
// anything it does.

var pageConnectionFlags = []string{"http", "auth-token", "token-file", "config"}

var pageDaemonOnlyFlags = []string{
	"backend", "chroot-base", "cache-dir", "max-sandboxes", "dns",
	"assets-dir", "gid-policy", "image-map", "mem", "vcpus", "exec",
	"netns-dir", "vmm-uid", "vmm-gid", "vmm-no-file", "vmm-no-file-ceiling",
	"jailer", "firecracker", "kernel", "rootfs",
}

func flagSetNames(fs *flag.FlagSet) map[string]bool {
	names := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) { names[f.Name] = true })
	return names
}

// TestVerbPagesShowOnlyConnectionAndVerbFlags: PageFlagSet is the page's set,
// not the parser's probe set.
//
// MUTATION: keep help.VerbUsage on flags.FlagSet → red, because -backend and
// -dns appear on every verb's OPTIONS block.
func TestVerbPagesShowOnlyConnectionAndVerbFlags(t *testing.T) {
	cases := []struct {
		verb string
		want []string
	}{
		{"create", []string{"image", "source-snapshot", "env", "project", "json", "h", "help"}},
		{"list", []string{"q", "json", "h", "help"}},
		{"get", []string{"json", "h", "help"}},
		{"exec", []string{"detach", "stdin", "json", "h", "help"}},
		{"stop", []string{"json", "h", "help"}},
		{"start", []string{"json", "h", "help"}},
		{"delete", []string{"force", "orphan-snapshots", "json", "h", "help"}},
		{"stdin", []string{"no-close", "json", "h", "help"}},
		{"logs", []string{"json", "h", "help"}},
		{"fs write", []string{"source", "cwd", "mode", "h", "help"}},
		{"fs read", []string{"cwd", "h", "help"}},
		{"fs mkdir", []string{"cwd", "h", "help"}},
	}
	for _, tc := range cases {
		t.Run(tc.verb, func(t *testing.T) {
			names := flagSetNames(flags.PageFlagSet(tc.verb))
			for _, name := range append(append([]string{}, pageConnectionFlags...), tc.want...) {
				if !names[name] {
					t.Errorf("PageFlagSet(%q) is missing -%s", tc.verb, name)
				}
			}
			for _, name := range pageDaemonOnlyFlags {
				if names[name] {
					t.Errorf("PageFlagSet(%q) documents daemon-only -%s", tc.verb, name)
				}
			}

			options := testhelp.SectionBody(t, help.VerbUsage(tc.verb), "OPTIONS")
			for _, name := range append(append([]string{}, pageConnectionFlags...), tc.want...) {
				if !strings.Contains(options, "-"+name) {
					t.Errorf("%s -h OPTIONS does not document -%s:\n%s", tc.verb, name, options)
				}
			}
			for _, name := range pageDaemonOnlyFlags {
				if strings.Contains(options, "-"+name) {
					t.Errorf("%s -h OPTIONS documents daemon-only -%s:\n%s", tc.verb, name, options)
				}
			}
		})
	}
}

// TestFlagSetRemainsTheFullProbe: the positional splitters still walk the full
// daemon set, because the parser accepts those flags from a shared config file.
//
// MUTATION: narrow flags.FlagSet to the page set → red, because -backend is no
// longer a known flag to the splitter.
func TestFlagSetRemainsTheFullProbe(t *testing.T) {
	for _, verb := range []string{"create", "exec", "sandbox create"} {
		names := flagSetNames(flags.FlagSet(verb))
		for _, name := range []string{"backend", "dns", "chroot-base", "http"} {
			if !names[name] {
				t.Errorf("FlagSet(%q) is missing -%s; the probe must know every accepted flag", verb, name)
			}
		}
	}
}

// TestFsGroupPageShowsOnlyConnectionFlags: the fs group page's GLOBAL OPTIONS
// is the connection set; the verb settings belong on the verb pages.
//
// MUTATION: restore RegisterFlagsExcept in fsGroupPageFlagSet → red, because
// -backend and -source reappear in GLOBAL OPTIONS.
func TestFsGroupPageShowsOnlyConnectionFlags(t *testing.T) {
	options := testhelp.SectionBody(t, daemonverbs.GroupUsage(), "GLOBAL OPTIONS")
	for _, name := range pageConnectionFlags {
		if !strings.Contains(options, "-"+name) {
			t.Errorf("fs -h GLOBAL OPTIONS does not document -%s:\n%s", name, options)
		}
	}
	for _, name := range []string{"backend", "chroot-base", "cache-dir", "max-sandboxes", "source", "cwd", "mode"} {
		if strings.Contains(options, "-"+name) {
			t.Errorf("fs -h GLOBAL OPTIONS documents -%s, which is not a group-level flag:\n%s", name, options)
		}
	}
}

// TestDeleteHelpSaysForceStopsTheSandbox: the daemon's teardown stops a running
// sandbox as part of the delete, so -force does NOT delete it "without stopping
// it first". The description must say the sandbox is stopped as part of the
// delete, on both the delete and sandbox delete pages and on the flag itself.
func TestDeleteHelpSaysForceStopsTheSandbox(t *testing.T) {
	for _, verb := range []string{"delete", "sandbox delete"} {
		page := help.VerbUsage(verb)
		if strings.Contains(page, "without stopping") {
			t.Errorf("%s -h still claims -force skips stopping:\n%s", verb, page)
		}
		if !strings.Contains(strings.ToLower(page), "stop") {
			t.Errorf("%s -h does not say the running sandbox is stopped as part of the delete:\n%s", verb, page)
		}
	}
	usage := flags.PageFlagSet("delete").Lookup("force").Usage
	if strings.Contains(usage, "without stopping") {
		t.Errorf("-force usage still claims it deletes without stopping: %q", usage)
	}
	if !strings.Contains(strings.ToLower(usage), "stop") {
		t.Errorf("-force usage does not say the sandbox is stopped: %q", usage)
	}
}

// TestFlagsHeaderNamesEveryDaemonVerb pins L8: the flags.go header must name
// every daemon verb the file registers, not "the five verbs" with a partial
// list.
func TestFlagsHeaderNamesEveryDaemonVerb(t *testing.T) {
	b, err := os.ReadFile("../flags/flags.go")
	if err != nil {
		t.Fatalf("read flags.go: %v", err)
	}
	src := string(b)
	start := strings.Index(src, "// This file")
	if start < 0 {
		t.Fatal("flags.go has no leading file comment")
	}
	header := src[start:]
	if i := strings.Index(header, "\n\n"); i >= 0 {
		header = header[:i]
	}
	if strings.Contains(header, "five verbs") {
		t.Errorf("flags.go header still says \"five verbs\":\n%s", header)
	}
	for _, verb := range []string{"create", "list", "get", "exec", "stop", "start", "delete", "stdin", "logs", "fs"} {
		if !strings.Contains(header, "`"+verb+"`") {
			t.Errorf("flags.go header does not name %q:\n%s", verb, header)
		}
	}
}

// TestConnectionProseNamesSandboxDev: the in-process group is `sandbox-dev`, so
// the CONNECTION block must not point at a bare `aiboxd sandbox`.
//
// MUTATION: restore `aiboxd sandbox` in daemonAddressSection → red.
func TestConnectionProseNamesSandboxDev(t *testing.T) {
	conn := testhelp.SectionBody(t, help.VerbUsage("create"), "CONNECTION")
	if !strings.Contains(conn, "aiboxd sandbox-dev") {
		t.Errorf("CONNECTION does not name aiboxd sandbox-dev:\n%s", conn)
	}
	if strings.Contains(conn, "`aiboxd sandbox`") {
		t.Errorf("CONNECTION still points at a bare aiboxd sandbox:\n%s", conn)
	}
}
