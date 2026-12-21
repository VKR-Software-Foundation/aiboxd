package backend

import (
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// This file is the DEMO run: the in-process workflow `aiboxd run` drives and the
// command constructor `sandbox-demo` shares.
//
// It is separate because it is the one path that exercises the use cases end to
// end without HTTP, which is what makes it worth reading on its own.

// runCreateCommand builds the command for RUN's one sandbox, which is the demo
// path (no -http).
//
// It is a separate function from CreateCommand so run's call site is testable
// on its own: run() cannot be invoked from a test (it serves until a signal, or
// runs a demo that needs a boot), and a test that only exercised CreateCommand
// would pass while run() went back to an inline literal — which is exactly the
// seam where -gid-policy was being dropped. The two are deliberately the same
// body; the split exists for the call site, not for the content.
func RunCreateCommand(image string, memMiB, vcpus int, gidPolicy kernel.UserGroupPolicy, dns []string) sandbox.CreateCommand {
	return CreateCommand(image, memMiB, vcpus, gidPolicy, dns)
}

// CreateCommand builds the sandbox.CreateCommand for one sandbox, as the BINARY
// builds it: it takes the parsed policy and the resolved resolver list and
// passes them through.
//
// Run uses it through runCreateCommand. The HTTP path builds its own command in
// handlers/sandbox_create.go, which is why the same policy is also installed on the
// server there (Server.SetGIDPolicy) and why the resolvers are installed there
// too (Server.SetDNS). Both are values threaded from here, never re-derived per
// request: a sandbox's resolver must not depend on when it was created.
//
// A caller with no policy gets the zero value (GIDRoot), the documented
// default, so omitting the field is not silently equivalent to from-uid. DNS has
// NO default: an empty list is refused by the use case, because a sandbox with
// no resolver is the failure this whole path exists to prevent.
func CreateCommand(image string, memMiB, vcpus int, gidPolicy kernel.UserGroupPolicy, dns []string) sandbox.CreateCommand {
	return sandbox.CreateCommand{
		Image:     image,
		MemoryMiB: memMiB,
		VCPUs:     vcpus,
		GIDPolicy: gidPolicy,
		DNS:       dns,
	}
}
