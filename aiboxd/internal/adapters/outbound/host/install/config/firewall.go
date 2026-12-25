package config

// This file owns the ONE non-rebuilding edit an install makes to an existing
// config.toml: adding a key the file does not have yet.
//
// WHY IT IS A SEPARATE RULE FROM THE REWRITES. The rewriter's job is to replace a
// value that is already there, and every edit it takes may rewrite EVERY
// occurrence (a nil match). That is correct for assets-dir, whose value an
// earlier install chose, and wrong for anything the operator decided: re-pointing
// a sandbox's firewall because detection answers differently on the day of the
// upgrade is a policy change nobody asked for. Insertion is the only behaviour
// that is safe for such a key, so it is expressed as its own predicate rather
// than as a flag on an edit that can also overwrite.

// FirewallBackendAuto is the `firewall-backend` value meaning "probe the host".
// It is the same string firewall.BackendAuto holds, restated here because this
// leaf owns the file FORMAT and imports nothing from the adapter tree; the
// firewall slice's own tests pin the two spellings together, and so does
// options/tests.TestFirewallBackendNamesAgree for the CLI side.
const FirewallBackendAuto = "auto"

// insertFirewallBackend is the `firewall-backend` edit, or no edit at all.
//
// A file that already names the key gets NOTHING: the value in the file wins over
// detection, whatever the host has today. A file from before the key existed gets
// it inserted at the top, where the other startup keys (backend) live. An empty
// detected value also produces no edit, so a caller that has nothing to say
// cannot write `firewall-backend = ""`.
//
// A COMMENTED `# firewall-backend = "nft"` does NOT count as present. The scanner
// (findTopLevel) skips '#' lines, so the key is absent in the only sense TOML has
// an active one, and the detected value is inserted above the operator's commented
// template: two lines mentioning the key, exactly one of them in force. The
// alternative — treating the comment as a value — would leave the file with no
// active key at all while appearing to document one, so the daemon would probe
// while the file showed a pinned backend. The comment is preserved, not
// uncommented: it may be deliberate documentation of a future choice.
//
// The returned edit is a DECISION about what should change; whether the body
// actually differs is the rewriter's verdict (rewriteConfigKeys reports it), which
// is what install acts on.
func insertFirewallBackend(body, detected string) (configEdit, bool) {
	if detected == "" {
		return configEdit{}, false
	}
	if _, present := TopLevelValue(body, "firewall-backend"); present {
		return configEdit{}, false
	}
	return configEdit{key: "firewall-backend", value: detected, insert: true}, true
}
