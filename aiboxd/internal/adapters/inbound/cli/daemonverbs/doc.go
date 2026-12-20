// Package daemonverbs drives a RUNNING daemon over its HTTP API: the top-level
// `create`, `list`, `get`, `exec`, `stop`, `start`, `stdin` and `logs` verbs and
// the `fs` command group.
//
// The slice is split into five subpackages: flags/ registers and renders each
// verb's flags, client/ resolves the dial target and credential, verbs/ holds the
// top-level verb bodies, fs/ holds the filesystem group and its bodies, and help/
// owns the manual pages. The root keeps only dispatch and the exported surface.
package daemonverbs
