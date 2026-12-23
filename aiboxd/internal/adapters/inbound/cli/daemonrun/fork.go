package daemonrun

import (
	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/domain/sandbox"
)

// wireResumeAndFork installs the resume and fork use cases on srv, both built
// from the same Deps and repo as create, stop and delete. It lives in its own
// file so serve.go stays under the per-file line cap: the single call site in
// serve.go replaces the resume line without adding a line.
func wireResumeAndFork(srv *daemon.Server, cfg ServeConfig) {
	srv.SetResumeRunner(sandbox.NewResumeSandbox(cfg.Deps, cfg.Repo))
	srv.SetForkRunner(sandbox.NewForkSandbox(cfg.Deps, cfg.Repo))
}
