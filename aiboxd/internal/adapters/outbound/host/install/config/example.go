package config

import "path/filepath"

// This file owns the GENERATED config.toml.example: the file a fresh install
// writes, and the shape every later key is added to. It is separate from
// config.go, which owns rewriting a file that already exists, because the two
// have different failure modes: the generator has no input to preserve and the
// rewriter has nothing but.

// ExampleWithPaths generates the example naming the given state, log, backend
// and firewall settings.
//
// Every key written here is ACTIVE rather than commented out: install created the
// state, jail and cache directories, and it probed the host for the firewall
// frontend, so the daemon should run from exactly what install wrote. A commented
// default would leave the daemon guessing at values install already knows.
//
// firewallBackend is a parameter instead of a constant because it is the ONE key
// here that install discovers rather than chooses, and the caller that discovered
// it must be able to say so.
func ExampleWithPaths(assetsPrefix, stateDir, logFile, backend, firewallBackend string) string {
	stateDir = filepath.Clean(stateDir)
	logFile = filepath.Clean(logFile)
	stateKeys := `# State paths and the asset root are active: install created the state, jail
# and cache directories (mode 0755) and the daemon uses them as written.
token-file = "` + stateDir + `/token"
chroot-base = "` + stateDir + `/jail"
cache-dir = "` + stateDir + `/cache"
assets-dir = "` + assetsPrefix + `"`
	return `# aiboxd configuration. Installed by ` + "`aiboxd install`" + `; see ` + "`aiboxd help`" + ` and
# ` + "`aiboxd run -h`" + ` for every key. Precedence: flag > environment > this file >
# default.
#
# "fake" runs with no Firecracker, no root and no network — the way to prove
# this unit and this file before switching to "real".
backend = "` + backend + `"

# The host firewall frontend the egress rules are written through. install wrote
# what it found: "iptables", "nft", or "auto" when neither was present (the
# daemon re-probes). Both present means iptables, whose -I FORWARD 1 pre-empts a
# DROP policy; an nft base-chain accept cannot.
firewall-backend = "` + firewallBackend + `"

# The Vercel-compatible API. Empty runs the built-in demo instead of serving.
http = "127.0.0.1:8081"

# How many sandboxes this daemon will hold at once. 0 (the default) is uncapped.
# At the limit a create is refused with HTTP 503 sandbox_capacity_exhausted BEFORE
# anything is provisioned. Note the client retries 5xx, so a refused create is
# seen as up to three POSTs.
# max-sandboxes = 8

# The jailer's no-file limit. 0 derives min(the daemon's hard RLIMIT_NOFILE, the
# ceiling below); raise the ceiling only if the VMM needs more descriptors than
# that, and prefer raising the daemon's hard limit (LimitNOFILE= in the unit).
# vmm-no-file = 0
# vmm-no-file-ceiling = 1048576

# The guest's resolver list. Left unset, it is derived from /etc/resolv.conf
# with every 127.0.0.0/8 entry skipped.
# dns = ["192.0.2.53"]

# auth-token is NOT set here on purpose: run generates 32 random bytes on first
# start and persists them 0600 at the token file, printing only the path.
# ` + "`aiboxd install`" + ` widens an existing token to 0640 root:aiboxd when the
# aiboxd group exists; setting it in this file puts the secret in /etc, so
# prefer the generated file at ` + stateDir + `/token (moved with token-file).

` + stateKeys + `

[log]
file = "` + logFile + `"
`
}
